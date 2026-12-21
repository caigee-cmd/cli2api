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

func TestProviderHasCapacityUsesAggregateMemberModels(t *testing.T) {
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

	if !executor.providerHasCapacity("trae", "cn", "logical", nil, nil, plan) {
		t.Fatal("a ready aggregate member on another provider must be visible as capacity")
	}
}

func TestStickyQuotaEscapeOnlyEnabledForAggregateFailover(t *testing.T) {
	quota := NewExecutionError(Classified{
		Kind: accounts.KindQuota, Code: "insufficient_quota", Message: "quota exhausted",
	}, nil)
	if ok, _ := stickyPinnedProviderExhausted(quota, false); ok {
		t.Fatal("plain provider pin must keep quota terminal")
	}
	if ok, reason := stickyPinnedProviderExhausted(quota, true); !ok || reason != "provider_quota_exhausted" {
		t.Fatalf("aggregate quota escape = %v/%q", ok, reason)
	}
}
