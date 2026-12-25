package executor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/tracectx"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestExecutorPropagatesRequestAndTraceIDsToProvider(t *testing.T) {
	type captured struct {
		traceparent string
		requestID   string
	}
	got := make(chan captured, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- captured{traceparent: r.Header.Get("traceparent"), requestID: r.Header.Get("X-Request-Id")}
		_, _ = io.WriteString(w, `{"model":"glm-5.2","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{"source":"upstream"}}`)
	}))
	defer server.Close()
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a", URL: server.URL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{"glm-5.2"}})
	ex := NewChatExecutor(pool, "")
	ex.HTTPClient = providers.NewHTTPClient(0)
	ctx, trace := tracectx.WithRequest(context.Background(), "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	ctx = WithRequestID(ctx, "req-trace-1")
	if _, err := ex.ChatNonStream(ctx, translate.ChatRequest{
		Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-got:
		if !strings.HasPrefix(c.traceparent, "00-"+trace.TraceID+"-") {
			t.Fatalf("traceparent = %q, want trace %s", c.traceparent, trace.TraceID)
		}
		if c.requestID != "req-trace-1" {
			t.Fatalf("X-Request-Id = %q", c.requestID)
		}
	default:
		t.Fatal("provider request was not captured")
	}
}
