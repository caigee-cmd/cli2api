package gateway

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	_ = writeJSONResult(w, status, v)
}

// writeJSONResult is writeJSON with the write/encode error surfaced. A handler
// that records delivery must use this instead of assuming a 200 write succeeded.
func writeJSONResult(w http.ResponseWriter, status int, v any) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(v)
}

// writeErr builds a plain OpenAI-style error envelope. The error type is
// derived from the status alone; callers holding a Classified should use the
// classified-aware path so Kind/Type drive the OpenAI error type.
func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeTypedErr(w, status, openaiErrorTypeForStatus(status), code, msg)
}

func writeTypedErr(w http.ResponseWriter, status int, errType, code, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    errType,
			"code":    code,
		},
	})
}

// openaiErrorType maps a classified failure onto the OpenAI error.type
// vocabulary. A recognized upstream type wins; otherwise Kind, then Status,
// supply the fallback. Clients branch on error.type (not only on code), so a
// quota or auth rejection must not surface as a generic api_error.
func openaiErrorType(classified executor.Classified) string {
	switch strings.TrimSpace(classified.Type) {
	case "invalid_request_error", "authentication_error", "permission_error",
		"rate_limit_error", "insufficient_quota", "model_not_found", "api_error":
		return classified.Type
	}
	switch classified.Kind {
	case accounts.KindInvalidRequest, accounts.KindModelNotAvailable:
		if classified.Status == http.StatusNotFound {
			return "model_not_found"
		}
		return "invalid_request_error"
	case accounts.KindAuth:
		if classified.Status == http.StatusForbidden {
			return "permission_error"
		}
		return "authentication_error"
	case accounts.KindQuota:
		return "insufficient_quota"
	case accounts.KindRateLimit:
		return "rate_limit_error"
	}
	return openaiErrorTypeForStatus(classified.Status)
}

func openaiErrorTypeForStatus(status int) string {
	switch {
	case status == http.StatusUnauthorized:
		return "authentication_error"
	case status == http.StatusForbidden:
		return "permission_error"
	case status == http.StatusNotFound:
		return "model_not_found"
	case status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity ||
		status == http.StatusRequestEntityTooLarge:
		return "invalid_request_error"
	case status >= 500:
		return "api_error"
	default:
		return "api_error"
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
