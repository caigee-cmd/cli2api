package deveco

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// usageQuotaWindow is one account-level DevEco quota window. The upstream
// expands `usage` by model name, but every entry is the same shared pool. We
// take the first valid entry deterministically instead of summing duplicates.
type usageQuotaWindow struct {
	Enabled       bool                        `json:"enabled"`
	PeriodHours   int                         `json:"periodHours"`
	NextResetTime string                      `json:"nextResetTime"`
	Usage         map[string]usageQuotaAmount `json:"usage"`
}

type usageQuotaAmount struct {
	Total     *float64 `json:"total"`
	Used      *float64 `json:"used"`
	Remaining *float64 `json:"remaining"`
}

type usageQuotaEnvelope struct {
	Code     *int   `json:"code"`
	Message  string `json:"message"`
	ErrorMsg string `json:"errorMsg"`
	Data     struct {
		UserHourly  usageQuotaWindow `json:"userHourly"`
		UserWeekly  usageQuotaWindow `json:"userWeekly"`
		UserMonthly usageQuotaWindow `json:"userMonthly"`
	} `json:"data"`
}

// Quota reads DevEco's real account-level token pool. The endpoint uses the
// short-lived access token, not the long-lived JWT, and never participates in
// chat readiness or cooldown state.
func (c *Client) Quota(ctx context.Context, accountID string) (*providers.QuotaInfo, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, err
	}
	access := strings.TrimSpace(credential.AccessToken)
	if access == "" {
		return nil, fmt.Errorf("deveco quota: access token unavailable; re-login required")
	}
	raw, status, err := c.do(ctx, accountID, http.MethodPost, c.base()+usageQuotaPath, []byte("{}"), func(h http.Header) {
		h.Set("Authorization", "Bearer "+access)
		h.Set("Content-Type", "application/json")
		h.Set("Accept", "*/*")
		h.Set("lang", "en")
		h.Set("Chat-Id", randomHex(16))
		h.Set("User-Agent", "deveco/"+clientVersion)
	})
	if err != nil {
		return nil, fmt.Errorf("deveco quota: %w", err)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, &providers.Error{
			Kind: accounts.KindAuth, Status: status, Code: "unauthorized",
			Message: "DevEco Code rejected the access token; re-login required",
		}
	}
	if status < 200 || status >= 300 {
		classified := classifyDetailed(status, string(raw))
		if classified.Kind == "" {
			classified = classification{Kind: accounts.KindUnavailable, Status: http.StatusBadGateway, Message: fmt.Sprintf("deveco quota: HTTP %d", status)}
		}
		return nil, providerErrorFromClassified(classified)
	}
	var envelope usageQuotaEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("deveco quota: invalid json")
	}
	if envelope.Code != nil && *envelope.Code != http.StatusOK {
		message := firstNonEmpty(strings.TrimSpace(envelope.Message), strings.TrimSpace(envelope.ErrorMsg), "quota query failed")
		return nil, &providers.Error{
			Kind: accounts.KindUnavailable, Status: http.StatusBadGateway,
			Code: "deveco_quota_query", Message: message,
		}
	}
	return quotaInfoFromEnvelope(envelope, time.Now().UTC())
}

func quotaInfoFromEnvelope(envelope usageQuotaEnvelope, fetchedAt time.Time) (*providers.QuotaInfo, error) {
	type candidate struct {
		window providers.QuotaWindow
	}
	candidates := make([]candidate, 0, 3)
	for _, item := range []struct {
		id    string
		label string
		raw   usageQuotaWindow
	}{
		{id: "daily", label: "24-Hour Limit", raw: envelope.Data.UserHourly},
		{id: "weekly", label: "Weekly Limit", raw: envelope.Data.UserWeekly},
		{id: "monthly", label: "Monthly Limit", raw: envelope.Data.UserMonthly},
	} {
		if !item.raw.Enabled {
			continue
		}
		total, used, remaining, ok := firstQuotaAmount(item.raw.Usage)
		if !ok || total <= 0 {
			continue
		}
		percentage := clampPercent(used / total * 100)
		candidate := candidate{window: providers.QuotaWindow{
			ID: item.id, Label: item.label,
			Used: used, Total: total, Remaining: remaining,
			Percentage: percentage, Unit: "tokens",
			ResetAt:  devecoResetAt(item.raw.NextResetTime),
			Exceeded: remaining <= 0 || percentage >= 100,
		}}
		candidates = append(candidates, candidate)
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("deveco quota: upstream returned no enabled usage window")
	}

	// Use the tightest enabled window for the headline meter. Multiple enabled
	// windows stay visible so the panel can show their resets independently.
	tightest := candidates[0]
	for _, current := range candidates[1:] {
		if current.window.Percentage > tightest.window.Percentage ||
			(current.window.Percentage == tightest.window.Percentage && current.window.Remaining < tightest.window.Remaining) {
			tightest = current
		}
	}
	windows := make([]providers.QuotaWindow, 0, len(candidates))
	exceeded := true
	for _, candidate := range candidates {
		windows = append(windows, candidate.window)
		if candidate.window.Remaining > 0 {
			exceeded = false
		}
	}
	return &providers.QuotaInfo{
		Used:       tightest.window.Used,
		Total:      tightest.window.Total,
		Remaining:  tightest.window.Remaining,
		Percentage: tightest.window.Percentage,
		Unit:       "tokens",
		Exceeded:   exceeded,
		FetchedAt:  fetchedAt.Format(time.RFC3339),
		Windows:    windows,
		ProviderID: ProviderID,
	}, nil
}

func firstQuotaAmount(values map[string]usageQuotaAmount) (total, used, remaining float64, ok bool) {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := values[key]
		if value.Total == nil || value.Used == nil || !finite(*value.Total) || !finite(*value.Used) || *value.Total <= 0 {
			continue
		}
		total = *value.Total
		used = math.Max(0, *value.Used)
		remaining = math.Max(0, total-used)
		if value.Remaining != nil && finite(*value.Remaining) {
			remaining = math.Max(0, *value.Remaining)
		}
		return total, used, remaining, true
	}
	return 0, 0, 0, false
}

func finite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func clampPercent(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0
	}
	if value > 100 {
		return 100
	}
	return value
}

func devecoResetAt(value string) string {
	text := strings.TrimSpace(value)
	if text == "" {
		return ""
	}
	beijing := time.FixedZone("Asia/Shanghai", 8*60*60)
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339} {
		if parsed, err := time.ParseInLocation(layout, text, beijing); err == nil {
			return parsed.UTC().Format(time.RFC3339)
		}
	}
	return ""
}
