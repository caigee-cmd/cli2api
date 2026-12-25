package server

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/core/policy"
	"github.com/caigee-cmd/cli2api/internal/core/reqtiming"
	"github.com/caigee-cmd/cli2api/internal/core/tracectx"
	"github.com/caigee-cmd/cli2api/internal/endpoint"
	appupdate "github.com/caigee-cmd/cli2api/internal/update"
)

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, trace := tracectx.WithRequest(r.Context(), r.Header.Get("traceparent"))
		r = r.WithContext(ctx)
		w.Header().Set("X-Trace-Id", trace.TraceID)
		r, consoleAPI, apiErr := resolveConsoleAPIRequest(r)
		if consoleAPI {
			w.Header().Set(endpoint.ConsoleAPIVersionHeader, endpoint.ConsoleAPIVersion)
		}
		if apiErr != nil {
			writeErr(w, http.StatusBadRequest, "unsupported_api_version", apiErr.Error())
			return
		}
		if isGatewayTimingPath(r.URL.Path) {
			r = r.WithContext(reqtiming.With(r.Context(), reqtiming.New(time.Now().UTC())))
		}
		if isOpenAIEndpoint(r.URL.Path) {
			setOpenAICORSHeaders(w, r)
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		if s.updater().Maintenance.Load() && appupdate.BlocksDuringUpdate(r.URL.Path) {
			switch {
			case wantsGeminiEnvelope(r.URL.Path):
				writeGoogleRouteError(w, http.StatusServiceUnavailable, "service_updating", "Service update in progress")
			case r.URL.Path == endpoint.MessagesPath:
				writeAnthropicRouteError(w, http.StatusServiceUnavailable, "api_error", "Service update in progress")
			default:
				writeErr(w, http.StatusServiceUnavailable, "service_updating", "Service update in progress")
			}
			return
		}
		s.mux.ServeHTTP(w, r)
	})
}

func isGatewayTimingPath(path string) bool {
	switch path {
	case endpoint.ChatCompletionsPath, endpoint.MessagesPath, endpoint.ResponsesPath,
		endpoint.EmbeddingsPath, "/api/chat":
		return true
	default:
		return endpoint.IsGeminiPath(path)
	}
}

func isOpenAIEndpoint(path string) bool {
	switch path {
	case endpoint.ModelsPath, endpoint.ChatCompletionsPath, endpoint.MessagesPath,
		endpoint.ResponsesPath, endpoint.EmbeddingsPath:
		return true
	default:
		return endpoint.IsGeminiPath(path)
	}
}

const defaultCORSAllowHeaders = policy.GatewayCORSAllowHeaders

func setOpenAICORSHeaders(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("Access-Control-Allow-Origin", policy.GatewayCORSAllowOrigin)
	header.Set("Access-Control-Allow-Methods", policy.GatewayCORSAllowMethods)
	header.Set("Access-Control-Allow-Headers", sanitizeCORSAllowHeaders(r.Header.Get("Access-Control-Request-Headers")))
	header.Set("Access-Control-Expose-Headers", policy.GatewayCORSExposeHeaders)
	header.Set("Access-Control-Max-Age", policy.GatewayCORSMaxAge)
}

// sanitizeCORSAllowHeaders echoes only valid HTTP header field-name tokens from
// the preflight request. Reflecting the raw header would let a client smuggle
// control characters or an unbounded value into the response header.
func sanitizeCORSAllowHeaders(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 1024 {
		return defaultCORSAllowHeaders
	}
	parts := strings.Split(raw, ",")
	allowed := make([]string, 0, len(parts))
	for _, part := range parts {
		name := strings.TrimSpace(part)
		if !isHTTPHeaderToken(name) {
			continue
		}
		allowed = append(allowed, name)
	}
	if len(allowed) == 0 {
		return defaultCORSAllowHeaders
	}
	return strings.Join(allowed, ", ")
}

func isHTTPHeaderToken(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)):
		default:
			return false
		}
	}
	return true
}

// setUISecurityHeaders applies browser-facing hardening to the authenticated
// operator console and its static assets only. These headers are deliberately
// NOT set on the OpenAI/Anthropic gateway endpoints, where client SDKs parse
// the protocol body and the public surface is the API itself.
func setUISecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", policy.UINosniffOptions)
	h.Set("X-Frame-Options", policy.UIFrameOptions)
	h.Set("Referrer-Policy", policy.UIReferrerPolicy)
	h.Set("Content-Security-Policy", policy.UIContentSecurityPolicy)
}

// withUISecurityHeaders wraps a console UI handler so every HTML/asset response
// carries the same browser hardening headers.
func withUISecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setUISecurityHeaders(w)
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withAPIKey(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		identity, ok := s.Auth.Authenticate(r.Context(), r)
		if !ok {
			switch {
			case wantsGeminiEnvelope(r.URL.Path):
				writeGoogleRouteError(w, http.StatusUnauthorized, "invalid_api_key", "Missing/invalid API key")
			case r.URL.Path == endpoint.MessagesPath:
				writeAnthropicRouteError(w, http.StatusUnauthorized, "authentication_error", "Missing/invalid API key")
			default:
				writeErr(w, http.StatusUnauthorized, "invalid_api_key", "Missing/invalid API key")
			}
			return
		}
		if identity.Kind == auth.KindKey && s.TouchKey != nil {
			s.TouchKey(r.Context(), identity.KeyID)
		}
		next(w, r.WithContext(auth.WithIdentity(r.Context(), identity)))
	}
}

func (s *Server) withConsoleKey(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		client := consoleAuthClientKey(r)
		if s.consoleAuthLimiter != nil {
			if allowed, retryAfter := s.consoleAuthLimiter.allow(client); !allowed {
				setConsoleAuthRetryAfter(w, retryAfter)
				writeErr(w, http.StatusTooManyRequests, "rate_limit", "Too many invalid console key attempts")
				return
			}
		}
		identity, ok := s.Auth.Authenticate(r.Context(), r)
		if !ok {
			if s.consoleAuthLimiter != nil {
				s.consoleAuthLimiter.failure(client)
			}
			writeErr(w, http.StatusUnauthorized, "invalid_api_key", "Missing/invalid API key")
			return
		}
		if !identity.Console() {
			// A valid non-console key must not clear another client's failed
			// console-auth window; only a successful console authentication
			// resets the limiter.
			writeErr(w, http.StatusForbidden, "console_key_required", "This endpoint requires the console API key")
			return
		}
		if s.consoleAuthLimiter != nil {
			s.consoleAuthLimiter.success(client)
		}
		next(w, r.WithContext(auth.WithIdentity(r.Context(), identity)))
	}
}

func setConsoleAuthRetryAfter(w http.ResponseWriter, retryAfter time.Duration) {
	seconds := int(retryAfter.Round(time.Second) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
}
