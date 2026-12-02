package opencode

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

var secretPattern = regexp.MustCompile(`(?i)bearer\s+\S+|sk-[A-Za-z0-9_\-]+`)

func redactSecrets(text string) string {
	if text == "" {
		return text
	}
	return secretPattern.ReplaceAllString(text, "[redacted]")
}

// Classify maps OpenCode HTTP errors onto the executor taxonomy.
func Classify(status int, body string) providers.ClassifiedError {
	safe := redactSecrets(strings.TrimSpace(body))
	text := strings.ToLower(safe)
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden ||
		strings.Contains(text, "invalid api key") ||
		strings.Contains(text, "invalid credential") ||
		strings.Contains(text, "unauthorized") ||
		strings.Contains(text, "authentication"):
		return providers.ClassifiedError{
			Kind:    accounts.KindAuth,
			Status:  firstStatus(status, http.StatusUnauthorized),
			Message: firstNonEmpty(safe, "invalid opencode api key"),
		}
	case status == http.StatusTooManyRequests || strings.Contains(text, "rate limit") || strings.Contains(text, "too many requests"):
		return providers.ClassifiedError{
			Kind:    accounts.KindRateLimit,
			Status:  firstStatus(status, http.StatusTooManyRequests),
			Message: firstNonEmpty(safe, "opencode rate limited"),
		}
	case status == http.StatusPaymentRequired ||
		strings.Contains(text, "insufficient") ||
		strings.Contains(text, "quota") ||
		strings.Contains(text, "credit") ||
		strings.Contains(text, "额度"):
		return providers.ClassifiedError{
			Kind:    accounts.KindQuota,
			Status:  firstStatus(status, http.StatusPaymentRequired),
			Message: firstNonEmpty(safe, "opencode quota exhausted"),
		}
	case status == http.StatusNotFound || strings.Contains(text, "model_not_found") || strings.Contains(text, "model not found"):
		return providers.ClassifiedError{
			Kind:    accounts.KindModelNotAvailable,
			Status:  firstStatus(status, http.StatusNotFound),
			Message: firstNonEmpty(safe, "opencode model is not available"),
		}
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity ||
		accounts.IsInvalidRequestText(safe) || accounts.IsPromptLimitText(safe):
		return providers.ClassifiedError{
			Kind:    accounts.KindInvalidRequest,
			Status:  firstStatus(status, http.StatusBadRequest),
			Message: safe,
		}
	case status == 499 || strings.Contains(text, "canceled"):
		return providers.ClassifiedError{Kind: accounts.KindCanceled, Status: 499, Message: safe}
	case status >= 500 || status == 0:
		return providers.ClassifiedError{
			Kind:    accounts.KindUnavailable,
			Status:  firstStatus(status, http.StatusBadGateway),
			Message: firstNonEmpty(safe, "opencode upstream unavailable"),
		}
	}
	if safe != "" && status >= 400 {
		return providers.ClassifiedError{Kind: accounts.KindUnavailable, Status: status, Message: safe}
	}
	return providers.ClassifiedError{}
}

func newProviderError(status int, body string) *providers.Error {
	classified := Classify(status, body)
	return &providers.Error{
		Kind:    classified.Kind,
		Status:  classified.Status,
		Message: classified.Message,
	}
}

func errModelRequired() error {
	return &providers.Error{
		Kind:    accounts.KindInvalidRequest,
		Status:  http.StatusBadRequest,
		Message: "opencode model is required",
	}
}

func errUnsupportedModel(model string) error {
	return &providers.Error{
		Kind:    accounts.KindModelNotAvailable,
		Status:  http.StatusBadRequest,
		Message: fmt.Sprintf("OpenCode model %q is not available on the standard gateway", model),
	}
}

func firstStatus(status, fallback int) int {
	if status > 0 {
		return status
	}
	return fallback
}
