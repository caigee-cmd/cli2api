package doubaowork

import (
	"context"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Check-in is READ-ONLY. DO NOT ADD A CLAIM/REWARD REQUEST.
//
// The upstream daily check-in reward can only be claimed in the Doubao desktop
// client. A write to any claim/reward endpoint has been observed to consume the
// account's reward for the current day even when the call fails, and the loss is
// not reversible or recoverable — the user must wait until the next day. Any
// "let me just try claiming" code path directly costs the user quota. This
// capability therefore only ever reads status and never returns "success".
//
//   - claimed today -> Status "already"
//   - not claimed / not eligible -> Status "skipped" ("需去豆包电脑版手动领取")
//   - never returns "success", never POSTs a claim/reward endpoint.

const (
	campaignScene = "pc_incentive_task_mvp_v3"
	signinTask    = "daily_signin"
	checkinPath   = "/alice/ug/campaign/v3/detail/"
)

// checkinState is the parsed read-only check-in status.
type checkinState struct {
	Found     bool // The daily task includes an explicit checked_in_today value.
	Claimed   bool
	Points    int
	Streak    int
	Claimable bool
}

// readCheckin parses the campaign detail payload for the daily-signin task.
func readCheckin(detail map[string]any) checkinState {
	data, _ := detail["data"].(map[string]any)
	if data == nil {
		data = detail
	}
	tasks := asSlice(data["tasks"])
	if tasks == nil {
		if group, ok := data["campaign_group"].(map[string]any); ok {
			tasks = asSlice(group["tasks"])
		}
	}
	for _, taskRaw := range tasks {
		task, _ := taskRaw.(map[string]any)
		if asString(task["campaign_code"]) != signinTask {
			continue
		}
		daily, _ := task["daily_checkin"].(map[string]any)
		flag := daily["checked_in_today"]
		claimed, ok := flag.(bool)
		if !ok {
			// Accept explicit string booleans, but never coerce a missing flag to false.
			switch strings.ToLower(asString(flag)) {
			case "true":
				claimed = true
			case "false":
				claimed = false
			default:
				continue
			}
		}
		state := checkinState{
			Found:     true,
			Claimed:   claimed,
			Claimable: intOf(task["task_status"]) == 2,
		}
		reward, _ := daily["reward"].(map[string]any)
		points, _ := numOf(reward["reward_amount"])
		streak, _ := numOf(daily["continuous_days"])
		state.Points = int(points)
		state.Streak = int(streak)
		return state
	}
	return checkinState{}
}

// Checkin implements providers.AccountCheckiner as a read-only status query.
func (c *Client) Checkin(ctx context.Context, accountID string) (providers.CheckinResult, error) {
	result, err := c.CheckinStatus(ctx, accountID)
	if result.Status == "pending" || result.Status == "unknown" {
		result.Status = "skipped" // This adapter can report the state, but cannot claim.
	}
	return result, err
}

func (c *Client) CheckinStatus(ctx context.Context, accountID string) (providers.CheckinResult, error) {
	sess := c.sessionFor(accountID)
	if err := sess.ready(ctx); err != nil {
		return providers.CheckinResult{Status: "error", Message: err.Error()}, nil
	}

	sess.mu.Lock()
	group := firstNonEmpty(sess.campaignGroup(), campaignScene)
	sess.mu.Unlock()
	// The detail endpoint is a read-only lookup with a JSON request body.
	detail, err := sess.json(ctx, "POST", checkinPath, map[string]string{"campaign_group_code": group}, nil)
	if err != nil {
		if typed, ok := err.(*providers.Error); ok && typed.Kind == "auth" {
			return providers.CheckinResult{Status: "error", Message: "登录已失效：" + typed.Message}, nil
		}
		if strings.Contains(strings.ToLower(err.Error()), "campaign not found") {
			return providers.CheckinResult{Status: "unknown", Message: "未找到签到活动，今日签到状态未知"}, nil
		}
		return providers.CheckinResult{Status: "error", Message: err.Error()}, nil
	}

	state := readCheckin(detail)
	earliest := doubaoEarliestClock(detail)
	if !state.Found {
		return providers.CheckinResult{Status: "unknown", Message: "活动详情未返回今日签到状态", EarliestCheckin: earliest}, nil
	}
	if state.Claimed {
		message := "今天已签到"
		if state.Streak > 0 {
			message = "今天已签到，连续 " + itoa(state.Streak) + " 天"
		}
		return providers.CheckinResult{Status: "already", Message: message, RewardCredits: float64(state.Points), Streak: state.Streak, EarliestCheckin: earliest}, nil
	}
	message := "今日未签到，可在豆包电脑版查看领取条件"
	if state.Claimable {
		message = "今日未签到，请在豆包电脑版领取"
	}
	return providers.CheckinResult{Status: "pending", Message: message, RewardCredits: float64(state.Points), EarliestCheckin: earliest}, nil
}

func doubaoEarliestClock(detail map[string]any) string {
	data, _ := detail["data"].(map[string]any)
	if data == nil {
		data = detail
	}
	for _, container := range []map[string]any{data, detail} {
		for _, key := range []string{"start_time", "startTime", "begin_time"} {
			if clock := providers.CheckinClockFromText(asString(container[key])); clock != "" {
				return clock
			}
		}
	}
	return "00:00"
}
