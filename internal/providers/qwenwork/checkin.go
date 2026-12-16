package qwenwork

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Daily reward paths. The current desktop bundles (both editions 2.1.0) call
// the growth-card endpoints below. Production gateways answer 404 while the
// campaign is closed; Checkin then says today's grant cannot be confirmed
// instead of inferring it from a wallet balance.
const (
	pathDailyCheckinStatus = "/sash/api/v1/me/daily-check-in/status"
	pathDailyCheckinClaim  = "/sash/api/v1/me/daily-check-in/claim"
)

// dailyCheckinStatuses mirrors the desktop value set: CLAIMABLE, CLAIMED_TODAY,
// DISABLED, NOT_STARTED, ENDED. claimDailyCheckinResults mirrors the claim
// response: CLAIMED, ALREADY_CLAIMED.
const (
	dailyCheckinClaimable    = "CLAIMABLE"
	dailyCheckinClaimedToday = "CLAIMED_TODAY"
	dailyCheckinDisabled     = "DISABLED"
	dailyCheckinNotStarted   = "NOT_STARTED"
	dailyCheckinEnded        = "ENDED"

	dailyClaimDone    = "CLAIMED"
	dailyClaimAlready = "ALREADY_CLAIMED"

	// checkOK is the gateway envelope's success code.
	checkOK = "ok"

	// growthCardUserAgent is the UA the desktop growth card sends, distinct
	// from the gateway's qoderwork/<version> agent.
	growthCardUserAgent = "QoderWork"

	// checkinTimeout bounds the whole check-in round trip.
	checkinTimeout = 30 * time.Second
)

// dailyCheckinDocument is the growth-card status document. The desktop client
// reads the same fields from data.status; reward and streak values are kept as
// pointers because CLAIMED_TODAY may omit them.
type dailyCheckinDocument struct {
	Code string `json:"code"`
	Data struct {
		Status             string   `json:"status"`
		RewardCredits      *float64 `json:"rewardCredits"`
		NextClaimAt        *int64   `json:"nextClaimAt"`
		CurrentStreakDays  *int     `json:"currentStreakDays"`
		TotalClaimDays     *int     `json:"totalClaimDays"`
		TotalRewardCredits *float64 `json:"totalRewardCredits"`
		LastClaimedAt      *int64   `json:"lastClaimedAt"`
		RewardExpiresAt    *int64   `json:"rewardExpiresAt"`
	} `json:"data"`
}

// dailyClaimDocument is the claim response document.
type dailyClaimDocument struct {
	Code string `json:"code"`
	Data struct {
		Result        string   `json:"result"`
		RewardCredits *float64 `json:"rewardCredits"`
		ExpiresAt     *int64   `json:"expiresAt"`
	} `json:"data"`
}

// Checkin confirms the account's daily free credits.
//
// The QwenWork desktop client ships a growth-card check-in (status + claim)
// gated by the remote `operations/announcement:credits-growth-card` config. The
// production gateways do not route that prefix. A missing route is reported
// as unconfirmed: wallet balances do not say whether today's grant arrived.
func (c *Client) Checkin(ctx context.Context, accountID string) (providers.CheckinResult, error) {
	credential, st, err := c.resolvedCredential(ctx, accountID)
	if err != nil {
		return providers.CheckinResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, checkinTimeout)
	defer cancel()
	result, campaignHandled, err := c.readDailyCampaign(ctx, accountID, st, credential, true)
	if err != nil {
		return providers.CheckinResult{}, err
	}
	if campaignHandled {
		return result, nil
	}
	return c.confirmDailyGrant(ctx, accountID, st, credential)
}

// CheckinStatus reads the growth-card status and wallet without claiming.
func (c *Client) CheckinStatus(ctx context.Context, accountID string) (providers.CheckinResult, error) {
	credential, st, err := c.resolvedCredential(ctx, accountID)
	if err != nil {
		return providers.CheckinResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, checkinTimeout)
	defer cancel()
	result, campaignHandled, err := c.readDailyCampaign(ctx, accountID, st, credential, false)
	if err != nil {
		return providers.CheckinResult{}, err
	}
	if campaignHandled {
		return result, nil
	}
	return c.confirmDailyGrant(ctx, accountID, st, credential)
}

// readDailyCampaign runs the growth-card status/claim flow. campaignHandled is
// false when the gateway does not route the check-in prefix, which is the
// current production state; the caller then confirms the server-side grant.
func (c *Client) readDailyCampaign(ctx context.Context, accountID string, st site, credential Credential, claim bool) (providers.CheckinResult, bool, error) {
	body, status, err := c.do(ctx, accountID, http.MethodGet, st.Gateway+pathDailyCheckinStatus, nil,
		func(h http.Header) { setGrowthCardHeaders(h, st, credential.AccessToken) })
	if err != nil {
		return providers.CheckinResult{}, false, fmt.Errorf("qwenwork check-in: status request: %w", err)
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return providers.CheckinResult{}, false, fmt.Errorf("qwenwork check-in: authentication failed (HTTP %d)", status)
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status == http.StatusNotImplemented:
		// The prefix is not deployed; confirm today's automatic grant instead.
		return providers.CheckinResult{}, false, nil
	case status >= 300:
		return providers.CheckinResult{}, false, fmt.Errorf("qwenwork check-in: status HTTP %d: %s", status, truncateBody(body))
	}
	var document dailyCheckinDocument
	if err := json.Unmarshal(body, &document); err != nil {
		return providers.CheckinResult{}, false, fmt.Errorf("qwenwork check-in: invalid status document")
	}
	if document.Code != "" && document.Code != checkOK {
		return providers.CheckinResult{}, false, fmt.Errorf("qwenwork check-in: status code=%s", document.Code)
	}
	state := strings.ToUpper(strings.TrimSpace(document.Data.Status))
	earliest := providers.CheckinClockFromUnixMillis(nextClaimMillis(document))
	if earliest == "" {
		earliest = "00:00"
	}
	switch state {
	case dailyCheckinClaimable:
		if !claim {
			return providers.CheckinResult{Status: "pending", Message: "上游显示今日可签到", EarliestCheckin: earliest}, true, nil
		}
		return c.claimCampaign(ctx, accountID, st, credential)
	case dailyCheckinClaimedToday:
		result := providers.CheckinResult{Status: "already", Message: checkinAlreadyMessage(document), EarliestCheckin: earliest}
		if document.Data.RewardCredits != nil {
			result.RewardCredits = *document.Data.RewardCredits
		}
		if document.Data.CurrentStreakDays != nil {
			result.Streak = *document.Data.CurrentStreakDays
		}
		return result, true, nil
	case dailyCheckinDisabled:
		return providers.CheckinResult{Status: "skipped", Message: "签到活动未开放", EarliestCheckin: earliest}, true, nil
	case dailyCheckinNotStarted:
		return providers.CheckinResult{Status: "skipped", Message: "签到活动未开始", EarliestCheckin: earliest}, true, nil
	case dailyCheckinEnded:
		return providers.CheckinResult{Status: "skipped", Message: "签到活动已结束", EarliestCheckin: earliest}, true, nil
	default:
		message := "签到活动状态未知"
		if state != "" {
			message = fmt.Sprintf("签到活动状态 %s", state)
		}
		return providers.CheckinResult{Status: "skipped", Message: message, EarliestCheckin: earliest}, true, nil
	}
}

// claimCampaign POSTs the claim for a CLAIMABLE campaign and maps the result.
func (c *Client) claimCampaign(ctx context.Context, accountID string, st site, credential Credential) (providers.CheckinResult, bool, error) {
	body, status, err := c.do(ctx, accountID, http.MethodPost, st.Gateway+pathDailyCheckinClaim, nil,
		func(h http.Header) { setGrowthCardHeaders(h, st, credential.AccessToken) })
	if err != nil {
		return providers.CheckinResult{}, false, fmt.Errorf("qwenwork check-in: claim request: %w", err)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return providers.CheckinResult{}, false, fmt.Errorf("qwenwork check-in: authentication failed (HTTP %d)", status)
	}
	if status >= 300 {
		return providers.CheckinResult{}, false, fmt.Errorf("qwenwork check-in: claim HTTP %d: %s", status, truncateBody(body))
	}
	var document dailyClaimDocument
	if err := json.Unmarshal(body, &document); err != nil {
		return providers.CheckinResult{}, false, fmt.Errorf("qwenwork check-in: invalid claim document")
	}
	if document.Code != "" && document.Code != checkOK {
		return providers.CheckinResult{}, false, fmt.Errorf("qwenwork check-in: claim code=%s", document.Code)
	}
	reward := 0.0
	hasReward := document.Data.RewardCredits != nil
	if hasReward {
		reward = *document.Data.RewardCredits
	}
	switch strings.ToUpper(strings.TrimSpace(document.Data.Result)) {
	case dailyClaimDone:
		result := providers.CheckinResult{Status: "success", Message: "签到成功", RewardCredits: reward}
		if hasReward {
			result.Message = fmt.Sprintf("签到成功 +%g 积分", reward)
		}
		return result, true, nil
	case dailyClaimAlready:
		return providers.CheckinResult{Status: "already", Message: "今日已签到"}, true, nil
	default:
		return providers.CheckinResult{}, false, fmt.Errorf("qwenwork check-in: unexpected claim result %q", document.Data.Result)
	}
}

// confirmDailyGrant reports that today's grant cannot be confirmed once the
// growth-card route is absent. A wallet balance, including zero, does not
// say whether today's free credits arrived, were spent, or were never
// offered. The spendable balance stays on the account card.
func (c *Client) confirmDailyGrant(context.Context, string, site, Credential) (providers.CheckinResult, error) {
	return providers.CheckinResult{
		Status:  "skipped",
		Message: "签到接口未开放，无法确认今日是否发放",
	}, nil
}

func nextClaimMillis(document dailyCheckinDocument) int64 {
	if document.Data.NextClaimAt != nil && *document.Data.NextClaimAt > 0 {
		return *document.Data.NextClaimAt
	}
	return 0
}

// checkinAlreadyMessage renders the streak detail the growth card shows next to
// "今日已签到", keeping the persisted message short.
func checkinAlreadyMessage(document dailyCheckinDocument) string {
	data := document.Data
	if data.RewardCredits != nil && *data.RewardCredits > 0 {
		return fmt.Sprintf("今日已签到 +%g 积分", *data.RewardCredits)
	}
	if data.CurrentStreakDays != nil && *data.CurrentStreakDays > 0 {
		return fmt.Sprintf("今日已签到（连签 %d 天）", *data.CurrentStreakDays)
	}
	return "今日已签到"
}

// setGrowthCardHeaders mirrors the desktop growth-card request identity: plain
// Bearer plus the X-QwenWork client headers and the QoderWork agent.
func setGrowthCardHeaders(h http.Header, st site, bearer string) {
	h.Set("Accept", "application/json")
	h.Set("Content-Type", "application/json")
	h.Set("User-Agent", growthCardUserAgent)
	h.Set("X-Qwenwork-Version", st.appVersion())
	h.Set("X-Qwenwork-Release-Version", st.releaseVersion())
	h.Set("X-Qwenwork-Build", st.build())
	h.Set("X-Qwenwork-Platform", "win32")
	h.Set("X-Qwenwork-Arch", "x64")
	h.Set("X-Qwenwork-Channel", "stable")
	if bearer != "" {
		h.Set("Authorization", "Bearer "+bearer)
	}
}
