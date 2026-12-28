package executor

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type aggResolverStub struct {
	agg accounts.Aggregation
	hit int
}

func (s *aggResolverStub) Resolve(_ context.Context, id string, _ []string) (accounts.Aggregation, error) {
	s.hit++
	if id != s.agg.ID {
		return accounts.Aggregation{}, accounts.ErrAggregationNotFound
	}
	return s.agg, nil
}

func TestAggregateFailoverSettingsDriveAttempts(t *testing.T) {
	pool := aggTestPool()
	resolver := &aggResolverStub{agg: accounts.Aggregation{
		ID: "my-model", Enabled: true, Strategy: accounts.AggregationPriority,
		AllowFallbacks: false, MaxAttempts: 7,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Model: "model-a", Priority: 0},
			{Provider: "workbuddy", Model: "model-b", Priority: 1},
		},
	}}
	e := ChatExecutor{Pool: pool, MaxAttempts: 6}
	prepared, err := e.Prepare(PrepareInput{
		Context:           context.Background(),
		Request:           translate.ChatRequest{Model: "my-model", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity:          auth.ConsoleIdentity(),
		CrossProviderPool: true,
		Aggregations:      resolver,
		Now:               time.Now(),
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	loop := e.newRouteLoop(prepared.Context, "", "", prepared.Request)
	if loop.attempts != 1 {
		t.Fatalf("allow_fallbacks=false must cap attempts to 1, got %d", loop.attempts)
	}

	resolver.agg.AllowFallbacks = true
	resolver.agg.MaxAttempts = 2
	prepared, err = e.Prepare(PrepareInput{
		Context:           context.Background(),
		Request:           translate.ChatRequest{Model: "my-model", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity:          auth.ConsoleIdentity(),
		CrossProviderPool: true,
		Aggregations:      resolver,
		Now:               time.Now(),
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	loop = e.newRouteLoop(prepared.Context, "", "", prepared.Request)
	if loop.attempts != 2 {
		t.Fatalf("max_attempts=2 must cap attempts to 2, got %d", loop.attempts)
	}

	resolver.agg.MaxAttempts = 0
	prepared, err = e.Prepare(PrepareInput{
		Context:           context.Background(),
		Request:           translate.ChatRequest{Model: "my-model", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity:          auth.ConsoleIdentity(),
		CrossProviderPool: true,
		Aggregations:      resolver,
		Now:               time.Now(),
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	loop = e.newRouteLoop(prepared.Context, "", "", prepared.Request)
	if loop.attempts < 2 {
		t.Fatalf("max_attempts=0 must try every candidate, got %d", loop.attempts)
	}
}

func TestAggregateLateStreamFailureCoolsAttemptedMemberModel(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "account-a", Provider: "qoder", Region: "global", Models: []string{"real-a"}})
	e := ChatExecutor{Pool: pool}
	resolver := &aggResolverStub{agg: accounts.Aggregation{
		ID: "public-logical-model", Enabled: true, Strategy: accounts.AggregationPriority,
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "real-a"}},
	}}
	prepared, err := e.Prepare(PrepareInput{
		Context:  context.Background(),
		Request:  translate.ChatRequest{Model: "public-logical-model"},
		Identity: auth.ConsoleIdentity(), CrossProviderPool: true, Aggregations: resolver, Now: time.Now(),
	})
	if err != nil {
		t.Fatalf("prepare aggregate: %v", err)
	}
	loop := e.newRouteLoop(prepared.Context, "", "", prepared.Request)
	model := loop.attemptModel(Item{ID: "account-a", Provider: "qoder", Models: []string{"real-a"}}, prepared.Request)
	if model != "real-a" {
		t.Fatalf("attempted model = %q, want real-a", model)
	}
	streamResult := StreamResult{PoolAccountID: "account-a", AttemptedModel: model}
	e.ObserveStreamFailure(prepared.Context, prepared.Request, streamResult.PoolAccountID,
		&providers.Error{Kind: accounts.KindModelNotAvailable, Message: "model unavailable"}, streamResult.AttemptedModel)
	item, ok := pool.ByID("account-a")
	if !ok {
		t.Fatal("account missing from pool")
	}
	if _, ok := item.ModelDownUntil["real-a"]; !ok {
		t.Fatalf("attempted provider model was not cooled: %+v", item.ModelDownUntil)
	}
	if _, ok := item.ModelDownUntil["public-logical-model"]; ok {
		t.Fatalf("logical aggregate model must not be cooled: %+v", item.ModelDownUntil)
	}
}

func TestAggregateInProcessStreamResultCarriesMemberModel(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{
		ID: "account-a", Provider: "workbuddy", Region: "cn", Runtime: "in_process",
		Models: []string{"real-a"},
	})
	var dispatched []string
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: fakeInProcessStreamFunc(func(_ context.Context, _ string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
		dispatched = append(dispatched, req.Model)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\n")),
		}, providers.ResolvedChat{}, nil
	})})
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "public-logical-model", Strategy: accounts.AggregationPriority, AllowFallbacks: true,
		Members: []accounts.AggregationMember{{Provider: "workbuddy", Model: "real-a"}},
	})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	ctx := WithAggregatePlan(context.Background(), plan)
	req := translate.ChatRequest{Model: "public-logical-model", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}}
	result, err := ex.ChatStreamProxy(ctx, req, "", "")
	if err != nil {
		t.Fatalf("stream proxy: %v", err)
	}
	if result.Response != nil && result.Response.Body != nil {
		defer result.Response.Body.Close()
	}
	if len(dispatched) != 1 || dispatched[0] != "real-a" {
		t.Fatalf("dispatched models = %v, want [real-a]", dispatched)
	}
	if result.AttemptedModel != "real-a" {
		t.Fatalf("attempted model = %q, want real-a", result.AttemptedModel)
	}
	ex.ObserveStreamFailure(ctx, req, result.PoolAccountID, &providers.Error{
		Kind: accounts.KindRateLimit, Status: http.StatusTooManyRequests, RetryAfter: time.Minute, Message: "late stream failure",
	}, result.AttemptedModel)
	item, ok := pool.ByID("account-a")
	if !ok {
		t.Fatal("account missing from pool")
	}
	if _, ok := item.ModelDownUntil["real-a"]; !ok {
		t.Fatalf("attempted provider model was not cooled: %+v", item.ModelDownUntil)
	}
	if _, ok := item.ModelDownUntil["public-logical-model"]; ok {
		t.Fatalf("logical aggregate model must not be cooled: %+v", item.ModelDownUntil)
	}
}

func TestAggregateExhaustiveAttemptsCapped(t *testing.T) {
	pool := NewPool(nil, nil)
	for i := 0; i < maxExhaustiveAttempts+24; i++ {
		pool.Upsert(Item{
			ID: fmt.Sprintf("q%d", i), Provider: "qoder", Region: "global",
			Runtime: "child_process", Models: []string{"model-a"},
		})
	}
	pool.Upsert(Item{
		ID: "wb0", Provider: "workbuddy", Region: "cn",
		Runtime: "child_process", Models: []string{"model-b"},
	})
	resolver := &aggResolverStub{agg: accounts.Aggregation{
		ID: "my-model", Enabled: true, Strategy: accounts.AggregationPriority,
		AllowFallbacks: true, MaxAttempts: 0,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Model: "model-a", Priority: 0},
			{Provider: "workbuddy", Model: "model-b", Priority: 1},
		},
	}}
	e := ChatExecutor{Pool: pool}
	pool.SetAggregationStrategyOverride(true)
	prepared, err := e.Prepare(PrepareInput{
		Context:           context.Background(),
		Request:           translate.ChatRequest{Model: "my-model", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity:          auth.ConsoleIdentity(),
		CrossProviderPool: true,
		Aggregations:      resolver,
		Now:               time.Now(),
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	loop := e.newRouteLoop(prepared.Context, "", "", prepared.Request)
	if loop.attempts != maxExhaustiveAttempts {
		t.Fatalf("exhaustive aggregate attempts = %d, want %d", loop.attempts, maxExhaustiveAttempts)
	}
	if loop.tierBudget != maxExhaustiveAttempts {
		t.Fatalf("exhaustive aggregate tier budget = %d, want %d", loop.tierBudget, maxExhaustiveAttempts)
	}
}

func TestAggregatePrepareToRoute(t *testing.T) {
	pool := aggTestPool()
	resolver := &aggResolverStub{agg: accounts.Aggregation{
		ID: "my-model", Enabled: true, Strategy: accounts.AggregationPriority,
		AllowFallbacks: true, MaxAttempts: 3,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Model: "model-a", Priority: 0},
			{Provider: "workbuddy", Model: "model-b", Priority: 1},
		},
	}}
	e := ChatExecutor{Pool: pool}

	prepared, err := e.Prepare(PrepareInput{
		Context:           context.Background(),
		Request:           translate.ChatRequest{Model: "my-model", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity:          auth.ConsoleIdentity(),
		CrossProviderPool: true,
		Aggregations:      resolver,
		Now:               time.Now(),
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if resolver.hit != 1 {
		t.Fatalf("resolver called %d times, want 1 (snapshot once)", resolver.hit)
	}
	plan := aggregatePlanFrom(prepared.Context)
	if plan == nil || plan.ID != "my-model" {
		t.Fatalf("plan not attached to context: %+v", plan)
	}
	// The loop must not pin a provider for an aggregated request and must route
	// only to members.
	loop := e.newRouteLoop(prepared.Context, "", "", prepared.Request)
	if loop.resolver == nil {
		t.Fatal("route loop missing aggregate resolver")
	}
	counts := map[string]int{}
	for i := 0; i < 10; i++ {
		item, _, err := loop.pickNext(e, "my-model")
		if err != nil {
			t.Fatalf("pick: %v", err)
		}
		counts[item.ID]++
	}
	if counts["trae"] != 0 || counts["qoder"]+counts["workbuddy"] != 10 {
		t.Fatalf("unexpected aggregate routing: %v", counts)
	}
}

func TestAggregateChatFailsOverAcrossMembersOnOneAccount(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{
		ID: "qoder", Provider: "qoder", Region: "global", Runtime: "in_process",
		Models: []string{"model-a", "model-b"},
	})
	pool.SetAggregationStrategyOverride(true)
	var models []string
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "qoder", Chat: fakeInProcessChatFunc(func(_ context.Context, _ string, req translate.ChatRequest) (providers.ChatOutcome, error) {
		models = append(models, req.Model)
		if req.Model == "model-a" {
			return providers.ChatOutcome{}, &providers.Error{Kind: KindRateLimit, Status: 429, Message: "limited"}
		}
		return providers.ChatOutcome{Content: "ok"}, nil
	})})
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "my-model", Strategy: accounts.AggregationPriority, AllowFallbacks: true,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Model: "model-a", Priority: 0},
			{Provider: "qoder", Model: "model-b", Priority: 1},
		},
	})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	ctx := WithAggregatePlan(context.Background(), plan)
	result, err := ex.ChatNonStream(ctx, translate.ChatRequest{
		Model: "my-model", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != "ok" || result.AttemptCount != 2 || len(models) != 2 || models[0] != "model-a" || models[1] != "model-b" {
		t.Fatalf("result=%+v models=%v", result, models)
	}
}
