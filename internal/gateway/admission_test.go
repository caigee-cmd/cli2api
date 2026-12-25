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

func TestBeginRequestAdmissionGlobalAndKeyLimits(t *testing.T) {
	h := newAdmissionHandler(t, admission.Config{GlobalMaxInFlight: 1, APIKeyMaxInFlight: 1})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.Identity{Kind: auth.KindKey, KeyID: "key-a"}))
	rec := httptest.NewRecorder()

	admitted, cleanup, ok := h.beginRequestAdmission(rec, req)
	if !ok {
		t.Fatalf("first request rejected: %d %s", rec.Code, rec.Body.String())
	}
	// Global cap is one: another request is rejected immediately before body read.
	rec2 := httptest.NewRecorder()
	_, cleanup2, ok2 := h.beginRequestAdmission(rec2, req)
	if ok2 {
		t.Fatal("second request must be rejected by global admission")
	}
	cleanup2()
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("rejection status = %d, want 429; body=%s", rec2.Code, rec2.Body.String())
	}
	if got := rec2.Header().Get("Retry-After"); got == "" {
		t.Fatal("admission rejection must carry Retry-After")
	}
	cleanup()
	if got := h.Admission.GlobalInFlight(); got != 0 {
		t.Fatalf("GlobalInFlight after cleanup = %d, want 0", got)
	}
	if got := h.Admission.APIKeyInFlight("key-a"); got != 0 {
		t.Fatalf("APIKeyInFlight after cleanup = %d, want 0", got)
	}
	_ = admitted
}

func TestBeginRequestAdmissionConsoleUsesGlobalAndMemory(t *testing.T) {
	h := newAdmissionHandler(t, admission.Config{GlobalMaxInFlight: 1, MemoryBudgetBytes: 64})
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{}`))
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.ConsoleIdentity()))
	r, cleanup, ok := h.beginRequestAdmission(httptest.NewRecorder(), req)
	if !ok {
		t.Fatal("console inference request must still use global admission")
	}
	if bodyBudgetFromContext(r.Context()) == nil {
		t.Fatal("console inference request must receive an ingress body budget")
	}
	req2 := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{}`))
	req2 = req2.WithContext(auth.WithIdentity(req2.Context(), auth.ConsoleIdentity()))
	rec2 := httptest.NewRecorder()
	_, cleanup2, ok2 := h.beginRequestAdmission(rec2, req2)
	if ok2 {
		t.Fatal("second console inference request must be rejected by global admission")
	}
	cleanup2()
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("console admission status = %d, want 429", rec2.Code)
	}
	cleanup()
	if h.Admission.GlobalInFlight() != 0 {
		t.Fatal("console admission lease leaked")
	}
}
func TestBeginRequestAdmissionPerKeyOverrideAndDefault(t *testing.T) {
	h := newAdmissionHandler(t, admission.Config{APIKeyMaxInFlight: 1})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.Identity{Kind: auth.KindKey, KeyID: "key-a", MaxInFlight: 2}))
	_, cleanup1, ok := h.beginRequestAdmission(httptest.NewRecorder(), req)
	if !ok {
		t.Fatal("first request rejected")
	}
	_, cleanup2, ok := h.beginRequestAdmission(httptest.NewRecorder(), req)
	if !ok {
		t.Fatal("second request rejected despite per-key override 2")
	}
	rec3 := httptest.NewRecorder()
	_, cleanup3, ok := h.beginRequestAdmission(rec3, req)
	if ok {
		t.Fatal("third request must be rejected at per-key override 2")
	}
	cleanup3()
	if rec3.Code != http.StatusTooManyRequests {
		t.Fatalf("third status = %d, want 429", rec3.Code)
	}
	cleanup1()
	cleanup2()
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
