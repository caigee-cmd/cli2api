package opencode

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
	_, explicit, err := credential.explicitBase()
	if err != nil {
		return nil, err
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, err
	}
	return readUsage(ctx, client, usageCandidates(account.ProviderRegion, base, explicit), credential.APIKey)
}

// usageCandidates lists the usage URLs for one account. Zen has no public
// usage route, so a 404 stays unknown. A default Go account retries the
// documented inference URL when the chat base has no usage route. An explicit
// base is never rewritten.
func usageCandidates(region, base string, explicit bool) []string {
	primary := usageURL(base)
	if explicit || strings.EqualFold(strings.TrimSpace(region), RegionZen) {
		return []string{primary}
	}
	if InferenceGoUsageURL == primary {
		return []string{primary}
	}
	return []string{primary, InferenceGoUsageURL}
}

func readUsage(ctx context.Context, client *http.Client, urls []string, apiKey string) (*providers.QuotaInfo, error) {
	for _, rawURL := range urls {
		info, missing, err := fetchUsage(ctx, client, rawURL, apiKey)
		if err != nil || !missing {
			return info, err
		}
	}
	return nil, nil
}

func fetchUsage(ctx context.Context, client *http.Client, rawURL, apiKey string) (*providers.QuotaInfo, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent())
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, false, err
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return nil, true, nil
	}
	if resp.StatusCode >= 300 {
		return nil, false, newProviderError(resp.StatusCode, usageErrorText(body))
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, false, nil
	}
	info, err := parseUsage(body, time.Now().UTC())
	return info, false, err
}

// usageErrorText prefers the documented error envelope so a 401 or 403
// refresh reports the upstream sentence instead of the raw JSON.
func usageErrorText(body []byte) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return ""
	}
	var envelope struct {
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(trimmed, &envelope) == nil {
		if text := firstNonEmpty(envelope.Error.Message, envelope.Message); text != "" {
			return text
		}
	}
	return string(trimmed)
}

func parseUsage(body []byte, fetchedAt time.Time) (*providers.QuotaInfo, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &root); err != nil {
		return nil, fmt.Errorf("opencode usage: %w", err)
	}
	source := root
	if raw, ok := root["usage"]; ok {
		nested := bytes.TrimSpace(raw)
		if len(nested) == 0 || bytes.Equal(nested, []byte("null")) {
			return nil, nil
		}
		var wrapped map[string]json.RawMessage
		if err := json.Unmarshal(nested, &wrapped); err != nil {
			return nil, fmt.Errorf("opencode usage: %w", err)
		}
		source = wrapped
	}
	windows := make([]providers.QuotaWindow, 0, 3)
	tightest := -1.0
	add := func(id, label, key string) error {
		raw, ok := source[key]
		if !ok {
			return nil
		}
		window, present, err := parseUsageWindow(raw)
		if err != nil || !present {
			return err
		}
		windows = append(windows, providers.QuotaWindow{
			ID: id, Label: label,
			Used: window.percent, Total: 100, Remaining: window.remaining,
			Percentage: window.percent, Unit: QuotaUnit,
			ResetAt: window.resetAt, Exceeded: window.exceeded,
		})
		if tightest < 0 || window.percent > tightest {
			tightest = window.percent
		}
		return nil
	}
	// fiveHour matches the account-card label map. weekly and monthly already do.
	// The ids are stored on this account's snapshot only.
	for _, item := range []struct{ id, label, key string }{
		{"fiveHour", "5-Hour Limit", "rolling"},
		{"weekly", "Weekly Limit", "weekly"},
		{"monthly", "Monthly Limit", "monthly"},
	} {
		if err := add(item.id, item.label, item.key); err != nil {
			return nil, err
		}
	}
	if tightest < 0 {
		return nil, nil
	}
	exceeded := tightest >= 100
	remaining := 100 - tightest
	if remaining < 0 {
		remaining = 0
	}
	for _, window := range windows {
		if window.Exceeded {
			exceeded = true
		}
	}
	return &providers.QuotaInfo{
		Used: tightest, Total: 100, Remaining: remaining,
		Percentage: tightest, Unit: QuotaUnit, Exceeded: exceeded,
		FetchedAt: fetchedAt.Format(time.RFC3339), Windows: windows,
		ProviderID: ProviderID,
	}, nil
}

type parsedWindow struct {
	percent   float64
	remaining float64
	resetAt   string
	exceeded  bool
}

// parseUsageWindow reads one official window. A null or empty object is
// absent, not a zero reading. Percent may exceed 100; the card bar caps
// itself, and the stored number stays the upstream value.
func parseUsageWindow(raw json.RawMessage) (parsedWindow, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return parsedWindow{}, false, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return parsedWindow{}, false, fmt.Errorf("opencode usage window: %w", err)
	}
	percent, hasPercent := firstNumber(obj, "percent", "percentage")
	status, hasStatus := firstString(obj, "status")
	limited := rawBool(firstRaw(obj, "limited"))
	// An empty object is not a zero reading. A status or limited flag with
	// no percent is a real 0% window.
	if !hasPercent && !hasStatus && !limited {
		return parsedWindow{}, false, nil
	}
	if percent < 0 {
		percent = 0
	}
	remaining := 100 - percent
	if remaining < 0 {
		remaining = 0
	}
	return parsedWindow{
		percent:   percent,
		remaining: remaining,
		resetAt:   normalizeReset(firstRaw(obj, "resetsAt", "resetAt", "resets_at", "reset_at")),
		exceeded:  percent >= 100 || usageExceeded(status) || limited,
	}, true, nil
}

func firstRaw(obj map[string]json.RawMessage, keys ...string) json.RawMessage {
	for _, key := range keys {
		if raw, ok := obj[key]; ok {
			return raw
		}
	}
	return nil
}

func firstNumber(obj map[string]json.RawMessage, keys ...string) (float64, bool) {
	for _, key := range keys {
		raw := bytes.TrimSpace(obj[key])
		if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
			continue
		}
		var number float64
		if json.Unmarshal(raw, &number) == nil {
			return number, true
		}
		var text string
		if json.Unmarshal(raw, &text) == nil {
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}
			number, err := strconv.ParseFloat(text, 64)
			if err == nil {
				return number, true
			}
		}
	}
	return 0, false
}

func firstString(obj map[string]json.RawMessage, keys ...string) (string, bool) {
	for _, key := range keys {
		raw := bytes.TrimSpace(obj[key])
		if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
			continue
		}
		var text string
		if json.Unmarshal(raw, &text) == nil {
			return strings.TrimSpace(text), true
		}
	}
	return "", false
}

func normalizeReset(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		text = strings.TrimSpace(text)
		if text == "" {
			return ""
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if parsed, err := time.Parse(layout, text); err == nil {
				return parsed.UTC().Format(time.RFC3339)
			}
		}
		return ""
	}
	number, ok := rawNumber(raw)
	if !ok || number <= 0 {
		return ""
	}
	seconds := int64(number)
	if seconds > 1_000_000_000_000 {
		seconds /= 1000
	}
	return time.Unix(seconds, 0).UTC().Format(time.RFC3339)
}

func rawNumber(raw json.RawMessage) (float64, bool) {
	var number float64
	if json.Unmarshal(raw, &number) == nil {
		return number, true
	}
	return 0, false
}

func rawBool(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return false
	}
	var value bool
	return json.Unmarshal(raw, &value) == nil && value
}

func usageExceeded(status string) bool {
	// The public usage route uses "ok" and "rate-limited". Older payloads
	// and the console client also say exceeded, exhausted, depleted, or limited.
	switch normalizeStatus(status) {
	case "exceeded", "exhausted", "depleted", "ratelimited", "limited":
		return true
	default:
		return false
	}
}

var statusNormReplacer = strings.NewReplacer("-", "", "_", "", " ", "")

func normalizeStatus(status string) string {
	status = strings.ToLower(strings.TrimSpace(status))
	return statusNormReplacer.Replace(status)
}
