package deveco

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type chatServerHarness struct {
	mu          sync.Mutex
	paths       []string
	headers     http.Header
	body        map[string]any
	exitCalls   int32
	exitHeader  http.Header
	lastBodyRaw []byte
	stream      string
}

func (h *chatServerHarness) snapshot() (headers http.Header, body map[string]any, exitHeader http.Header, exitCalls int32) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.headers.Clone(), h.body, h.exitHeader.Clone(), atomic.LoadInt32(&h.exitCalls)
}

func (h *chatServerHarness) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/sse/codeGenie/exitSessionQueue"):
			atomic.AddInt32(&h.exitCalls, 1)
			h.exitHeader = r.Header.Clone()
			w.WriteHeader(200)
			return
		case strings.HasPrefix(r.URL.Path, "/sse/codeGenie/maas/v2/chat/completions"):
			h.paths = append(h.paths, r.URL.Path)
			h.headers = r.Header.Clone()
			raw, _ := io.ReadAll(r.Body)
			h.lastBodyRaw = raw
			_ = json.Unmarshal(raw, &h.body)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, h.stream)
			return
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestChatStreamSendsHeadersAndBody(t *testing.T) {
	h := &chatServerHarness{stream: "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\ndata: [DONE]\n"}
	server := h.server(t)
	defer server.Close()
	client, _ := newTestClient(t, server)

	ctx := providers.WithConversation(context.Background(), "conv-abc")
	resp, resolved, err := client.ChatStream(ctx, "acct", translate.ChatRequest{
		Model:    "GLM-5.3",
		Messages: []translate.ChatMessage{{Role: "user", Content: "hello"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	streamBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(streamBody), "hi") {
		t.Fatalf("stream body = %s", streamBody)
	}
	headers, body, _, _ := h.snapshot()
	if headers.Get("Authorization") != "Bearer access-1" {
		t.Fatalf("auth = %q", headers.Get("Authorization"))
	}
	if headers.Get("Chat-Id") == "" || headers.Get("Session-Id") == "" || headers.Get("x-deveco-task") == "" {
		t.Fatal("missing deveco session headers")
	}
	if !strings.HasPrefix(headers.Get("Session-Id"), "ses_") || len(headers.Get("Session-Id")) > 32 {
		t.Fatalf("Session-Id = %q", headers.Get("Session-Id"))
	}
	if body["model"] != "GLM-5.3" || body["stream"] != true {
		t.Fatalf("body model/stream = %v %v", body["model"], body["stream"])
	}
	if resolved.ReasoningLevel != "" {
		t.Fatalf("resolved level = %q", resolved.ReasoningLevel)
	}
	// exitSessionQueue is fired on body close (and releases the gate).
	deadline := time.Now().Add(time.Second)
	for {
		_, _, _, calls := h.snapshot()
		if calls > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	_, _, exitHeader, exitCalls := h.snapshot()
	if exitCalls == 0 {
		t.Fatal("exitSessionQueue was not called")
	}
	if exitHeader.Get("x-deveco-task") == "" || exitHeader.Get("Chat-Id") == "" {
		t.Fatal("exitSessionQueue missing turn headers")
	}
}

func TestChatNonStreamAggregates(t *testing.T) {
	h := &chatServerHarness{stream: strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"hel"}}]}`,
		`data: {"choices":[{"delta":{"content":"lo"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`,
		`data: [DONE]`,
	}, "\n")}
	server := h.server(t)
	defer server.Close()
	client, _ := newTestClient(t, server)
	outcome, err := client.ChatNonStream(context.Background(), "acct", translate.ChatRequest{
		Model:    "GLM-5.3",
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Content != "hello" || outcome.PromptTokens != 5 || outcome.CompletionTokens != 2 {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestChatStreamRewritesOverflowSSE(t *testing.T) {
	h := &chatServerHarness{stream: "data: {\"error\":{\"type\":\"OverLimitRequestBody\",\"code\":\"400\",\"message\":\"当前对话达到上下文容量上限\"}}\ndata: [DONE]\n"}
	server := h.server(t)
	defer server.Close()
	client, _ := newTestClient(t, server)
	resp, _, err := client.ChatStream(context.Background(), "acct", translate.ChatRequest{Model: "GLM-5.3"})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "context_length_exceeded") {
		t.Fatalf("stream body = %s", raw)
	}
}

func TestChatNonStreamOverflowError(t *testing.T) {
	h := &chatServerHarness{stream: "data: {\"error\":{\"type\":\"OverLimitRequestBody\",\"code\":\"400\",\"message\":\"too long\"}}\ndata: [DONE]\n"}
	server := h.server(t)
	defer server.Close()
	client, _ := newTestClient(t, server)
	_, err := client.ChatNonStream(context.Background(), "acct", translate.ChatRequest{Model: "GLM-5.3"})
	if err == nil {
		t.Fatal("expected overflow error")
	}
	perr, ok := err.(*providers.Error)
	if !ok || perr.Code != "context_length_exceeded" {
		t.Fatalf("error = %#v", err)
	}
}

func TestChatStreamErrorClassified(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/sse/codeGenie/exitSessionQueue") {
			return
		}
		if strings.HasPrefix(r.URL.Path, "/codeGenie/modelConfig") {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(429)
		_, _ = io.WriteString(w, `{"error":{"type":"QueueCapacityExceeded","message":"queue"}}`)
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	_, _, err := client.ChatStream(context.Background(), "acct", translate.ChatRequest{Model: "GLM-5.3"})
	if err == nil {
		t.Fatal("expected error")
	}
	perr, ok := err.(*providers.Error)
	if !ok || perr.Code != providers.CodeUpstreamQueued {
		t.Fatalf("error = %#v", err)
	}
}

func TestNativeChatStreamRawPreservesUnknownMembers(t *testing.T) {
	h := &chatServerHarness{stream: "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\ndata: [DONE]\n"}
	server := h.server(t)
	defer server.Close()
	client, _ := newTestClient(t, server)
	raw := json.RawMessage(`{"model":"GLM-5.3","messages":[{"role":"user","content":"hi"}],"my_custom_field":{"x":1},"stream":true}`)
	resp, _, err := client.ChatStreamRaw(context.Background(), "acct", raw, translate.ChatRequest{Model: "GLM-5.3"}, providers.RequestOptions{Model: "GLM-5.3"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	_, body, _, _ := h.snapshot()
	if _, ok := body["my_custom_field"]; !ok {
		t.Fatal("unknown member must survive the native chat path")
	}
}

func TestNativeChatStreamRawUnsupportedOnNonObject(t *testing.T) {
	client, _ := newTestClient(t, httptest.NewServer(http.NotFoundHandler()))
	_, _, err := client.ChatStreamRaw(context.Background(), "acct", json.RawMessage(`"just a string"`), translate.ChatRequest{}, providers.RequestOptions{})
	if err != providers.ErrUnsupported {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}
