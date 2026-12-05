package custom

import (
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

// Classify maps endpoint HTTP errors onto the executor taxonomy. The status
// code decides first: 401 is auth, 402 quota, 404 model, 429 rate limit, and
// 400/422 are the request, not the account. Body keywords only refine an
// ambiguous status, so a 400 that happens to mention "authentication" or
// "insufficient" never cools the account.
func Classify(status int, body string) providers.ClassifiedError {
	safe := redactSecrets(strings.TrimSpace(body))
	text := strings.ToLower(safe)
	switch {
	case status == 401:
		return authError(status, safe)
	case status == 403:
		if mentionsQuota(text) {
			return quotaError(status, safe)
		}
		return authError(status, safe)
	case status == 402:
		return quotaError(status, safe)
	case status == 429:
		if mentionsQuota(text) {
			return quotaError(status, safe)
		}
		return providers.ClassifiedError{
			Kind:    accounts.KindRateLimit,
			Status:  429,
			Message: firstNonEmpty(safe, "custom endpoint rate limited"),
		}
	case status == 404:
		return providers.ClassifiedError{Kind: accounts.KindModelNotAvailable, Status: 404, Message: safe}
	case status == 400 || status == 422:
		return providers.ClassifiedError{Kind: accounts.KindInvalidRequest, Status: status, Message: safe}
	case status == 499:
		return providers.ClassifiedError{Kind: accounts.KindCanceled, Status: 499, Message: safe}
	case status >= 500 || status == 0:
		// Some relays report an empty balance as a 5xx; a transport failure
		// with no status can only be described by the body.
		if mentionsQuota(text) {
			return quotaError(status, safe)
		}
		if status == 0 && mentionsAuth(text) {
			return authError(status, safe)
		}
		return providers.ClassifiedError{
			Kind:    accounts.KindUnavailable,
			Status:  firstStatus(status, 502),
			Message: firstNonEmpty(safe, "custom endpoint unavailable"),
		}
	}
	if status >= 400 {
		return providers.ClassifiedError{Kind: accounts.KindUnavailable, Status: status, Message: safe}
	}
	return providers.ClassifiedError{}
}

func authError(status int, safe string) providers.ClassifiedError {
	return providers.ClassifiedError{
		Kind:    accounts.KindAuth,
		Status:  firstStatus(status, 401),
		Message: firstNonEmpty(safe, "custom endpoint rejected the credential"),
	}
}

func quotaError(status int, safe string) providers.ClassifiedError {
	return providers.ClassifiedError{
		Kind:    accounts.KindQuota,
		Status:  firstStatus(status, 402),
		Message: firstNonEmpty(safe, "custom endpoint quota exhausted"),
	}
}

func mentionsQuota(text string) bool {
	for _, keyword := range []string{"insufficient", "balance", "quota", "余额", "额度"} {
		if strings.Contains(text, keyword) {
			return true
		}
	}
	return false
}

func mentionsAuth(text string) bool {
	for _, keyword := range []string{"invalid api key", "unauthorized", "authentication"} {
		if strings.Contains(text, keyword) {
			return true
		}
	}
	return false
}

func newProviderError(status int, body string) *providers.Error {
	classified := Classify(status, body)
	return &providers.Error{
		Kind:    classified.Kind,
		Status:  classified.Status,
		Message: classified.Message,
	}
}

func firstStatus(status, fallback int) int {
	if status > 0 {
		return status
	}
	return fallback
}
