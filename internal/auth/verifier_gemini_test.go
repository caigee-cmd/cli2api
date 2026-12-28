package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

type geminiStubKeys struct{}

func (geminiStubKeys) LookupAPIKey(_ context.Context, secret string) (accounts.APIKey, bool, error) {
	if secret != "named-secret" {
		return accounts.APIKey{}, false, nil
	}
	return accounts.APIKey{
		ID:        "key_gemini",
		Name:      "gemini-client",
		Providers: []string{"gemini"},
		Enabled:   true,
	}, true, nil
}

func TestVerifierAcceptsGeminiCredentialsOnGatewayPaths(t *testing.T) {
	verifier := NewVerifier("console-secret", geminiStubKeys{})
	tests := []struct {
		name   string
		path   string
		header string
		value  string
	}{
		{
			name:   "x-goog-api-key",
			path:   "/v1beta/models/gemini-2.5-flash:generateContent",
			header: "x-goog-api-key",
			value:  "named-secret",
		},
		{
			name: "query key on generateContent",
			path: "/v1beta/models/gemini-2.5-flash:generateContent?key=named-secret&alt=sse",
		},
		{
			name: "query key on embeddings",
			path: "/v1/embeddings?key=named-secret",
		},
		{
			name:   "legacy bearer",
			path:   "/v1/chat/completions",
			header: "Authorization",
			value:  "Bearer named-secret",
		},
		{
			name:   "legacy x-api-key",
			path:   "/v1/models",
			header: "x-api-key",
			value:  "named-secret",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, nil)
			if tc.header != "" {
				req.Header.Set(tc.header, tc.value)
			}
			identity, ok := verifier.Authenticate(context.Background(), req)
			if !ok || identity.Kind != KindKey || identity.KeyID != "key_gemini" {
				t.Fatalf("identity=%+v ok=%v", identity, ok)
			}
			identity, ok = verifier.AuthenticateGateway(context.Background(), req)
			if !ok || identity.Kind != KindKey {
				t.Fatalf("gateway identity=%+v ok=%v", identity, ok)
			}
		})
	}
}

func TestVerifierRejectsQueryKeyOnConsoleAndMissingCredentials(t *testing.T) {
	verifier := NewVerifier("console-secret", geminiStubKeys{})
	for _, path := range []string{
		"/api/overview?key=console-secret",
		"/api/v1/overview?key=console-secret",
		"/api/chat?key=console-secret",
		"/v1beta/models/../api/overview?key=console-secret",
		"/v1/../api/overview?key=console-secret",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if _, ok := verifier.Authenticate(context.Background(), req); ok {
			t.Fatalf("query key authenticated console/traversal path %q", path)
		}
		if _, ok := verifier.AuthenticateConsole(context.Background(), req); ok {
			t.Fatalf("AuthenticateConsole accepted query key for %q", path)
		}
		if _, ok := verifier.AuthenticateGateway(context.Background(), req); ok {
			t.Fatalf("AuthenticateGateway accepted query key for console path %q", path)
		}
	}
	for _, path := range []string{
		"/v1/embeddings",
		"/v1beta/models/gemini-2.5-flash:generateContent",
		"/v1beta/models/gemini-2.5-flash:generateContent?key=",
		"/v1beta/models/gemini-2.5-flash:generateContent?key=one&key=two",
		"/v1beta/models/gemini-2.5-flash:generateContent?key=named-secret%ZZ",
	} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		if _, ok := verifier.Authenticate(context.Background(), req); ok {
			t.Fatalf("missing/ambiguous credential accepted for %q", path)
		}
	}
	if _, ok := NewVerifier("", nil).Authenticate(context.Background(), httptest.NewRequest(http.MethodPost, "/v1/embeddings?key=anything", nil)); ok {
		t.Fatal("unconfigured verifier accepted a query key")
	}
}

func TestAuthQueryKeyRedactionHelpers(t *testing.T) {
	raw := "https://gateway.example/v1beta/models/gemini-2.5-pro:generateContent?alt=sse&key=super-secret&Key=second-secret#frag"
	strip := StripQueryKey(raw)
	if strings.Contains(strip, "secret") || strings.Contains(strings.ToLower(strip), "key=") {
		t.Fatalf("StripQueryKey leaked or kept key: %q", strip)
	}
	if !strings.Contains(strip, "alt=sse") || !strings.Contains(strip, "#frag") {
		t.Fatalf("StripQueryKey lost unrelated URL parts: %q", strip)
	}
	redact := RedactURL(raw)
	if strings.Contains(redact, "secret") || !strings.Contains(redact, "key=REDACTED") {
		t.Fatalf("RedactURL = %q", redact)
	}
	if !strings.Contains(redact, "alt=sse") || !strings.Contains(redact, "#frag") {
		t.Fatalf("RedactURL lost unrelated URL parts: %q", redact)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings?key=request-secret&foo=bar", nil)
	if got := RequestURLForLog(req); strings.Contains(got, "request-secret") || !strings.Contains(got, "foo=bar") {
		t.Fatalf("RequestURLForLog = %q", got)
	}
	if got := RedactRequestURL(req); strings.Contains(got, "request-secret") || !strings.Contains(got, "key=REDACTED") {
		t.Fatalf("RedactRequestURL = %q", got)
	}

	// A malformed percent escape must still strip the key through the raw
	// fail-safe path rather than leaking it with the parse error.
	malformed := "/v1/embeddings?key=leak-me%ZZ&foo=bar"
	if got := StripQueryKey(malformed); strings.Contains(got, "leak-me") {
		t.Fatalf("malformed StripQueryKey leaked key: %q", got)
	}
	if got := RedactURL(malformed); strings.Contains(got, "leak-me") || !strings.Contains(got, "key=REDACTED") {
		t.Fatalf("malformed RedactURL = %q", got)
	}
}
