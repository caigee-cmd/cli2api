package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/executor"
)

func TestWriteClassifiedErrSetsSourceAndKindHeaders(t *testing.T) {
	err := executor.NewExecutionError(executor.Classified{
		Kind:     executor.KindInvalidRequest,
		Status:   http.StatusUnprocessableEntity,
		Code:     "invalid_request",
		Type:     "invalid_request_error",
		Message:  "bad shape",
		Source:   executor.CooldownSourceUpstream,
		Failover: false,
	}, nil)
	rec := httptest.NewRecorder()
	WriteClassifiedErr(rec, err)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}
	if got := rec.Header().Get(ErrorSourceHeader); got != "upstream" {
		t.Fatalf("source = %q, want upstream", got)
	}
	if got := rec.Header().Get("X-Qoder-Error-Kind"); got != executor.KindInvalidRequest {
		t.Fatalf("kind = %q", got)
	}
	if got := rec.Header().Get("X-Qoder-Failover"); got != "0" {
		t.Fatalf("failover = %q, want 0", got)
	}
}

func TestLocalErrorsCarryGatewaySourceHeader(t *testing.T) {
	rec := httptest.NewRecorder()
	writeErr(rec, http.StatusBadRequest, "invalid_request", "bad json")
	if got := rec.Header().Get(ErrorSourceHeader); got != "gateway" {
		t.Fatalf("writeErr source = %q, want gateway", got)
	}

	arec := httptest.NewRecorder()
	writeAnthropicError(arec, http.StatusBadRequest, "invalid_request_error", "bad json")
	if got := arec.Header().Get(ErrorSourceHeader); got != "gateway" {
		t.Fatalf("writeAnthropicError source = %q, want gateway", got)
	}
}

func TestWriteAnthropicCompatibilityErrorSetsClassifiedHeaders(t *testing.T) {
	err := executor.NewExecutionError(executor.Classified{
		Kind:    executor.KindNotReady,
		Status:  http.StatusServiceUnavailable,
		Code:    "not_ready",
		Message: "auth manager not captured",
		Source:  executor.CooldownSourceGateway,
	}, nil)
	rec := httptest.NewRecorder()
	writeAnthropicCompatibilityError(rec, err)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if got := rec.Header().Get(ErrorSourceHeader); got != "gateway" {
		t.Fatalf("source = %q, want gateway", got)
	}
	if got := rec.Header().Get("X-Qoder-Error-Kind"); got != executor.KindNotReady {
		t.Fatalf("kind = %q", got)
	}
	if got := rec.Header().Get("X-Qoder-Failover"); got != "0" {
		t.Fatalf("failover = %q, want 0", got)
	}
}
