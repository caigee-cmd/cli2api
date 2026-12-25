package gateway

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/core/admission"
)

func newAdmissionHandler(t *testing.T, cfg admission.Config) *Handler {
	t.Helper()
	controller, err := admission.New(cfg, nil)
	if err != nil {
		t.Fatalf("admission.New: %v", err)
	}
	return &Handler{Admission: controller, MaxRequestBodyBytes: 1 << 20, MaxInflatedBodyBytes: 1 << 20}
}

func TestBeginRequestAdmissionHasNoConcurrencyRejection(t *testing.T) {
	h := newAdmissionHandler(t, admission.DefaultConfig())
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.Identity{Kind: auth.KindKey, KeyID: "key-a"}))
	rec := httptest.NewRecorder()

	_, cleanup, ok := h.beginRequestAdmission(rec, req)
	if !ok {
		t.Fatalf("first request rejected: %d %s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 200; i++ {
		rec := httptest.NewRecorder()
		_, release, ok := h.beginRequestAdmission(rec, req)
		if !ok {
			t.Fatalf("request %d rejected: %d %s", i, rec.Code, rec.Body.String())
		}
		release()
	}
	cleanup()
	if got := h.Admission.MemoryUsed(); got != 0 {
		t.Fatalf("MemoryUsed after cleanup = %d, want 0", got)
	}
}

func TestBeginRequestAdmissionAttachesBodyBudgetForConsole(t *testing.T) {
	h := newAdmissionHandler(t, admission.Config{MemoryBudgetBytes: 64})
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{}`))
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.ConsoleIdentity()))
	r, cleanup, ok := h.beginRequestAdmission(httptest.NewRecorder(), req)
	if !ok {
		t.Fatal("console inference request rejected")
	}
	defer cleanup()
	if bodyBudgetFromContext(r.Context()) == nil {
		t.Fatal("console inference request must receive an ingress body budget")
	}
}

func TestDecodeRequestBodyChargesAndReleasesBodyBudget(t *testing.T) {
	h := newAdmissionHandler(t, admission.Config{MemoryBudgetBytes: 64})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte(`{"model":"m"}`)))
	admitted, cleanup, ok := h.beginRequestAdmission(httptest.NewRecorder(), req)
	if !ok {
		t.Fatal("request rejected")
	}
	defer cleanup()
	body := decodeRequestBody(httptest.NewRecorder(), admitted, h.maxRequestBodyBytes(), h.maxInflatedBodyBytes())
	if body.err != nil {
		t.Fatalf("decodeRequestBody: %v", body.err)
	}
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if string(data) != `{"model":"m"}` {
		t.Fatalf("body = %q", data)
	}
	if got := h.Admission.MemoryUsed(); got != int64(len(data)) {
		t.Fatalf("MemoryUsed while body live = %d, want %d", got, len(data))
	}
	if err := body.Close(); err != nil {
		t.Fatalf("close body: %v", err)
	}
	if got := h.Admission.MemoryUsed(); got != 0 {
		t.Fatalf("MemoryUsed after close = %d, want 0", got)
	}
}

func TestDecodeRequestBodyRejectsPerRequestBudgetExhaustion(t *testing.T) {
	h := newAdmissionHandler(t, admission.Config{MemoryBudgetBytes: 1024})
	h.MaxInflatedBodyBytes = 8
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte("123456789")))
	admitted, cleanup, ok := h.beginRequestAdmission(httptest.NewRecorder(), req)
	if !ok {
		t.Fatal("request rejected")
	}
	defer cleanup()
	body := decodeRequestBody(httptest.NewRecorder(), admitted, 1024, 8)
	data, err := io.ReadAll(body)
	if !isRequestBodyTooLarge(err) {
		t.Fatalf("over-limit read error = %v, want body-too-large; data=%q", err, data)
	}
	_ = body.Close()
	if got := h.Admission.MemoryUsed(); got != 0 {
		t.Fatalf("MemoryUsed after over-limit close = %d, want 0", got)
	}
}
