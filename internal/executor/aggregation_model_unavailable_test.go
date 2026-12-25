package executor

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestAggregateStreamFailsOverWorkBuddyModelUnavailable(t *testing.T) {
	const unavailableBody = `{"code":11102,"msg":"model [DeepSeek-V4.1-Flash] service info not found","displayMsg":{"en":"Model unavailable. Please switch models"}}`

	var workbuddyHits, customHits atomic.Int32
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: fakeInProcessStreamFunc(func(_ context.Context, _ string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
		workbuddyHits.Add(1)
		if req.Model != "real-workbuddy" {
			t.Fatalf("workbuddy model=%q, want dispatched concrete model", req.Model)
		}
		return nil, providers.ResolvedChat{}, &providers.Error{
			Kind: accounts.KindModelNotAvailable, Status: http.StatusBadRequest,
			Code: "11102", Message: unavailableBody,
		}
	})})
	registry.Register(providers.Adapter{ID: "custom", Chat: fakeInProcessStreamFunc(func(_ context.Context, _ string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
		customHits.Add(1)
		if req.Model != "real-custom" {
			t.Fatalf("custom model=%q, want dispatched concrete model", req.Model)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(
				"data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"}}]}\n\n" +
					"data: [DONE]\n\n",
			)),
		}, providers.ResolvedChat{}, nil
	})})

	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "workbuddy-a", Provider: "workbuddy", Region: "cn", Runtime: string(providers.RuntimeInProcess), Models: []string{"real-workbuddy"}})
	pool.Upsert(Item{ID: "custom-b", Provider: "custom", Region: "api", Runtime: string(providers.RuntimeInProcess), Models: []string{"real-custom"}})
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "logical", Strategy: accounts.AggregationPriority, AllowFallbacks: true,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Region: "cn", Model: "real-workbuddy", Priority: 0},
			{Provider: "custom", Region: "api", Model: "real-custom", Priority: 1},
		},
	})

	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.Pool.SetAggregationStrategyOverride(true)
	ex.StreamFirstByte = time.Second
	ex.StreamIdle = time.Second
	var attempts []accounts.RequestAttempt
	ex.OnAttempt = func(attempt accounts.RequestAttempt) { attempts = append(attempts, attempt) }

	ctx := WithRequestID(WithAggregatePlan(context.Background(), plan), "req-workbuddy-model-unavailable")
	stream, err := ex.ChatStreamProxy(ctx, translate.ChatRequest{
		Model: "logical", Stream: true,
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Response.Body.Close()
	if stream.AccountID != "custom-b" || workbuddyHits.Load() != 1 || customHits.Load() != 1 {
		t.Fatalf("account=%q workbuddy=%d custom=%d", stream.AccountID, workbuddyHits.Load(), customHits.Load())
	}
	body, err := io.ReadAll(stream.Response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "recovered") {
		t.Fatalf("body=%q", body)
	}

	item, ok := pool.ByID("workbuddy-a")
	if !ok || ItemCouldServeModel(item, "real-workbuddy") {
		t.Fatalf("unavailable model was not evicted from the WorkBuddy account: %+v", item)
	}
	if until := item.ModelUpstreamDownUntil["real-workbuddy"]; until.IsZero() || !time.Now().Before(until) {
		t.Fatalf("unavailable model was not placed on a hold: %+v", item.ModelUpstreamDownUntil)
	}
	if !item.DownUntil.IsZero() {
		t.Fatalf("model-unavailable hold must not cool the whole account: %+v", item)
	}
	if len(attempts) != 2 || attempts[0].Status != accounts.AttemptStatusFailover ||
		attempts[0].ErrorKind != accounts.KindModelNotAvailable || attempts[0].ErrorCode != "11102" ||
		attempts[1].Status != accounts.AttemptStatusOK {
		t.Fatalf("attempts=%+v", attempts)
	}
}
