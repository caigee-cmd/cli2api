package custom

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func redactSecrets(text string) string {
	return providers.RedactUpstreamBody(normalizedUpstreamText(text), 0)
}

func normalizedUpstreamText(text string) string {
	return string(providers.NormalizeJSONBody([]byte(text)))
}

// Classify maps endpoint HTTP errors onto the executor taxonomy. Known relay
// state envelopes such as GROUP_CLOSED are handled first because they can
// arrive with a generic 4xx despite being provider availability failures. For
// ordinary responses the status code decides first: 401 is auth, 402 quota,
// 404 model, 429 rate limit, and 400/422 are the request, not the account.
// Body keywords only refine an ambiguous status, so a 400 that happens to
// mention "authentication" or "insufficient" never cools the account.
func Classify(status int, body string) providers.ClassifiedError {
	safe := redactSecrets(strings.TrimSpace(body))
	text := strings.ToLower(safe)
	if groupUnavailable(text) {
		// A relay can report a temporarily closed account group either as a
		// 2xx catalog envelope or as a generic 4xx. It is a provider
		// availability state, not a malformed client request: another member
		// of a cross-provider aggregate must still get a chance to serve.
		return providers.ClassifiedError{
			Kind:    accounts.KindUnavailable,
			Status:  http.StatusServiceUnavailable,
			Message: firstNonEmpty(safe, "custom endpoint group is not open"),
		}
	}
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
	code, message := errorFields(body)
	if message != "" {
		// Keep the typed error actionable and bounded. The raw envelope is
		// already preserved by Classify for callers that need it; logs and
		// client-facing error text should carry the human-readable message
		// rather than a second JSON nesting layer.
		classified.Message = redactSecrets(message)
	}
	return &providers.Error{
		Kind:    classified.Kind,
		Status:  classified.Status,
		Message: classified.Message,
		Code:    code,
	}
}

// groupUnavailable recognizes relay-specific "group is closed" responses.
// These responses are commonly returned with HTTP 200 or a generic 400 while
// the account itself is healthy; surfacing them as invalid_request would stop
// cross-provider failover.
func groupUnavailable(lower string) bool {
	return strings.Contains(lower, "group_closed") ||
		strings.Contains(lower, "group_not_open") ||
		strings.Contains(lower, "api key 所属分组未到开启时间") ||
		strings.Contains(lower, "分组未到开启时间") ||
		strings.Contains(lower, "分组尚未开启")
}

// errorFields extracts the upstream error code and message from the common
// top-level and nested error envelopes without letting a catalog decode error
// hide the useful provider message.
func errorFields(body string) (code, message string) {
	text := strings.TrimSpace(normalizedUpstreamText(body))
	if text == "" {
		return "", ""
	}
	var payload map[string]any
	if json.Unmarshal([]byte(text), &payload) != nil {
		return "", ""
	}
	code, message = errorFieldsFromMap(payload)
	if code != "" && message != "" {
		return code, message
	}
	if nested, ok := payload["error"].(map[string]any); ok {
		nestedCode, nestedMessage := errorFieldsFromMap(nested)
		code = firstNonEmpty(code, nestedCode)
		message = firstNonEmpty(message, nestedMessage)
	}
	if nested, ok := payload["data"].(map[string]any); ok {
		nestedCode, nestedMessage := errorFieldsFromMap(nested)
		code = firstNonEmpty(code, nestedCode)
		message = firstNonEmpty(message, nestedMessage)
	}
	if message == "" {
		if text, ok := payload["error"].(string); ok {
			message = strings.TrimSpace(text)
		}
	}
	return code, message
}

func errorFieldsFromMap(payload map[string]any) (code, message string) {
	code = scalarString(payload["code"])
	message = scalarString(payload["message"])
	if message == "" {
		message = scalarString(payload["msg"])
	}
	return code, message
}

func scalarString(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case json.Number:
		return typed.String()
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	default:
		return ""
	}
}

func firstStatus(status, fallback int) int {
	if status > 0 {
		return status
	}
	return fallback
}
