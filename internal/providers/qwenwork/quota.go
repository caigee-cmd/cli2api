package qwenwork

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Credit display reads the spendable wallet, not account-context. Production
// account-context often reports only quota.remaining; filling used=0 and
// total=remaining draws a meter the desktop client does not show. The desktop
// balance is GET /balance, and each pack is one active_wallets row with its
// own valid_to.
const (
	pathBalance = "/api/v1/adapter/user/balance"
	pathWallets = "/api/v1/adapter/user/wallets"

	quotaWindowDaily    = "daily"
	quotaWindowLongterm = "longterm"
)

// balanceDocument is the prod adapter balance. balance is the spendable total;
// freeze_credit is held and is not part of that total.
type balanceDocument struct {
	Code string `json:"code"`
	Data struct {
		Balance      *float64 `json:"balance"`
		FreezeCredit *float64 `json:"freeze_credit"`
	} `json:"data"`
}

// walletDocument is the active-wallet list. Rows may also appear as data.wallets
// when the gateway omits the active_wallets wrapper. daily_credits is the CN
// daily-grant summary and is not a spendable pack.
type walletDocument struct {
	Code string `json:"code"`
	Data struct {
		ActiveWallets struct {
			Wallets []walletRow `json:"wallets"`
		} `json:"active_wallets"`
		Wallets []walletRow `json:"wallets"`
	} `json:"data"`
}

type walletRow struct {
	Balance    *float64 `json:"balance"`
	ValidTo    string   `json:"valid_to"`
	ValidToAlt string   `json:"validTo"`
	WalletType string   `json:"wallet_type"`
	Type       string   `json:"type"`
}

// Quota reports spendable credits from balance and wallets.
//
// account-context stays the plan source. A wallet read that fails is ignored
// when balance itself succeeded, so one missing pack list does not hide the
// total. Exceeded is true only when the balance field is present and zero;
// a missing balance is not treated as an empty account.
func (c *Client) Quota(ctx context.Context, accountID string) (*providers.QuotaInfo, error) {
	credential, st, err := c.resolvedCredential(ctx, accountID)
	if err != nil {
		return nil, err
	}
	plan, err := c.accountPlan(ctx, accountID, st, credential)
	if err != nil {
		return nil, err
	}
	balance, balanceOK, err := c.creditBalance(ctx, accountID, st, credential)
	if err != nil {
		return nil, err
	}
	rows, err := c.creditWallets(ctx, accountID, st, credential)
	if err != nil {
		rows = nil
	}
	if !balanceOK && len(rows) == 0 {
		return nil, fmt.Errorf("qwenwork credits: balance and wallets were both empty")
	}
	return creditQuota(plan, balance, balanceOK, rows, time.Now()), nil
}

func (c *Client) accountPlan(ctx context.Context, accountID string, st site, credential Credential) (string, error) {
	body, status, err := c.do(ctx, accountID, http.MethodGet, st.Gateway+pathAccountContext, nil,
		func(h http.Header) { setPlainHeaders(h, st, credential.AccessToken) })
	if err != nil {
		return "", err
	}
	if status >= 300 {
		return "", fmt.Errorf("account-context status=%d: %s", status, truncateBody(body))
	}
	var env struct {
		Code string `json:"code"`
		Data struct {
			Plan struct {
				Name string `json:"name"`
			} `json:"plan"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return "", fmt.Errorf("account-context parse: %w", err)
	}
	if env.Code != "" && env.Code != accountContextOK {
		return "", fmt.Errorf("account-context code=%s", env.Code)
	}
	return env.Data.Plan.Name, nil
}

func (c *Client) creditBalance(ctx context.Context, accountID string, st site, credential Credential) (float64, bool, error) {
	body, status, err := c.do(ctx, accountID, http.MethodGet, st.Gateway+pathBalance, nil,
		func(h http.Header) { setPlainHeaders(h, st, credential.AccessToken) })
	if err != nil {
		return 0, false, fmt.Errorf("qwenwork balance: %w", err)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return 0, false, fmt.Errorf("qwenwork balance: authentication failed (HTTP %d)", status)
	}
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		return 0, false, nil
	}
	if status >= 300 {
		return 0, false, fmt.Errorf("qwenwork balance: HTTP %d: %s", status, truncateBody(body))
	}
	var document balanceDocument
	if err := json.Unmarshal(body, &document); err != nil {
		return 0, false, fmt.Errorf("qwenwork balance: invalid document")
	}
	if document.Code != "" && document.Code != checkOK && document.Code != accountContextOK {
		return 0, false, fmt.Errorf("qwenwork balance: code=%s", document.Code)
	}
	if document.Data.Balance == nil {
		return 0, false, nil
	}
	return *document.Data.Balance, true, nil
}

func (c *Client) creditWallets(ctx context.Context, accountID string, st site, credential Credential) ([]walletRow, error) {
	body, status, err := c.do(ctx, accountID, http.MethodGet, st.Gateway+pathWallets, nil,
		func(h http.Header) { setPlainHeaders(h, st, credential.AccessToken) })
	if err != nil {
		return nil, fmt.Errorf("qwenwork wallets: %w", err)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, fmt.Errorf("qwenwork wallets: authentication failed (HTTP %d)", status)
	}
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		return nil, nil
	}
	if status >= 300 {
		return nil, fmt.Errorf("qwenwork wallets: HTTP %d: %s", status, truncateBody(body))
	}
	var document walletDocument
	if err := json.Unmarshal(body, &document); err != nil {
		return nil, fmt.Errorf("qwenwork wallets: invalid document")
	}
	if document.Code != "" && document.Code != checkOK && document.Code != accountContextOK {
		return nil, fmt.Errorf("qwenwork wallets: code=%s", document.Code)
	}
	rows := document.Data.ActiveWallets.Wallets
	if len(rows) == 0 {
		rows = document.Data.Wallets
	}
	return rows, nil
}

// creditQuota folds balance and wallet rows into the console snapshot.
// The headline remaining is the balance field when the gateway sent one;
// otherwise it is the sum of unexpired wallet rows. Used and total stay 0
// because neither endpoint reports a grant size. A positive balance that
// expires at the next Shanghai midnight is the daily grant; every other
// positive balance is a longer pack.
func creditQuota(plan string, balance float64, balanceOK bool, rows []walletRow, now time.Time) *providers.QuotaInfo {
	midnight := nextShanghaiMidnight(now)
	remaining := 0.0
	if balanceOK {
		remaining = balance
	}
	var windows []providers.QuotaWindow
	var packages []providers.QuotaPackage
	var soonest int64
	var soonestRemain float64
	walletSum := 0.0
	for _, row := range rows {
		amount := 0.0
		if row.Balance != nil {
			amount = *row.Balance
		}
		if amount <= 0 {
			continue
		}
		expires := walletExpiry(row)
		if !expires.IsZero() && !expires.After(now) {
			continue
		}
		walletSum += amount
		endsAt := int64(0)
		windowID := quotaWindowLongterm
		resetAt := ""
		if !expires.IsZero() {
			endsAt = expires.Unix()
			resetAt = expires.UTC().Format(time.RFC3339)
			if sameShanghaiMidnight(expires, midnight) {
				windowID = quotaWindowDaily
			}
			if soonest == 0 || endsAt < soonest {
				soonest = endsAt
				soonestRemain = amount
			}
		}
		windows = append(windows, providers.QuotaWindow{
			ID:        windowID,
			Remaining: amount,
			Unit:      "credits",
			ResetAt:   resetAt,
		})
		packages = append(packages, providers.QuotaPackage{
			Remain: amount,
			Size:   amount,
			Unit:   "credits",
			Scope:  accounts.QuotaPackageScopeAccountFEFO,
			EndsAt: endsAt,
		})
	}
	if !balanceOK {
		remaining = walletSum
	}
	sort.SliceStable(windows, func(i, j int) bool {
		if windows[i].ID != windows[j].ID {
			return windows[i].ID == quotaWindowDaily
		}
		return windows[i].ResetAt < windows[j].ResetAt
	})
	windows = mergeCreditWindows(windows)
	return &providers.QuotaInfo{
		Remaining:      remaining,
		Unit:           "credits",
		Exceeded:       balanceOK && balance <= 0 && walletSum <= 0,
		FetchedAt:      now.UTC().Format(time.RFC3339),
		ProviderID:     "qwenwork",
		Plan:           plan,
		Windows:        windows,
		ExpiresAt:      soonest,
		ExpiringRemain: soonestRemain,
		Packages:       packages,
	}
}

func mergeCreditWindows(windows []providers.QuotaWindow) []providers.QuotaWindow {
	if len(windows) == 0 {
		return nil
	}
	merged := make([]providers.QuotaWindow, 0, 2)
	for _, window := range windows {
		if n := len(merged); n > 0 && merged[n-1].ID == window.ID {
			merged[n-1].Remaining += window.Remaining
			if window.ResetAt != "" && (merged[n-1].ResetAt == "" || window.ResetAt < merged[n-1].ResetAt) {
				merged[n-1].ResetAt = window.ResetAt
			}
			continue
		}
		merged = append(merged, window)
	}
	return merged
}

func walletExpiry(row walletRow) time.Time {
	raw := row.ValidTo
	if raw == "" {
		raw = row.ValidToAlt
	}
	if raw == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

func nextShanghaiMidnight(now time.Time) time.Time {
	local := now.In(shanghaiClock)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, shanghaiClock)
	return start.AddDate(0, 0, 1)
}

func sameShanghaiMidnight(expires, midnight time.Time) bool {
	return expires.In(shanghaiClock).Sub(midnight) <= time.Minute && midnight.Sub(expires.In(shanghaiClock)) <= time.Minute
}

var shanghaiClock = time.FixedZone("Asia/Shanghai", 8*60*60)
