package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAICORSPreflightSanitizesRequestedHeaders(t *testing.T) {
	s := New(Server{})
	req := httptest.NewRequest(http.MethodOptions, "/v1/chat/completions", nil)
	req.Header.Set("Access-Control-Request-Headers", "Authorization, X-Custom\r\nX-Injected, Bad Header, X-Api-Key")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status=%d", rec.Code)
	}
	got := rec.Header().Get("Access-Control-Allow-Headers")
	if strings.ContainsAny(got, "\r\n") {
		t.Fatalf("allow-headers contains control characters: %q", got)
	}
	if got != "Authorization, X-Api-Key" {
		t.Fatalf("allow-headers=%q", got)
	}
}

func TestOpenAICORSPreflightDefaultsAndBoundsHeaders(t *testing.T) {
	s := New(Server{})
	for _, raw := range []string{"", "bad header, another bad", strings.Repeat("A", 2048)} {
		req := httptest.NewRequest(http.MethodOptions, "/v1/messages", nil)
		if raw != "" {
			req.Header.Set("Access-Control-Request-Headers", raw)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if got := rec.Header().Get("Access-Control-Allow-Headers"); got != defaultCORSAllowHeaders {
			t.Fatalf("raw=%q allow-headers=%q want default", raw, got)
		}
	}
}
