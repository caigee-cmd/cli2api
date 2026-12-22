package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

const pathCheckinStatus = "/v2/billing/meter/checkin-activity-status"

// checkinActivityStatus mirrors the official desktop flow: query the campaign
// switch before claiming, so an inactive campaign and a same-day repeat never
// produce a false failure. A failed status probe falls through to the claim,
// matching the desktop's "status unavailable, still check in" behaviour.
type checkinActivityStatus struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		Active         *bool    `json:"active"`
		TodayCheckedIn *bool    `json:"today_checked_in"`
		StartTime      string   `json:"start_time"`
		EndTime        string   `json:"end_time"`
		CurrentStreak  *int     `json:"current_streak"`
		Points         *float64 `json:"points"`
	} `json:"data"`
}

func (client *Client) checkinActivity(ctx context.Context, accountID string, credential Credential) (checkinActivityStatus, bool) {
	body, status, err := client.do(ctx, accountID, http.MethodPost,
		credential.BillingBase()+pathCheckinStatus, []byte("{}"),
		func(h http.Header) { SetBillingHeaders(h, credential) })
	if err != nil || status >= 300 {
		return checkinActivityStatus{}, false
	}
	var envelope checkinActivityStatus
	if json.Unmarshal(body, &envelope) != nil || envelope.Code != 0 {
		return checkinActivityStatus{}, false
	}
	if envelope.Data.Active == nil && envelope.Data.TodayCheckedIn == nil {
		return checkinActivityStatus{}, false
	}
	// A response that only carries today_checked_in still describes a live
	// campaign; treat a missing active flag as active.
	if envelope.Data.Active == nil {
		active := true
		envelope.Data.Active = &active
	}
	return envelope, true
}

func (client *Client) checkinStatus(ctx context.Context, accountID string, credential Credential) (checkinActivityStatus, bool) {
	return client.checkinActivity(ctx, accountID, credential)
}

func checkinResultFromActivity(status, message string, activity checkinActivityStatus) providers.CheckinResult {
	result := providers.CheckinResult{
		Status:          status,
		Message:         message,
		EarliestCheckin: providers.CheckinClockFromText(activity.Data.StartTime),
	}
	if activity.Data.CurrentStreak != nil {
		result.Streak = *activity.Data.CurrentStreak
	}
	if activity.Data.Points != nil {
		result.RewardCredits = *activity.Data.Points
	}
	return result
}

// CheckinStatus reads the campaign switch and today's flag without claiming.
func (client *Client) CheckinStatus(ctx context.Context, accountID string) (providers.CheckinResult, error) {
	credential, err := client.resolvedCredential(ctx, accountID)
	if err != nil {
		return providers.CheckinResult{}, err
	}
	if credential.IsGlobal() {
		return providers.CheckinResult{Status: "skipped", Message: "WorkBuddy Global has no daily check-in"}, nil
	}
	activity, known := client.checkinActivity(ctx, accountID, credential)
	if !known {
		return providers.CheckinResult{Status: "unknown", Message: "上游签到状态不可用"}, nil
	}
	if !*activity.Data.Active {
		return checkinResultFromActivity("skipped", "签到活动未开放", activity), nil
	}
	if activity.Data.TodayCheckedIn == nil {
		return checkinResultFromActivity("unknown", "上游签到状态缺少今日签到标志", activity), nil
	}
	if *activity.Data.TodayCheckedIn {
		return checkinResultFromActivity("already", "今日已签到", activity), nil
	}
	return checkinResultFromActivity("pending", "上游显示今日未签到", activity), nil
}

func (client *Client) Checkin(ctx context.Context, accountID string) (providers.CheckinResult, error) {
	credential, err := client.resolvedCredential(ctx, accountID)
	if err != nil {
		return providers.CheckinResult{}, err
	}
	// The international desktop disables its check-in feature; there is no
	// endpoint to emulate. Report a clean skip instead of a red failure.
	if credential.IsGlobal() {
		return providers.CheckinResult{Status: "skipped", Message: "WorkBuddy Global has no daily check-in"}, nil
	}
	activity, known := client.checkinStatus(ctx, accountID, credential)
	if known {
		if !*activity.Data.Active {
			return checkinResultFromActivity("skipped", "check-in activity is not active", activity), nil
		}
		// today_checked_in is the provider's own day flag; trust an explicit true
		// and skip the extra claim. A missing flag is unknown: still allow the
		// idempotent daily claim below, then require verification before success.
		if activity.Data.TodayCheckedIn != nil && *activity.Data.TodayCheckedIn {
			client.invalidateUserResource(accountID, credential.AccessToken)
			return checkinResultFromActivity("already", "今日已签到", activity), nil
		}
	}
	message, err := client.DailyCheckin(ctx, accountID)
	var already AlreadyCheckedInError
	if errors.As(err, &already) {
		client.invalidateUserResource(accountID, credential.AccessToken)
		if providers.CheckinClaimProvisional(time.Now()) {
			return providers.CheckinResult{Status: "unknown", Message: "上游日界尚未确认，稍后复核"}, nil
		}
		return providers.CheckinResult{Status: "already", Message: message}, nil
	}
	if err != nil {
		return providers.CheckinResult{}, err
	}

	// A successful HTTP envelope is not enough to prove the daily grant landed.
	// Re-read today_checked_in once; a known false answer stays retryable instead
	// of being stamped as a false success. A status outage is not counter-evidence
	// to the successful claim, but it is not proof either: record "unknown" so the
	// runtime's later reconciliation can retry instead of skipping the day.
	freshCredential := credential
	if refreshed, refreshErr := client.resolvedCredential(ctx, accountID); refreshErr == nil {
		freshCredential = refreshed
		if freshCredential.AccessToken != credential.AccessToken {
			client.invalidateUserResource(accountID, credential.AccessToken)
		}
	}
	client.invalidateUserResource(accountID, freshCredential.AccessToken)
	verified, checkedKnown, checked := client.verifyCheckinClaim(ctx, accountID, freshCredential)
	if checkedKnown && !checked {
		return providers.CheckinResult{}, fmt.Errorf("workbuddy check-in was accepted but today_checked_in is still false")
	}
	if !checkedKnown {
		return providers.CheckinResult{Status: "unknown", Message: "签到请求已提交，但上游状态暂不可确认"}, nil
	}
	return checkinResultFromActivity("success", message, verified), nil
}

var checkinVerificationRetryDelay = 500 * time.Millisecond

func (client *Client) verifyCheckinClaim(ctx context.Context, accountID string, credential Credential) (checkinActivityStatus, bool, bool) {
	activity, known := client.checkinActivity(ctx, accountID, credential)
	if known && activity.Data.TodayCheckedIn != nil {
		return activity, true, *activity.Data.TodayCheckedIn
	}
	timer := time.NewTimer(checkinVerificationRetryDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return checkinActivityStatus{}, false, false
	case <-timer.C:
	}
	activity, known = client.checkinActivity(ctx, accountID, credential)
	if known && activity.Data.TodayCheckedIn != nil {
		return activity, true, *activity.Data.TodayCheckedIn
	}
	return activity, false, false
}
