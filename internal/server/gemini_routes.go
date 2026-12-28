package server

import (
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/endpoint"
)

func (s *Server) handleGeminiRoute(w http.ResponseWriter, r *http.Request) {
	if r != nil && r.Method == http.MethodOptions {
		w.Header().Set("Allow", "GET, POST, OPTIONS")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if _, _, ok := endpoint.ParseGeminiGenerateContentPath(r.URL.Path); ok {
		s.gatewayHandler().HandleGeminiGenerateContent(w, r)
		return
	}
	writeGoogleRouteError(w, http.StatusNotFound, "unknown_endpoint", "Unsupported Gemini endpoint: "+r.URL.Path)
}

func writeGoogleRouteError(w http.ResponseWriter, status int, code, message string) {
	if status < 400 {
		status = http.StatusBadRequest
	}
	w.Header().Set("X-CLI2API-Error-Source", "gateway")
	writeJSON(w, status, map[string]any{"error": map[string]any{
		"code": status, "message": message, "status": googleStatus(status),
		"details": []map[string]any{{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": code}},
	}})
}

func googleStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusNotImplemented:
		return "UNIMPLEMENTED"
	case http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	}
	if status >= 500 {
		return "INTERNAL"
	}
	return "INVALID_ARGUMENT"
}

func wantsGeminiEnvelope(path string) bool {
	return path == endpoint.GeminiModelsPath || strings.HasPrefix(path, endpoint.GeminiModelsPath+"/")
}

func writeAnthropicRouteError(w http.ResponseWriter, status int, errorType, message string) {
	if status < 400 {
		status = http.StatusBadRequest
	}
	if errorType == "" {
		errorType = "api_error"
	}
	w.Header().Set("X-CLI2API-Error-Source", "gateway")
	writeJSON(w, status, map[string]any{"type": "error", "error": map[string]any{
		"type": errorType, "message": message,
	}})
}
