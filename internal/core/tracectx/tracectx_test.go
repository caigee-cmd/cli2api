package tracectx

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWithRequestAdoptsValidTraceparent(t *testing.T) {
	const incoming = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	ctx, tr := WithRequest(context.Background(), incoming)
	if tr.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("trace id = %q", tr.TraceID)
	}
	if tr.SpanID == "00f067aa0ba902b7" {
		t.Fatalf("span id must be a fresh child span, got parent id")
	}
	if got := TraceID(ctx); got != tr.TraceID {
		t.Fatalf("context trace id = %q", got)
	}
}

func TestWithRequestGeneratesTraceWhenMissingOrInvalid(t *testing.T) {
	for _, raw := range []string{"", "garbage", "00-00000000000000000000000000000000-00f067aa0ba902b7-01", "00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01"} {
		ctx, tr := WithRequest(context.Background(), raw)
		if len(tr.TraceID) != 32 || !validTraceID(tr.TraceID) {
			t.Fatalf("raw %q produced invalid trace id %q", raw, tr.TraceID)
		}
		if TraceID(ctx) != tr.TraceID {
			t.Fatalf("trace id not stored in context")
		}
	}
}

func TestInjectHTTPAddsTraceparentWithoutMutatingOriginal(t *testing.T) {
	ctx, tr := WithRequest(context.Background(), "")
	req := httptest.NewRequest("POST", "https://example.test/v1/chat/completions", nil).WithContext(ctx)
	injected := InjectHTTP(req)
	if injected == req {
		t.Fatal("request should be cloned when header is added")
	}
	header := injected.Header.Get("traceparent")
	if !strings.HasPrefix(header, "00-"+tr.TraceID+"-") {
		t.Fatalf("traceparent = %q", header)
	}
	if req.Header.Get("traceparent") != "" {
		t.Fatal("original request must stay untouched")
	}
	first := injected.Header.Get("traceparent")
	second := InjectHTTP(req).Header.Get("traceparent")
	if first == second {
		t.Fatalf("each outbound call should get its own span: %q", first)
	}
}

func TestInjectHTTPWithoutTraceLeavesRequestAlone(t *testing.T) {
	req := httptest.NewRequest("GET", "https://example.test/", nil)
	if got := InjectHTTP(req); got != req {
		t.Fatal("request without trace context must not be cloned")
	}
}
