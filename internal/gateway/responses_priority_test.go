package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type priorityAggregationResolver struct{ agg accounts.Aggregation }

func (r priorityAggregationResolver) Resolve(_ context.Context, _ string, _ map[string]bool) (accounts.Aggregation, error) {
	return r.agg, nil
}

type gatewayChatFake struct {
	calls atomic.Int32
}

func (f *gatewayChatFake) ChatNonStream(_ context.Context, _ string, _ translate.ChatRequest) (providers.ChatOutcome, error) {
	f.calls.Add(1)
	return providers.ChatOutcome{Content: "ok", FinishReason: "stop"}, nil
}

func (f *gatewayChatFake) ChatStream(_ context.Context, _ string, _ translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	f.calls.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n" +
				"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
				"data: [DONE]\n\n")),
	}, providers.ResolvedChat{}, nil
}

type gatewayNativeResponsesFake struct {
	calls atomic.Int32
}

func (f *gatewayNativeResponsesFake) ResponsesStream(_ context.Context, _ string, _ *translate.NativeResponsesRequest, _ providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	f.calls.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[]}}\n\n")),
	}, providers.ResolvedChat{}, nil
}

// End-to-end guard for the reported /v1/responses escape through an ordered
// aggregation: the top WorkBuddy seat has no native Responses adapter, while
// the later custom seat does. A fresh Responses request must still pick the
// WorkBuddy seat and relay the translated chat SSE stream.
func TestResponsesPriorityRouteDoesNotEscapeToNativeCustomSeat(t *testing.T) {
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "wb1", Provider: "workbuddy", Region: "cn", Runtime: string(providers.RuntimeInProcess), Models: []string{"deepseek-v4.1-flash"}})
	pool.Upsert(executor.Item{ID: "cu1", Provider: "custom", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: []string{"deepseek-v4.1-flash-1214"}})

	wbChat := &gatewayChatFake{}
	cuChat := &gatewayChatFake{}
	cuNative := &gatewayNativeResponsesFake{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: wbChat})
	registry.Register(providers.Adapter{ID: "custom", Chat: cuChat, NativeResponses: cuNative})

	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.Pool.SetAggregationStrategyOverride(true)

	crossPool := new(atomic.Bool)
	crossPool.Store(true)
	agg := accounts.Aggregation{
		ID:             "deepseek-v4-1-flash",
		Name:           "deepseek-v4.1-flash",
		Enabled:        true,
		Strategy:       accounts.AggregationPriority,
		AllowFallbacks: true,
		MaxAttempts:    5,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Region: "cn", Model: "deepseek-v4.1-flash", Priority: 0},
			{Provider: "custom", Region: "global", Model: "deepseek-v4.1-flash-1214", AccountID: "cu1", Priority: 3},
		},
	}
	h := &Handler{
		Executor:          ex,
		Pool:              pool,
		Aggregations:      priorityAggregationResolver{agg: agg},
		CrossProviderPool: crossPool,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/responses", h.HandleResponses)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		identity := auth.Identity{Kind: auth.KindKey, KeyID: "test-key", ModelAggregation: true}
		mux.ServeHTTP(w, r.WithContext(auth.WithIdentity(r.Context(), identity)))
	})

	body := `{"model":"deepseek-v4.1-flash","input":"hello","stream":true}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if wbChat.calls.Load() != 1 {
		t.Fatalf("workbuddy chat calls=%d, want 1 (top priority seat)", wbChat.calls.Load())
	}
	if cuNative.calls.Load() != 0 || cuChat.calls.Load() != 0 {
		t.Fatalf("custom seat called native=%d chat=%d while workbuddy seat 0 was healthy", cuNative.calls.Load(), cuChat.calls.Load())
	}
	if !strings.Contains(rec.Body.String(), "response.completed") {
		t.Fatalf("translated Responses stream missing terminal event: %s", rec.Body.String())
	}
}
