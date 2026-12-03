package server

import (
	"encoding/json"
	"net/http"

	"github.com/caigee-cmd/cli2api/internal/endpoint"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    "api_error",
			"code":    code,
		},
	})
}

// writeProtocolErr keeps an early rejection (auth, maintenance, concurrency
// gate) in the protocol dialect of the endpoint that produced it. Messages
// clients parse the Anthropic envelope; Chat and Responses clients parse the
// OpenAI envelope.
func writeProtocolErr(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	if r != nil && r.URL.Path == endpoint.MessagesPath {
		writeJSON(w, status, map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    anthropicErrorType(status),
				"message": msg,
			},
		})
		return
	}
	writeErr(w, status, code, msg)
}

func anthropicErrorType(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	default:
		return "api_error"
	}
}
