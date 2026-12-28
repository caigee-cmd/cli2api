package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The SPA shell points at the current hashed bundle, so it must be revalidated
// every time; the immutable cache belongs on the hashed assets only.
func TestConsoleShellIsNoCache(t *testing.T) {
	s := New(Server{})
	for _, path := range []string{"/", "/login", "/accounts", "/checkins"} {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Fatalf("%s Cache-Control = %q", path, got)
		}
	}
}

// The authenticated operator console and its SPA fallback must carry the
// standard browser hardening headers; the public gateway endpoints keep their
// protocol-only response surface.
func TestConsoleUISendsSecurityHeaders(t *testing.T) {
	s := New(Server{})
	for _, path := range []string{"/", "/login", "/assets/"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		s.Handler().ServeHTTP(rec, req)

		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q", path, got)
		}
		if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s: X-Frame-Options = %q", path, got)
		}
		if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("%s: Referrer-Policy = %q", path, got)
		}
		if got := rec.Header().Get("Content-Security-Policy"); !strings.Contains(got, "frame-ancestors 'none'") {
			t.Errorf("%s: Content-Security-Policy = %q", path, got)
		}
	}
}
