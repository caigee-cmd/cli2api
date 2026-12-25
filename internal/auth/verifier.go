package auth

import (
	"context"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync/atomic"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

type KeyLookup interface {
	LookupAPIKey(context.Context, string) (accounts.APIKey, bool, error)
}

type Verifier struct {
	consoleKey *atomic.Pointer[string]
	keys       KeyLookup
}

func NewVerifier(consoleKey string, keys KeyLookup) Verifier {
	key := &atomic.Pointer[string]{}
	v := Verifier{consoleKey: key, keys: keys}
	v.SetConsoleKey(consoleKey)
	return v
}

// ConsoleKey reads the shared live key. Copies of Verifier share this state.
func (v Verifier) ConsoleKey() string {
	if v.consoleKey == nil {
		return ""
	}
	key := v.consoleKey.Load()
	if key == nil {
		return ""
	}
	return *key
}

// SetConsoleKey rotates a verifier created by NewVerifier without replacing
// the verifier copies already held by HTTP handlers.
func (v Verifier) SetConsoleKey(secret string) {
	if v.consoleKey == nil {
		return
	}
	key := strings.TrimSpace(secret)
	v.consoleKey.Store(&key)
}

// headerSecret extracts explicit credentials in the historical precedence
// order, with Gemini's x-goog-api-key added after the existing headers. A
// non-Bearer Authorization value is treated as a raw secret for backward
// compatibility; an empty Bearer value falls through to the vendor headers.
func headerSecret(r *http.Request) string {
	if r == nil {
		return ""
	}
	authorization := r.Header.Get("Authorization")
	if len(authorization) >= len("Bearer ") && strings.EqualFold(authorization[:len("Bearer ")], "Bearer ") {
		if secret := strings.TrimSpace(authorization[len("Bearer "):]); secret != "" {
			return secret
		}
	} else if authorization = strings.TrimSpace(authorization); authorization != "" {
		// Preserve the pre-Gemini behavior for non-Bearer Authorization values:
		// they were treated as the secret and failed closed if invalid, rather
		// than silently falling through to another credential header.
		return authorization
	}
	if secret := strings.TrimSpace(r.Header.Get("x-api-key")); secret != "" {
		return secret
	}
	if secret := strings.TrimSpace(r.Header.Get("x-goog-api-key")); secret != "" {
		return secret
	}
	return ""
}

// queryKeySecret returns a single unambiguous ?key= credential. Multiple
// key parameters are rejected rather than choosing one: query-parameter
// smuggling must not make authentication depend on parser order.
func queryKeySecret(r *http.Request) string {
	if r == nil || r.URL == nil || r.URL.RawQuery == "" {
		return ""
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return ""
	}
	keys, ok := values["key"]
	if !ok || len(keys) != 1 {
		return ""
	}
	return strings.TrimSpace(keys[0])
}

// isGatewayAuthPath reports whether query-string API keys are allowed for this
// request path. Only canonical /v1 and /v1beta gateway paths qualify; console
// routes (/api/*), traversal spellings, and unrelated paths fail closed.
func isGatewayAuthPath(rawPath string) bool {
	if rawPath == "" || path.Clean(rawPath) != rawPath {
		return false
	}
	return rawPath == "/v1" || strings.HasPrefix(rawPath, "/v1/") ||
		rawPath == "/v1beta" || strings.HasPrefix(rawPath, "/v1beta/")
}

// Authenticate validates header credentials and, only on gateway paths, the
// Gemini ?key= query parameter. Console routes never accept query-string keys.
func (v Verifier) Authenticate(ctx context.Context, r *http.Request) (Identity, bool) {
	allowQuery := false
	if r != nil && r.URL != nil {
		allowQuery = isGatewayAuthPath(r.URL.Path)
	}
	return v.authenticate(ctx, r, allowQuery)
}

// AuthenticateGateway is the explicit gateway authentication entry point. It
// enables ?key= for gateway callers, while still rejecting query credentials on
// console paths as a defense-in-depth guard.
func (v Verifier) AuthenticateGateway(ctx context.Context, r *http.Request) (Identity, bool) {
	allowQuery := true
	if r != nil && r.URL != nil {
		if path.Clean(r.URL.Path) != r.URL.Path || isConsoleAuthPath(r.URL.Path) {
			allowQuery = false
		}
	}
	return v.authenticate(ctx, r, allowQuery)
}

// AuthenticateConsole validates only explicit headers and never reads ?key=.
func (v Verifier) AuthenticateConsole(ctx context.Context, r *http.Request) (Identity, bool) {
	return v.authenticate(ctx, r, false)
}

func isConsoleAuthPath(rawPath string) bool {
	if rawPath == "" {
		return false
	}
	cleaned := path.Clean(rawPath)
	return cleaned == "/api" || strings.HasPrefix(cleaned, "/api/")
}

func (v Verifier) authenticate(ctx context.Context, r *http.Request, allowQuery bool) (Identity, bool) {
	consoleKey := v.ConsoleKey()
	if consoleKey == "" && v.keys == nil {
		// A verifier without any configured credential is a broken bootstrap,
		// not an implicit console session. Fail closed so a missing key file or
		// failed rotation can never turn every /api route into an open endpoint.
		return Identity{}, false
	}
	secret := headerSecret(r)
	if secret == "" && allowQuery {
		secret = queryKeySecret(r)
	}
	if secret == "" {
		return Identity{}, false
	}
	if consoleKey != "" && accounts.ConstantTimeEqual(secret, consoleKey) {
		return ConsoleIdentity(), true
	}
	if v.keys == nil {
		return Identity{}, false
	}
	key, ok, err := v.keys.LookupAPIKey(ctx, secret)
	if err != nil || !ok || !key.Enabled {
		return Identity{}, false
	}
	return KeyIdentity(key), true
}

// StripQueryKey removes every query parameter named key (case-insensitively)
// while preserving the rest of the URL. It is safe to use on request URLs in
// logs, errors, and metrics.
func StripQueryKey(rawURL string) string {
	return rewriteQueryKey(rawURL, false)
}

// RedactURL replaces every query parameter named key (case-insensitively) with
// REDACTED. Use StripQueryKey when the parameter should be removed entirely.
func RedactURL(rawURL string) string {
	return rewriteQueryKey(rawURL, true)
}

// RequestURLForLog returns the request URI with ?key= removed. Never log
// r.URL.String() directly for a gateway request: the raw query may contain a
// Gemini API key.
func RequestURLForLog(r *http.Request) string {
	if r == nil || r.URL == nil {
		return ""
	}
	return StripQueryKey(r.URL.RequestURI())
}

// RedactRequestURL returns the request URI with ?key= replaced by REDACTED.
func RedactRequestURL(r *http.Request) string {
	if r == nil || r.URL == nil {
		return ""
	}
	return RedactURL(r.URL.RequestURI())
}

func rewriteQueryKey(rawURL string, redact bool) string {
	if rawURL == "" {
		return rawURL
	}
	parsed, err := url.Parse(rawURL)
	if err == nil {
		rewritten, found := rewriteQueryString(parsed.RawQuery, redact)
		if !found {
			return rawURL
		}
		parsed.RawQuery = rewritten
		return parsed.String()
	}
	return rewriteRawQueryKey(rawURL, redact)
}

// rewriteQueryString rewrites a raw query string without sorting or otherwise
// re-encoding unrelated parameters, so log lines retain their original shape.
func rewriteQueryString(query string, redact bool) (string, bool) {
	if query == "" {
		return query, false
	}
	parts := strings.Split(query, "&")
	out := make([]string, 0, len(parts))
	found := false
	for _, part := range parts {
		if part == "" {
			continue
		}
		rawName := part
		if equals := strings.IndexByte(part, '='); equals >= 0 {
			rawName = part[:equals]
		}
		name, err := url.QueryUnescape(rawName)
		if err != nil {
			name = rawName
		}
		if strings.EqualFold(name, "key") {
			found = true
			if redact {
				out = append(out, rawName+"=REDACTED")
			}
			continue
		}
		out = append(out, part)
	}
	if !found {
		return query, false
	}
	return strings.Join(out, "&"), true
}

// rewriteRawQueryKey is the fail-safe path for malformed URLs. It works on the
// raw query string so an unescaped or partially escaped key is still removed
// rather than leaking through a parse error.
func rewriteRawQueryKey(rawURL string, redact bool) string {
	question := strings.IndexByte(rawURL, '?')
	if question < 0 {
		return rawURL
	}
	end := len(rawURL)
	if fragment := strings.IndexByte(rawURL[question+1:], '#'); fragment >= 0 {
		end = question + 1 + fragment
	}
	query := rawURL[question+1 : end]
	rewritten, found := rewriteQueryString(query, redact)
	if !found {
		return rawURL
	}
	return rawURL[:question+1] + rewritten + rawURL[end:]
}
