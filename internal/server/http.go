package server

import (
	"encoding/json"
	"net/http"

	"github.com/caigee-cmd/cli2api/internal/gateway"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr keeps the middleware envelopes (API-key auth, console guard,
// update-in-progress) on the same OpenAI error.type vocabulary as the public
// gateway. A hard-coded api_error here made the most common client failures —
// a missing or invalid key — look like generic server errors.
func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    gateway.OpenAIErrorTypeForStatus(status),
			"code":    code,
		},
	})
}
