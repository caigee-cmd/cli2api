package executor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// A cross-provider aggregate must walk to the next member when the first
// member reports an error in its first stream frame. The frame is encoded as a
// JSON string, which is what the Trae adapter used to emit at the time this
// regression was reported.
func TestAggregateStreamFailsOverProviderQuotaError(t *testing.T) {
	var firstHits, secondHits atomic.Int32
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		firstHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: error\ndata: \"solo error code=4008 msg=Your requests have exceeded the quota.\"\n\n")
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		secondHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer second.Close()

	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "first", URL: first.URL, Provider: "trae", Region: "cn", Runtime: "child_process", Models: []string{"real-a"}})
	pool.Upsert(Item{ID: "second", URL: second.URL, Provider: "custom", Region: "api", Runtime: "child_process", Models: []string{"real-b"}})
	plan := NewAggregatePlan(accounts.Aggregation{
		ID:             "logical",
		Strategy:       accounts.AggregationPriority,
		AllowFallbacks: true,
		Members: []accounts.AggregationMember{
			{Provider: "trae", Region: "cn", Model: "real-a", Priority: 0},
			{Provider: "custom", Region: "api", Model: "real-b", Priority: 1},
		},
	})
	ex := NewChatExecutor(pool, "")
	ex.Pool.SetAggregationStrategyOverride(true)
	ctx := WithAggregatePlan(context.Background(), plan)
	stream, err := ex.ChatStreamProxy(ctx, translate.ChatRequest{
		Model: "logical", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Response.Body.Close()
	if stream.AccountID != "second" || firstHits.Load() != 1 || secondHits.Load() != 1 {
		t.Fatalf("account=%q first=%d second=%d", stream.AccountID, firstHits.Load(), secondHits.Load())
	}
	body, err := io.ReadAll(stream.Response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "recovered") {
		t.Fatalf("body=%q", body)
	}
}

func TestChatStreamProxyFailsOverStringErrorFirstEvent(t *testing.T) {
	var aHits, bHits atomic.Int32
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		aHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: error\ndata: \"solo error code=4008 msg=Your requests have exceeded the quota.\"\n\n")
	}))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		bHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer b.Close()

	pool := NewPool([]string{a.URL, b.URL}, []string{"a", "b"})
	for _, item := range []Item{
		{ID: "a", URL: a.URL, Provider: "qoder", Region: "global", Runtime: "child_process"},
		{ID: "b", URL: b.URL, Provider: "qoder", Region: "global", Runtime: "child_process"},
	} {
		pool.Upsert(item)
	}
	ex := NewChatExecutor(pool, "")
	ex.HTTPClient = a.Client()

	stream, err := ex.ChatStreamProxy(context.Background(), translate.ChatRequest{
		Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "a", "")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Response.Body.Close()
	if stream.AccountID != "b" || aHits.Load() != 1 || bHits.Load() != 1 {
		t.Fatalf("account=%q aHits=%d bHits=%d", stream.AccountID, aHits.Load(), bHits.Load())
	}
	body, err := io.ReadAll(stream.Response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "recovered") {
		t.Fatalf("body=%q", body)
	}
}

func TestObserveStreamFailureClassifiesStringSoloQuota(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "trae", Provider: "trae", Region: "cn", Models: []string{"real-a"}})
	ex := NewChatExecutor(pool, "")
	ex.ObserveStreamFailure(context.Background(), translate.ChatRequest{Model: "logical"}, "trae", errors.New("solo error code=4008 msg=Your requests have exceeded the quota."), "real-a")
	item, ok := pool.ByID("trae")
	if !ok || !item.AccountUpstreamQuotaCooling(time.Now()) {
		t.Fatalf("string Solo quota must cool the account: %+v", item)
	}
}
func TestProbeFrameFailureClassifiesStringQuotaError(t *testing.T) {
	classified, failed := probeFrameFailure("error", `"solo error code=4008 msg=Your requests have exceeded the quota."`)
	if !failed {
		t.Fatal("string error event must fail the stream probe")
	}
	if classified.Kind != accounts.KindQuota {
		t.Fatalf("kind=%q, want %q (message=%q)", classified.Kind, accounts.KindQuota, classified.Message)
	}
}

func TestProbeStreamBodyInlineClassifiesMultilineErrorData(t *testing.T) {
	body := "data: {\"code\":4008,\n" +
		"data: \"message\":\"Your requests have exceeded the quota.\"}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"must not be read\"}}]}\n\n"
	reader, classified, err := probeStreamBodyInline(context.Background(), io.NopCloser(strings.NewReader(body)))
	if err == nil {
		if reader != nil {
			_ = reader.Close()
		}
		t.Fatal("multi-line quota error was accepted as the first event")
	}
	if reader != nil {
		_ = reader.Close()
		t.Fatal("failed probe returned a replay reader")
	}
	if classified.Kind != accounts.KindQuota {
		t.Fatalf("kind=%q, want %q, classified=%+v", classified.Kind, accounts.KindQuota, classified)
	}
}

func TestProbeStreamBodyInlineClassifiesMultilineResponseFailure(t *testing.T) {
	body := "data: {\"type\":\"response.failed\",\n" +
		"data: \"response\":{\"status\":\"failed\",\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"slow down\"}}}\n\n"
	reader, classified, err := probeStreamBodyInline(context.Background(), io.NopCloser(strings.NewReader(body)))
	if err == nil {
		if reader != nil {
			_ = reader.Close()
		}
		t.Fatal("multi-line response.failed was accepted as the first event")
	}
	if classified.Kind != accounts.KindRateLimit {
		t.Fatalf("kind=%q, want %q, classified=%+v", classified.Kind, accounts.KindRateLimit, classified)
	}
}

func TestProbeStreamBodyInlineAcceptsCompleteJSONWithoutFrameSeparator(t *testing.T) {
	body := "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n" +
		"data: [DONE]\n"
	reader, _, err := probeStreamBodyInline(context.Background(), io.NopCloser(strings.NewReader(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	replayed, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if string(replayed) != body {
		t.Fatalf("replay=%q, want %q", replayed, body)
	}
}

func TestProbeFrameFailureRecognizesTerminalResponsesAndTypedErrors(t *testing.T) {
	cases := []struct {
		name   string
		event  string
		data   string
		failed bool
		kind   string
	}{
		{
			name:   "response failed with nested error",
			event:  "response.failed",
			data:   `{"type":"response.failed","response":{"status":"failed","error":{"code":"rate_limit_exceeded","message":"slow down"}}}`,
			failed: true,
			kind:   accounts.KindRateLimit,
		},
		{
			name:   "top-level quota code and message",
			data:   `{"code":4008,"message":"Your requests have exceeded the quota."}`,
			failed: true,
			kind:   accounts.KindQuota,
		},
		{
			name:   "choice frame with message field",
			data:   `{"choices":[{"delta":{"content":"hello","message":"user text"}}]}`,
			failed: false,
		},
		{
			name:   "choice frame with null error",
			data:   `{"choices":[{"delta":{"content":"hello"}}],"error":null}`,
			failed: false,
		},
		{
			name:   "error alongside empty choices",
			data:   `{"choices":[],"error":{"code":"rate_limit_exceeded","message":"slow down"}}`,
			failed: true,
			kind:   accounts.KindRateLimit,
		},
		{
			name:   "ordinary responses delta",
			event:  "response.output_text.delta",
			data:   `{"type":"response.output_text.delta","delta":"hello"}`,
			failed: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			classified, failed := probeFrameFailure(tc.event, tc.data)
			if failed != tc.failed {
				t.Fatalf("failed=%v, want %v, classified=%+v", failed, tc.failed, classified)
			}
			if tc.failed && classified.Kind != tc.kind {
				t.Fatalf("kind=%q, want %q, classified=%+v", classified.Kind, tc.kind, classified)
			}
		})
	}
}

func TestChatStreamProxyFailsOverResponsesFailedFirstEvent(t *testing.T) {
	var firstHits, secondHits atomic.Int32
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		firstHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"slow down\"}}}\n\n")
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		secondHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer second.Close()

	pool := NewPool([]string{first.URL, second.URL}, []string{"first", "second"})
	pool.Upsert(Item{ID: "first", URL: first.URL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{"glm-5.2"}})
	pool.Upsert(Item{ID: "second", URL: second.URL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{"glm-5.2"}})
	ex := NewChatExecutor(pool, "")
	ex.HTTPClient = first.Client()

	stream, err := ex.ChatStreamProxy(context.Background(), translate.ChatRequest{
		Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "first", "")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Response.Body.Close()
	if stream.AccountID != "second" || firstHits.Load() != 1 || secondHits.Load() != 1 {
		t.Fatalf("account=%q firstHits=%d secondHits=%d", stream.AccountID, firstHits.Load(), secondHits.Load())
	}
	body, err := io.ReadAll(stream.Response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "recovered") {
		t.Fatalf("body=%q", body)
	}
}

func TestChatStreamProxyFailsOverMultilineErrorData(t *testing.T) {
	var firstHits, secondHits atomic.Int32
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		firstHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, ": keep-alive\n\n"+
			"data: {\"code\":4008,\n"+
			"data: \"message\":\"Your requests have exceeded the quota.\"}\n\n")
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		secondHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer second.Close()

	pool := NewPool([]string{first.URL, second.URL}, []string{"first", "second"})
	pool.Upsert(Item{ID: "first", URL: first.URL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{"glm-5.2"}})
	pool.Upsert(Item{ID: "second", URL: second.URL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{"glm-5.2"}})
	ex := NewChatExecutor(pool, "")
	ex.HTTPClient = first.Client()

	stream, err := ex.ChatStreamProxy(context.Background(), translate.ChatRequest{
		Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "first", "")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Response.Body.Close()
	if stream.AccountID != "second" || firstHits.Load() != 1 || secondHits.Load() != 1 {
		t.Fatalf("account=%q firstHits=%d secondHits=%d", stream.AccountID, firstHits.Load(), secondHits.Load())
	}
	body, err := io.ReadAll(stream.Response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "recovered") {
		t.Fatalf("body=%q", body)
	}
}

func TestScopeHasCapacityUsesAggregateMemberModels(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "trae", Provider: "trae", Region: "cn", Models: []string{"real-a"}})
	pool.Upsert(Item{ID: "custom", Provider: "custom", Region: "api", Models: []string{"real-b"}})
	plan := NewAggregatePlan(accounts.Aggregation{
		ID:             "logical",
		Strategy:       accounts.AggregationPriority,
		AllowFallbacks: true,
		Members: []accounts.AggregationMember{
			{Provider: "trae", Region: "cn", Model: "real-a", Priority: 0},
			{Provider: "custom", Region: "api", Model: "real-b", Priority: 1},
		},
	})
	executor := NewChatExecutor(pool, "")

	if !executor.scopeHasCapacity("", "", "logical", nil, nil, plan) {
		t.Fatal("a ready aggregate member on another provider must be visible as capacity")
	}
}

func TestStickyQuotaEscapeOnlyEnabledForAggregateFailover(t *testing.T) {
	quota := NewExecutionError(Classified{
		Kind: accounts.KindQuota, Code: "insufficient_quota", Message: "quota exhausted",
	}, nil)
	if scope, _ := stickyPinnedProviderExhausted(quota, false); scope != stickyEscapeNone {
		t.Fatal("plain provider pin must keep quota terminal")
	}
	if scope, reason := stickyPinnedProviderExhausted(quota, true); scope != stickyEscapeAny || reason != "provider_quota_exhausted" {
		t.Fatalf("aggregate quota escape = %v/%q", scope, reason)
	}
}

func TestProbeFrameFailurePreservesMessageHeartbeat(t *testing.T) {
	classified, failed := probeFrameFailure("", `{"type":"message","message":"keepalive"}`)
	if failed {
		t.Fatalf("message heartbeat classified as failure: %+v", classified)
	}
}
