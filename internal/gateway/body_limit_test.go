package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The handler's configured body limits must drive both the wire cap and the
// inflated cap, and oversized bodies still map to 413 rather than 500.
func TestHandlerBodyLimitHelpers(t *testing.T) {
	h := &Handler{}
	if h.maxRequestBodyBytes() != maxChatRequestBytes || h.maxInflatedBodyBytes() != maxChatRequestBytes {
		t.Fatalf("defaults = %d/%d", h.maxRequestBodyBytes(), h.maxInflatedBodyBytes())
	}
	h.MaxRequestBodyBytes = 1024
	if h.maxRequestBodyBytes() != 1024 || h.maxInflatedBodyBytes() != 1024 {
		t.Fatalf("wire limit should also cap inflated when unset")
	}
	h.MaxInflatedBodyBytes = 512
	if h.maxInflatedBodyBytes() != 512 {
		t.Fatalf("inflated = %d", h.maxInflatedBodyBytes())
	}
}

func TestHandleChatCompletionsHonorsConfiguredBodyLimit(t *testing.T) {
	h := &Handler{MaxRequestBodyBytes: 16}
	body := `{"model":"x","messages":[{"role":"user","content":"` + strings.Repeat("a", 64) + `"}]}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	h.HandleChatCompletions(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(ErrorSourceHeader); got != "gateway" {
		t.Fatalf("error source = %q, want gateway", got)
	}
}
