package minimaxcode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

type membershipInfo struct {
	PlanType        int    `json:"plan_type"`
	PlanName        string `json:"plan_name"`
	Subscription    string `json:"subscription_type"`
	ExpiresAt       int64  `json:"expires_at"`
	HasTokenPlan    bool   `json:"has_token_plan"`
	OpCreditSummary struct {
		TotalRemaining     string `json:"total_remaining_amount"`
		PurchasedRemaining string `json:"purchased_remaining_amount"`
		FreeRemaining      string `json:"free_remaining_amount"`
	} `json:"op_credit_summary"`
	BaseResp struct {
		StatusCode int    `json:"status_code"`
		StatusMsg  string `json:"status_msg"`
	} `json:"base_resp"`
}

type creditDetail struct {
	CreditType      int    `json:"credit_type"`
	GrantedAmount   string `json:"granted_amount"`
	RemainingAmount string `json:"remaining_amount"`
	ConsumedAmount  string `json:"consumed_amount"`
	GrantedAtMs     int64  `json:"granted_at_ms"`
	ExpireAtMs      int64  `json:"expire_at_ms"`
}

type creditDetails struct {
	Details    []creditDetail `json:"details"`
	TotalCount int            `json:"total_count"`
	BaseResp   struct {
		StatusCode int    `json:"status_code"`
		StatusMsg  string `json:"status_msg"`
	} `json:"base_resp"`
}

// Quota reads the same read-only balance endpoints the MiniMax Code desktop
// client uses: membership info carries the credit pool total, and credit
// details carries the per-package expiry. Both are best-effort: the console
// should still render the account when one endpoint is absent (the global site
// returns 404 for the membership API).
func (c *Client) Quota(ctx context.Context, accountID string) (*providers.QuotaInfo, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, err
	}
	raw, status, err := c.quotaRequest(ctx, accountID, http.MethodPost, membershipPath, []byte(`{}`), credential)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return planOnlyQuota(c.now()), nil
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("minimaxcode membership info failed (HTTP %d): %s", status, truncate(string(raw), 200))
	}
	var membership membershipInfo
	if err := json.Unmarshal(raw, &membership); err != nil {
		return nil, fmt.Errorf("minimaxcode membership info is not valid json")
	}
	if membership.BaseResp.StatusCode != 0 {
		return nil, fmt.Errorf("minimaxcode membership info failed: %s (%d)", membership.BaseResp.StatusMsg, membership.BaseResp.StatusCode)
	}

	// Credit detail is optional. A site without credits or an endpoint change
	// should still leave the account usable with the membership summary. Reload
	// the credential first: membership may have refreshed a single-use token.
	credential, err = c.credential(ctx, accountID)
	if err != nil {
		return nil, err
	}
	var details creditDetails
	detailRaw, detailStatus, detailErr := c.quotaRequest(ctx, accountID, http.MethodGet, creditDetailsPath, nil, credential)
	if detailErr == nil && detailStatus >= 200 && detailStatus < 300 {
		_ = json.Unmarshal(detailRaw, &details)
	}
	return quotaFromMembership(membership, details, c.now()), nil
}

func planOnlyQuota(now time.Time) *providers.QuotaInfo {
	return &providers.QuotaInfo{
		ProviderID: ProviderID,
		Unit:       "状态",
		Plan:       "MiniMax Code",
		FetchedAt:  now.UTC().Format("2006-01-02T15:04:05Z"),
		Windows:    []providers.QuotaWindow{{ID: "plan", Label: "MiniMax Code", Unit: "状态"}},
	}
}

func quotaFromMembership(membership membershipInfo, details creditDetails, now time.Time) *providers.QuotaInfo {
	plan := strings.TrimSpace(membership.PlanName)
	if plan == "" {
		plan = "MiniMax Code"
	}
	remaining := parseDecimal(membership.OpCreditSummary.TotalRemaining)
	total := 0.0
	used := 0.0
	for _, detail := range details.Details {
		total += parseDecimal(detail.GrantedAmount)
		used += parseDecimal(detail.ConsumedAmount)
	}
	if total <= 0 && len(details.Details) > 0 {
		total = used + parseSumRemaining(details.Details)
	}
	if remaining <= 0 && len(details.Details) > 0 {
		remaining = parseSumRemaining(details.Details)
	}
	if total < remaining {
		total = remaining
	}
	if used <= 0 && total > 0 {
		used = total - remaining
		if used < 0 {
			used = 0
		}
	}
	percentage := 0.0
	if total > 0 {
		percentage = used / total * 100
	}
	expiresAt := unixSeconds(membership.ExpiresAt)
	var packages []providers.QuotaPackage
	expiringRemain := 0.0
	for _, detail := range details.Details {
		end := unixSeconds(detail.ExpireAtMs)
		remain := parseDecimal(detail.RemainingAmount)
		if end > 0 && (expiresAt == 0 || end < expiresAt) {
			expiresAt = end
			expiringRemain = remain
		} else if end > 0 && end == expiresAt {
			expiringRemain += remain
		}
		pkg := providers.QuotaPackage{
			Remain: remain, Used: parseDecimal(detail.ConsumedAmount),
			Size: parseDecimal(detail.GrantedAmount), Unit: "积分",
			Scope: accounts.QuotaPackageScopeAccountFEFO, EndsAt: end,
		}
		if end > 0 {
			pkg.EndTime = time.Unix(end, 0).UTC().Format(time.RFC3339)
		}
		if remain > 0 || end > 0 {
			packages = append(packages, pkg)
		}
	}
	info := &providers.QuotaInfo{
		ProviderID:     ProviderID,
		Unit:           "积分",
		Plan:           plan,
		Used:           used,
		Total:          total,
		Remaining:      remaining,
		Percentage:     percentage,
		Exceeded:       total > 0 && remaining <= 0,
		FetchedAt:      now.UTC().Format("2006-01-02T15:04:05Z"),
		ExpiresAt:      expiresAt,
		ExpiringRemain: expiringRemain,
		Packages:       packages,
	}
	info.Windows = []providers.QuotaWindow{{
		ID: "credits", Label: "积分余额", Used: used, Total: total,
		Remaining: remaining, Percentage: percentage, Unit: "积分",
		Exceeded: info.Exceeded,
	}}
	return info
}

func (c *Client) quotaRequest(ctx context.Context, accountID string, method, path string, body []byte, credential Credential) ([]byte, int, error) {
	endpoint := credential.agentBase() + path
	request := func(token string) (*http.Request, error) {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", UserAgent)
		req.Header.Set("X-Mavis-Agent-Id", AgentID)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		return req, nil
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, 0, err
	}
	req, err := request(credential.AccessToken)
	if err != nil {
		return nil, 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		refreshed, refreshErr := c.forceRefresh(ctx, accountID, credential.AccessToken)
		if refreshErr != nil {
			return nil, resp.StatusCode, refreshErr
		}
		req, err = request(refreshed.AccessToken)
		if err != nil {
			return nil, 0, err
		}
		resp, err = client.Do(req)
		if err != nil {
			return nil, 0, err
		}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return raw, resp.StatusCode, nil
}

func parseDecimal(raw string) float64 {
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || value < 0 {
		return 0
	}
	return value
}

func parseSumRemaining(details []creditDetail) float64 {
	sum := 0.0
	for _, detail := range details {
		sum += parseDecimal(detail.RemainingAmount)
	}
	return sum
}

func unixSeconds(value int64) int64 {
	if value <= 0 {
		return 0
	}
	if value > 1_000_000_000_000 {
		return value / 1000
	}
	return value
}
