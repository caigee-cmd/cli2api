package server

import (
	"log"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/endpoint"
	"github.com/caigee-cmd/cli2api/internal/executor"
	appupdate "github.com/caigee-cmd/cli2api/internal/update"
)

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isOpenAIEndpoint(r.URL.Path) {
			// Allocate the request ID before authentication, maintenance and
			// parsing so every rejection (401, 503, bad body) can be correlated.
			// The gateway reuses this value instead of minting one later.
			id := s.newRequestID()
			w.Header().Set("X-Request-Id", id)
			// Anthropic SDKs read `request-id`; OpenAI SDKs read `x-request-id`.
			// Emitting both keeps either client's error message correlatable.
			w.Header().Set("request-id", id)
			r = r.WithContext(executor.WithEntryRequestID(r.Context(), id))
			setOpenAICORSHeaders(w, r)
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		if s.updater().Maintenance.Load() && appupdate.BlocksDuringUpdate(r.URL.Path) {
			logRequestRejection(r, http.StatusServiceUnavailable, "service_updating")
			writeProtocolErr(w, r, http.StatusServiceUnavailable, "service_updating", "Service update in progress")
			return
		}
		s.mux.ServeHTTP(w, r)
	})
}

func (s *Server) newRequestID() string {
	if s != nil && s.RequestID != nil {
		return s.RequestID()
	}
	return accounts.NewRequestID()
}

// logRequestRejection leaves a correlatable trace for failures that happen
// before any handler (and therefore before any request log row exists).
func logRequestRejection(r *http.Request, status int, code string) {
	id := executor.EntryRequestIDFromContext(r.Context())
	if id == "" {
		return
	}
	log.Printf("request rejected id=%s path=%s status=%d code=%s", id, r.URL.Path, status, code)
}

func isOpenAIEndpoint(path string) bool {
	switch path {
	case endpoint.ModelsPath, endpoint.ChatCompletionsPath, endpoint.MessagesPath, endpoint.ResponsesPath:
		return true
	default:
		return false
	}
}

// setUISecurityHeaders applies browser-facing hardening to the authenticated
// operator console and its static assets only. These headers are deliberately
// NOT set on the OpenAI/Anthropic gateway endpoints, where client SDKs parse
// the protocol body and the public surface is the API itself.
func setUISecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
}

// withUISecurityHeaders wraps a console UI handler so every HTML/asset response
// carries the same browser hardening headers.
func withUISecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setUISecurityHeaders(w)
		next.ServeHTTP(w, r)
	})
}

func setOpenAICORSHeaders(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("Access-Control-Allow-Origin", "*")
	header.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	requestedHeaders := strings.TrimSpace(r.Header.Get("Access-Control-Request-Headers"))
	if requestedHeaders == "" {
		requestedHeaders = "Authorization, Content-Type, X-API-Key, X-Requested-With"
	}
	header.Set("Access-Control-Allow-Headers", requestedHeaders)
	header.Set("Access-Control-Expose-Headers", "X-Request-Id, request-id, Retry-After, X-Qoder-Account, X-CLI2API-Account, X-CLI2API-Provider")
	header.Set("Access-Control-Max-Age", "600")
}

func (s *Server) withAPIKey(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		identity, ok := s.Auth.Authenticate(r.Context(), r)
		if !ok {
			logRequestRejection(r, http.StatusUnauthorized, "invalid_api_key")
			writeProtocolErr(w, r, http.StatusUnauthorized, "invalid_api_key", "Missing/invalid API key")
			return
		}
		if identity.Kind == auth.KindKey && s.TouchKey != nil {
			s.TouchKey(r.Context(), identity.KeyID)
		}
		next(w, r.WithContext(auth.WithIdentity(r.Context(), identity)))
	}
}

func (s *Server) withConsoleKey(next http.HandlerFunc) http.HandlerFunc {
	return s.withAPIKey(func(w http.ResponseWriter, r *http.Request) {
		identity, _ := auth.IdentityFrom(r.Context())
		if !identity.Console() {
			writeErr(w, http.StatusForbidden, "console_key_required", "This endpoint requires the console API key")
			return
		}
		next(w, r)
	})
}
