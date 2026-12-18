package gateway

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/executor"
)

// ErrorSourceHeader distinguishes a gateway-originated error (local auth,
// limits, routing, request validation) from an upstream provider answer.
const ErrorSourceHeader = "X-CLI2API-Error-Source"

// setErrorSourceHeader writes the error source header unless a classified
// response already set it.
func setErrorSourceHeader(w http.ResponseWriter, source string) {
	if source != executor.CooldownSourceUpstream {
		source = executor.CooldownSourceGateway
	}
	w.Header().Set(ErrorSourceHeader, source)
}

func setClassifiedErrorHeaders(w http.ResponseWriter, classified executor.Classified) {
	setErrorSourceHeader(w, classified.Source)
	w.Header().Set("X-Qoder-Error-Kind", classified.Kind)
	if classified.Failover {
		w.Header().Set("X-Qoder-Failover", "1")
	} else {
		w.Header().Set("X-Qoder-Failover", "0")
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeClassifiedJSON(w, status, "api_error", code, msg)
}

func writeClassifiedJSON(w http.ResponseWriter, status int, typ, code, msg string) {
	if strings.TrimSpace(typ) == "" {
		typ = "api_error"
	}
	if w.Header().Get(ErrorSourceHeader) == "" {
		setErrorSourceHeader(w, executor.CooldownSourceGateway)
	}
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    typ,
			"code":    code,
		},
	})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
