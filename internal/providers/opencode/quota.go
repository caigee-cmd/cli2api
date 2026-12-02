package opencode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Quota reads the official usage windows. A missing usage route returns a
// nil snapshot so the console shows unknown instead of a failed probe.
func (c *Client) Quota(ctx context.Context, accountID string) (*providers.QuotaInfo, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, err
	}
	account, err := c.account(ctx, accountID)
	if err != nil {
		return nil, err
	}
	base, err := chatBase(account.ProviderRegion, credential)
	if err != nil {
		return nil, err
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, usageURL(base), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+credential.APIKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent())
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return nil, nil
	}
	if resp.StatusCode >= 300 {
		return nil, newProviderError(resp.StatusCode, string(body))
	}
	return parseUsage(body, time.Now().UTC())
}

type usageWindow struct {
	Status   string  `json:"status"`
	Percent  float64 `json:"percent"`
	ResetsAt string  `json:"resetsAt"`
}

type usageBody struct {
	Rolling *usageWindow `json:"rolling"`
	Weekly  *usageWindow `json:"weekly"`
	Monthly *usageWindow `json:"monthly"`
}

type usageEnvelope struct {
	Usage *usageBody `json:"usage"`
}

func parseUsage(body []byte, fetchedAt time.Time) (*providers.QuotaInfo, error) {
	var wrapped usageEnvelope
	if err := json.Unmarshal(body, &wrapped); err != nil {
		return nil, fmt.Errorf("opencode usage: %w", err)
	}
	usage := wrapped.Usage
	if usage == nil {
		var direct usageBody
		if err := json.Unmarshal(body, &direct); err != nil {
			return nil, fmt.Errorf("opencode usage: %w", err)
		}
		usage = &direct
	}
	windows := make([]providers.QuotaWindow, 0, 3)
	tightest := -1.0
	add := func(id, label string, window *usageWindow) {
		if window == nil {
			return
		}
		percent := window.Percent
		if percent < 0 {
			percent = 0
		}
		if percent > 100 {
			percent = 100
		}
		exceeded := percent >= 100 || usageExceeded(window.Status)
		item := providers.QuotaWindow{
			ID: id, Label: label,
			Used: percent, Total: 100, Remaining: 100 - percent,
			Percentage: percent, Unit: QuotaUnit,
			ResetAt: window.ResetsAt, Exceeded: exceeded,
		}
		windows = append(windows, item)
		if tightest < 0 || percent > tightest {
			tightest = percent
		}
	}
	// fiveHour matches the account-card label map. weekly and monthly already do.
	add("fiveHour", "5-Hour Limit", usage.Rolling)
	add("weekly", "Weekly Limit", usage.Weekly)
	add("monthly", "Monthly Limit", usage.Monthly)
	if tightest < 0 {
		return nil, nil
	}
	exceeded := tightest >= 100
	for _, window := range windows {
		if window.Exceeded {
			exceeded = true
		}
	}
	return &providers.QuotaInfo{
		Used: tightest, Total: 100, Remaining: 100 - tightest,
		Percentage: tightest, Unit: QuotaUnit, Exceeded: exceeded,
		FetchedAt: fetchedAt.Format(time.RFC3339), Windows: windows,
		ProviderID: ProviderID,
	}, nil
}

func usageExceeded(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "exceeded", "exhausted", "depleted":
		return true
	default:
		return false
	}
}
