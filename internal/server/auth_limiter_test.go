package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/auth"
	appconsole "github.com/caigee-cmd/cli2api/internal/console"
)

func TestConsoleAuthLimiterBlocksAndRecovers(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	limiter := newConsoleAuthLimiter()
	limiter.now = func() time.Time { return now }

	for i := 0; i < consoleAuthFailureLimit; i++ {
		if allowed, _ := limiter.allow("203.0.113.9"); !allowed {
			t.Fatalf("failure %d blocked early", i+1)
		}
		limiter.failure("203.0.113.9")
	}
	allowed, retryAfter := limiter.allow("203.0.113.9")
	if allowed || retryAfter <= 0 || retryAfter > consoleAuthBlockDuration {
		t.Fatalf("blocked limiter = allowed=%t retryAfter=%s", allowed, retryAfter)
	}

	now = now.Add(consoleAuthBlockDuration + time.Second)
	if allowed, _ := limiter.allow("203.0.113.9"); !allowed {
		t.Fatal("limiter did not recover after block expiry")
	}
}

func TestConsoleAuthLimiterSuccessResetsFailures(t *testing.T) {
	limiter := newConsoleAuthLimiter()
	for i := 0; i < consoleAuthFailureLimit-1; i++ {
		limiter.failure("203.0.113.9")
	}
	limiter.success("203.0.113.9")
	for i := 0; i < consoleAuthFailureLimit-1; i++ {
		if allowed, _ := limiter.allow("203.0.113.9"); !allowed {
			t.Fatalf("failure %d after success blocked early", i+1)
		}
		limiter.failure("203.0.113.9")
	}
	if allowed, _ := limiter.allow("203.0.113.9"); !allowed {
		t.Fatal("successful auth must reset the failure window")
	}
}

func TestWithConsoleKeyRateLimitsInvalidSecrets(t *testing.T) {
	limiter := newConsoleAuthLimiter()
	server := New(Server{
		Auth:               auth.NewVerifier("console-secret", nil),
		Console:            &appconsole.Handler{},
		consoleAuthLimiter: limiter,
	})
	handler := server.Handler()
	for i := 0; i < consoleAuthFailureLimit; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/logs", nil)
		req.RemoteAddr = "198.51.100.7:54321"
		req.Header.Set("Authorization", "Bearer wrong")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("invalid secret %d status=%d", i+1, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/logs", nil)
	req.RemoteAddr = "198.51.100.7:54321"
	req.Header.Set("Authorization", "Bearer wrong")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("blocked status=%d retry-after=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestConsoleAuthClientKeyUsesRemotePeerOnly(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/logs", nil)
	req.RemoteAddr = "198.51.100.7:54321"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	if got := consoleAuthClientKey(req); got != "198.51.100.7" {
		t.Fatalf("client key = %q, want direct peer", got)
	}
}
