package gateway

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr builds a plain OpenAI-style error envelope. The error type follows
// the HTTP status so a bare status-only failure still carries a meaningful
// type; callers holding a Classified use writeTypedErr with openaiErrorType.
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
// vocabulary. Kind is authoritative because Classify derives it from the
// upstream status, body and nested kind; Type is only a hint, and it defaults
// to generic values ("api_error", "invalid_request_error") that would hide a
// rate-limit, auth or model-availability rejection. When Kind says nothing
// specific, a recognized upstream Type wins, then Status supplies the fallback.
func openaiErrorType(classified executor.Classified) string {
	switch classified.Kind {
	case accounts.KindModelNotAvailable:
		return "model_not_found"
	case accounts.KindInvalidRequest:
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
	switch typ := strings.TrimSpace(classified.Type); typ {
	case "invalid_request_error", "authentication_error", "permission_error",
		"rate_limit_error", "insufficient_quota", "model_not_found":
		return typ
	}
	return openaiErrorTypeForStatus(classified.Status)
}

// openaiErrorTypeForStatus is the status-only fallback. 404 stays a generic
// invalid_request_error: only a classified model-availability failure earns
// model_not_found, so an unrelated missing route is not mislabelled as a
// model problem.
func openaiErrorTypeForStatus(status int) string {
	switch {
	case status == http.StatusUnauthorized:
		return "authentication_error"
	case status == http.StatusForbidden:
		return "permission_error"
	case status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case status == http.StatusBadRequest || status == http.StatusNotFound ||
		status == http.StatusUnprocessableEntity ||
		status == http.StatusRequestEntityTooLarge:
		return "invalid_request_error"
	default:
		return "api_error"
	}
}

// OpenAIErrorTypeForStatus exposes the status-only mapping so the server
// middleware (API-key auth, console guard) writes the same error.type
// vocabulary as the public gateway instead of a hard-coded api_error.
func OpenAIErrorTypeForStatus(status int) string {
	return openaiErrorTypeForStatus(status)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
