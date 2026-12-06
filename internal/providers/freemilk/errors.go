package freemilk

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

var bearerPattern = regexp.MustCompile(`(?i)bearer\s+\S+`)

func redactSecrets(text string) string {
	if text == "" {
		return text
	}
	return bearerPattern.ReplaceAllString(text, "Bearer [redacted]")
}

// Classify maps FreeMilk HTTP errors onto the executor taxonomy.
func Classify(status int, body string) providers.ClassifiedError {
	safe := redactSecrets(strings.TrimSpace(body))
	message := errorMessage(safe)
	combined := strings.ToLower(message + " " + safe)

	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden ||
		strings.Contains(combined, "invalid or expired refresh token") ||
		strings.Contains(combined, "missing or invalid authorization") ||
		strings.Contains(combined, "not supported"):
		return providers.ClassifiedError{
			Kind:    accounts.KindAuth,
			Status:  firstStatus(status, http.StatusUnauthorized),
			Message: firstNonEmpty(message, "freemilk credentials rejected"),
		}
	case strings.Contains(combined, "allowance") || strings.Contains(combined, "out of sips") ||
		strings.Contains(combined, "insufficient") || strings.Contains(combined, "quota"):
		return providers.ClassifiedError{
			Kind:    accounts.KindQuota,
			Status:  firstStatus(status, http.StatusTooManyRequests),
			Message: firstNonEmpty(message, "freemilk allowance used up"),
		}
	case status == http.StatusTooManyRequests || strings.Contains(combined, "rate limit") || strings.Contains(combined, "too many"):
		return providers.ClassifiedError{
			Kind:    accounts.KindRateLimit,
			Status:  firstStatus(status, http.StatusTooManyRequests),
			Message: firstNonEmpty(message, "freemilk rate limited"),
		}
	case status == http.StatusNotFound:
		return providers.ClassifiedError{Kind: accounts.KindModelNotAvailable, Status: status, Message: firstNonEmpty(message, safe)}
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		return providers.ClassifiedError{Kind: accounts.KindInvalidRequest, Status: status, Message: firstNonEmpty(message, safe)}
	case status >= 500 || status == 0:
		return providers.ClassifiedError{
			Kind:    accounts.KindUnavailable,
			Status:  firstStatus(status, http.StatusBadGateway),
			Message: firstNonEmpty(message, "freemilk upstream unavailable"),
		}
	}
	if safe != "" && status >= 400 {
		return providers.ClassifiedError{Kind: accounts.KindUnavailable, Status: status, Message: firstNonEmpty(message, safe)}
	}
	return providers.ClassifiedError{}
}

func errorMessage(body string) string {
	var envelope struct {
		Detail any `json:"detail"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil || envelope.Detail == nil {
		return strings.TrimSpace(body)
	}
	switch detail := envelope.Detail.(type) {
	case string:
		return detail
	default:
		encoded, err := json.Marshal(detail)
		if err != nil {
			return body
		}
		return string(encoded)
	}
}

func firstStatus(status, fallback int) int {
	if status > 0 {
		return status
	}
	return fallback
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
