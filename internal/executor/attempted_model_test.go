package executor

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestAggregateStreamResultCarriesAttemptedMemberModel(t *testing.T) {
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "qoder", Chat: fakeInProcessStreamFunc(func(_ context.Context, _ string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
		if req.Model != "real-a" {
			t.Fatalf("dispatched model = %q, want real-a", req.Model)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")),
		}, providers.ResolvedChat{}, nil
	})})
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "account-a", Provider: "qoder", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: []string{"real-a"}})
	pool.SetAggregationStrategyOverride(true)
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "public-logical-model", Strategy: accounts.AggregationPriority, AllowFallbacks: true,
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "real-a", Priority: 0}},
	})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.StreamFirstByte = time.Second
	ex.StreamIdle = time.Second
	ctx := WithRequestID(WithAggregatePlan(context.Background(), plan), "req-attempted-model")
	result, err := ex.ChatStreamProxy(ctx, translate.ChatRequest{
		Model: "public-logical-model", Stream: true,
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer result.Response.Body.Close()
	if result.AttemptedModel != "real-a" || result.PoolAccountID != "account-a" {
		t.Fatalf("stream result = %+v, want attempted real-a on account-a", result)
	}
	_, _ = io.ReadAll(result.Response.Body)
}

type malformedNativeResponses struct{}

type lateErrorBody struct {
	data []byte
}

func (b *lateErrorBody) Read(p []byte) (int, error) {
	if len(b.data) == 0 {
		return 0, io.ErrUnexpectedEOF
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	return n, nil
}

func (b *lateErrorBody) Close() error { return nil }

func (malformedNativeResponses) ResponsesStream(context.Context, string, *translate.NativeResponsesRequest, providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: &lateErrorBody{data: []byte(
			"data: {\"type\":\"response.created\",\"response\":{\"status\":\"in_progress\",\"output\":[]}}\n\n",
		)},
	}, providers.ResolvedChat{}, nil
}

func TestNativeResponsesLateCollectionFailureCoolsAttemptedMemberModel(t *testing.T) {
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "qoder", Chat: &chatStreamFake{}, NativeResponses: malformedNativeResponses{}})
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "account-a", Provider: "qoder", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: []string{"real-a"}})
	pool.SetAggregationStrategyOverride(true)
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "public-logical-model", Strategy: accounts.AggregationPriority, AllowFallbacks: true,
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "real-a", Priority: 0}},
	})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.StreamFirstByte = time.Second
	ex.StreamIdle = time.Second
	native, err := translate.ParseNativeResponses([]byte(`{"model":"public-logical-model","input":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithRequestID(WithAggregatePlan(context.Background(), plan), "req-native-attempted-model")
	req := translate.ChatRequest{
		Model: "public-logical-model", Stream: true,
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}
	if _, err := ex.NativeResponsesNonStream(ctx, req, native, "", ""); err == nil {
		t.Fatal("malformed late native Responses event unexpectedly succeeded")
	}
	item, ok := pool.ByID("account-a")
	if !ok {
		t.Fatal("account missing from pool")
	}
	if item.ModelUpstreamDownUntil["real-a"].IsZero() {
		t.Fatalf("attempted provider model was not cooled: %+v", item.ModelUpstreamDownUntil)
	}
	if !item.ModelUpstreamDownUntil["public-logical-model"].IsZero() {
		t.Fatalf("logical aggregate model was incorrectly cooled: %+v", item.ModelUpstreamDownUntil)
	}
}
