package executor

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// Regression for the ordered-aggregation escape through /v1/responses:
// native Responses capability must never filter seats out of the pool, or a
// priority group silently skips every earlier seat whose adapter has no native
// Responses surface and lands on the native-capable custom seat (then session
// affinity pins it there).

type nativeResponsesFake struct {
	calls atomic.Int32
	err   error
}

type nativeResponsesScriptFake struct {
	calls     atomic.Int32
	failCalls int32
}

func (f *nativeResponsesScriptFake) ResponsesStream(_ context.Context, _ string, _ *translate.NativeResponsesRequest, _ providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	if f.calls.Add(1) <= f.failCalls {
		return nil, providers.ResolvedChat{}, &providers.Error{Status: http.StatusTooManyRequests, Message: "rate limit"}
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[]}}\n\n")),
	}, providers.ResolvedChat{}, nil
}

func (f *nativeResponsesFake) ResponsesStream(_ context.Context, _ string, _ *translate.NativeResponsesRequest, _ providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	f.calls.Add(1)
	if f.err != nil {
		return nil, providers.ResolvedChat{}, f.err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[]}}\n\n")),
	}, providers.ResolvedChat{}, nil
}

type chatStreamFake struct {
	calls atomic.Int32
}

func (f *chatStreamFake) ChatNonStream(_ context.Context, _ string, _ translate.ChatRequest) (providers.ChatOutcome, error) {
	f.calls.Add(1)
	return providers.ChatOutcome{Content: "ok", FinishReason: "stop"}, nil
}

func (f *chatStreamFake) ChatStream(_ context.Context, _ string, _ translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	f.calls.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")),
	}, providers.ResolvedChat{}, nil
}

func drainStream(t *testing.T, res StreamResult) {
	t.Helper()
	if res.Response != nil && res.Response.Body != nil {
		_, _ = io.ReadAll(res.Response.Body)
		_ = res.Response.Body.Close()
	}
}

func priorityNativeTestPlan() *AggregatePlan {
	return NewAggregatePlan(accounts.Aggregation{
		ID:             "deepseek-v4-1-flash",
		Strategy:       accounts.AggregationPriority,
		AllowFallbacks: true,
		MaxAttempts:    5,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Region: "cn", Model: "deepseek-v4.1-flash", Priority: 0},
			{Provider: "custom", Region: "global", Model: "deepseek-v4.1-flash-1214", AccountID: "cu1", Priority: 3},
		},
	})
}

func priorityNativeTestPool() *Pool {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "wb1", Provider: "workbuddy", Region: "cn", Runtime: string(providers.RuntimeInProcess), Models: []string{"deepseek-v4.1-flash"}})
	pool.Upsert(Item{ID: "cu1", Provider: "custom", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: []string{"deepseek-v4.1-flash-1214"}})
	return pool
}

func newNativeTestRequest(t *testing.T) (*translate.NativeResponsesRequest, translate.ChatRequest) {
	return newNativeTestRequestForModel(t, "deepseek-v4.1-flash")
}

func newNativeTestRequestForModel(t *testing.T, model string) (*translate.NativeResponsesRequest, translate.ChatRequest) {
	t.Helper()
	native, err := translate.ParseNativeResponses([]byte(`{"model":"` + model + `","input":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	return native, translate.ChatRequest{
		Model:    model,
		Stream:   true,
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}
}

func TestNativeResponsesRequiredHonorsAggregateFallbackAndAttemptLimits(t *testing.T) {
	tests := []struct {
		name          string
		allowFallback bool
		maxAttempts   int
		members       []accounts.AggregationMember
		models        []string
		wantAttempts  int
	}{
		{
			name:          "fallbacks disabled",
			allowFallback: false,
			maxAttempts:   7,
			members: []accounts.AggregationMember{
				{Provider: "qoder", Model: "member-a", AccountID: "q1", Priority: 0},
				{Provider: "qoder", Model: "member-b", AccountID: "q2", Priority: 1},
			},
			models: []string{"member-a", "member-b"}, wantAttempts: 1,
		},
		{
			name:          "max attempts counts member pairs",
			allowFallback: true,
			maxAttempts:   2,
			members: []accounts.AggregationMember{
				{Provider: "qoder", Model: "member-a", AccountID: "q1", Priority: 0},
				{Provider: "qoder", Model: "member-b", AccountID: "q1", Priority: 0},
				{Provider: "qoder", Model: "member-c", AccountID: "q1", Priority: 0},
			},
			models: []string{"member-a", "member-b", "member-c"}, wantAttempts: 2,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			plan := NewAggregatePlan(accounts.Aggregation{
				ID: "native/" + strings.ReplaceAll(test.name, " ", "-"), Strategy: accounts.AggregationPriority,
				AllowFallbacks: test.allowFallback, MaxAttempts: test.maxAttempts, Members: test.members,
			})
			native, req := newNativeTestRequestForModel(t, plan.ID)
			pool := NewPool(nil, nil)
			pool.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: test.models})
			pool.Upsert(Item{ID: "q2", Provider: "qoder", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: test.models})
			pool.SetAggregationStrategyOverride(true)
			fake := &nativeResponsesFake{err: &providers.Error{Status: http.StatusTooManyRequests, Message: "rate limit"}}
			registry := providers.NewRegistry()
			registry.Register(providers.Adapter{ID: "qoder", Chat: &chatStreamFake{}, NativeResponses: fake})
			ex := NewChatExecutor(pool, "")
			ex.Providers = registry
			result, err := ex.ChatStreamProxyNativeOnly(WithAggregatePlan(context.Background(), plan), req, native, "", "")
			if err == nil {
				t.Fatal("expected every attempted native member to fail")
			}
			if got := fake.calls.Load(); got != int32(test.wantAttempts) || result.AttemptCount != test.wantAttempts {
				t.Fatalf("calls=%d attempts=%d, want %d", got, result.AttemptCount, test.wantAttempts)
			}
		})
	}
}

func TestNativeResponsesRequiredCanRetryAnotherMemberOnSameAccount(t *testing.T) {
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "native/member-pairs", Strategy: accounts.AggregationPriority, AllowFallbacks: true,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Model: "member-a", AccountID: "q1", Priority: 0},
			{Provider: "qoder", Model: "member-b", AccountID: "q1", Priority: 0},
		},
	})
	native, req := newNativeTestRequestForModel(t, plan.ID)
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: []string{"member-a", "member-b"}})
	pool.SetAggregationStrategyOverride(true)
	fake := &nativeResponsesScriptFake{failCalls: 1}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "qoder", Chat: &chatStreamFake{}, NativeResponses: fake})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry

	result, err := ex.ChatStreamProxyNativeOnly(WithAggregatePlan(context.Background(), plan), req, native, "", "")
	if err != nil {
		t.Fatalf("second aggregate member should be attempted: %v", err)
	}
	defer drainStream(t, result)
	if fake.calls.Load() != 2 || result.AttemptCount != 2 {
		t.Fatalf("calls=%d attempts=%d, want 2", fake.calls.Load(), result.AttemptCount)
	}
}

func TestPrefersNativeResponsesRespectsPriorityTopTier(t *testing.T) {
	plan := priorityNativeTestPlan()
	_, req := newNativeTestRequest(t)
	ctx := WithAggregatePlan(context.Background(), plan)

	wbChat := &chatStreamFake{}
	cuNative := &nativeResponsesFake{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: wbChat})
	registry.Register(providers.Adapter{ID: "custom", Chat: &chatStreamFake{}, NativeResponses: cuNative})
	ex := NewChatExecutor(priorityNativeTestPool(), "")
	ex.Providers = registry
	ex.Pool.SetAggregationStrategyOverride(true)

	if ex.PrefersNativeResponses(ctx, req, "", "") {
		t.Fatal("top priority seat (workbuddy) has no native Responses adapter; hint must stay false instead of skipping to the later custom seat")
	}
	if !ex.HasNativeResponsesRoute(ctx, req, "", "") {
		t.Fatal("a native-capable custom seat exists for a hard-native request; strict route check must be true")
	}

	// Top tier supports native Responses -> the hint turns true.
	registryTop := providers.NewRegistry()
	registryTop.Register(providers.Adapter{ID: "workbuddy", Chat: &chatStreamFake{}, NativeResponses: &nativeResponsesFake{}})
	registryTop.Register(providers.Adapter{ID: "custom", Chat: &chatStreamFake{}, NativeResponses: &nativeResponsesFake{}})
	ex.Providers = registryTop
	if !ex.PrefersNativeResponses(ctx, req, "", "") {
		t.Fatal("top priority seat supports native Responses; expected native hint true")
	}
}

func TestNativeResponsesPreferredDoesNotEscapePrioritySeat(t *testing.T) {
	plan := priorityNativeTestPlan()
	native, req := newNativeTestRequest(t)

	wbChat := &chatStreamFake{}
	cuChat := &chatStreamFake{}
	cuNative := &nativeResponsesFake{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: wbChat})
	registry.Register(providers.Adapter{ID: "custom", Chat: cuChat, NativeResponses: cuNative})
	ex := NewChatExecutor(priorityNativeTestPool(), "")
	ex.Providers = registry
	ex.Pool.SetAggregationStrategyOverride(true)

	// Fresh session: must pick the first priority seat, falling back to its
	// translated chat stream, and must never touch the custom native seat.
	ctx := WithAggregatePlan(context.Background(), plan)
	res, err := ex.ChatStreamProxyNativeResponses(ctx, req, native, "", "")
	if err != nil {
		t.Fatalf("native proxy: %v", err)
	}
	if res.Provider != "workbuddy" || res.AccountID != "wb1" {
		t.Fatalf("picked provider=%q account=%q, want workbuddy/wb1 (priority seat 0)", res.Provider, res.AccountID)
	}
	if res.NativeResponses {
		t.Fatal("workbuddy has no native Responses adapter; result must be a translated chat stream")
	}
	if cuNative.calls.Load() != 0 || cuChat.calls.Load() != 0 {
		t.Fatalf("custom seat called: native=%d chat=%d while workbuddy seat 0 was healthy", cuNative.calls.Load(), cuChat.calls.Load())
	}
	if wbChat.calls.Load() != 1 {
		t.Fatalf("workbuddy chat calls=%d, want 1", wbChat.calls.Load())
	}
	drainStream(t, res)

	// Sticky session previously bound to the custom seat must be preempted
	// back to the top seat even on the native Responses path.
	ex.SessionAffinity.Bind("native-prio-session", "cu1")
	stickyCtx := WithAggregatePlan(WithSessionKey(context.Background(), "native-prio-session"), plan)
	stickyRes, err := ex.ChatStreamProxyNativeResponses(stickyCtx, req, native, "", "")
	if err != nil {
		t.Fatalf("sticky native proxy: %v", err)
	}
	if stickyRes.Provider != "workbuddy" {
		t.Fatalf("sticky turn provider=%q, want workbuddy (no escape to custom)", stickyRes.Provider)
	}
	if stickyRes.Routing != routingStickyEscape {
		t.Fatalf("sticky turn routing=%q, want %q", stickyRes.Routing, routingStickyEscape)
	}
	if reason := ex.SessionAffinity.Stats().LastEscapeReason; reason != "priority_preempted" {
		t.Fatalf("escape reason=%q, want priority_preempted", reason)
	}
	if cuNative.calls.Load() != 0 || cuChat.calls.Load() != 0 {
		t.Fatalf("sticky turn hit custom: native=%d chat=%d", cuNative.calls.Load(), cuChat.calls.Load())
	}
	drainStream(t, stickyRes)
}

func TestNativeResponsesPreferredUsesNativeWhenTopSeatSupportsIt(t *testing.T) {
	plan := priorityNativeTestPlan()
	native, req := newNativeTestRequest(t)
	ctx := WithAggregatePlan(context.Background(), plan)

	wbNative := &nativeResponsesFake{}
	wbChat := &chatStreamFake{}
	cuNative := &nativeResponsesFake{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: wbChat, NativeResponses: wbNative})
	registry.Register(providers.Adapter{ID: "custom", Chat: &chatStreamFake{}, NativeResponses: cuNative})
	ex := NewChatExecutor(priorityNativeTestPool(), "")
	ex.Providers = registry
	ex.Pool.SetAggregationStrategyOverride(true)

	res, err := ex.ChatStreamProxyNativeResponses(ctx, req, native, "", "")
	if err != nil {
		t.Fatalf("native proxy: %v", err)
	}
	defer drainStream(t, res)
	if res.Provider != "workbuddy" || !res.NativeResponses {
		t.Fatalf("result provider=%q native=%v, want workbuddy native Responses", res.Provider, res.NativeResponses)
	}
	if wbNative.calls.Load() != 1 || wbChat.calls.Load() != 0 || cuNative.calls.Load() != 0 {
		t.Fatalf("calls wbNative=%d wbChat=%d cuNative=%d", wbNative.calls.Load(), wbChat.calls.Load(), cuNative.calls.Load())
	}
}

func TestNativeResponsesPreferredFallsBackToChatOnNativeError(t *testing.T) {
	plan := priorityNativeTestPlan()
	native, req := newNativeTestRequest(t)
	ctx := WithAggregatePlan(context.Background(), plan)

	// A native-capable multi-protocol account whose native call returns
	// ErrUnsupported must fall back to its chat dispatch without re-routing.
	cuNative := &nativeResponsesFake{err: providers.ErrUnsupported}
	cuChat := &chatStreamFake{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: &chatStreamFake{}})
	registry.Register(providers.Adapter{ID: "custom", Chat: cuChat, NativeResponses: cuNative})
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "cu1", Provider: "custom", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: []string{"deepseek-v4.1-flash-1214"}})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.Pool.SetAggregationStrategyOverride(true)

	res, err := ex.ChatStreamProxyNativeResponses(ctx, req, native, "", "")
	if err != nil {
		t.Fatalf("native proxy fallback: %v", err)
	}
	defer drainStream(t, res)
	if res.Provider != "custom" || res.AccountID != "cu1" || res.NativeResponses {
		t.Fatalf("result provider=%q account=%q native=%v, want custom/cu1 translated chat", res.Provider, res.AccountID, res.NativeResponses)
	}
	if cuNative.calls.Load() != 1 || cuChat.calls.Load() != 1 {
		t.Fatalf("calls native=%d chat=%d, want 1/1", cuNative.calls.Load(), cuChat.calls.Load())
	}
}

func TestNativeResponsesFailoverFromNativeTierToChatTier(t *testing.T) {
	plan := NewAggregatePlan(accounts.Aggregation{
		ID:             "native-failover",
		Strategy:       accounts.AggregationPriority,
		AllowFallbacks: true,
		MaxAttempts:    5,
		Members: []accounts.AggregationMember{
			{Provider: "codexnative", Region: "global", Model: "deepseek-v4.1-flash", Priority: 0},
			{Provider: "workbuddy", Region: "cn", Model: "deepseek-v4.1-flash", Priority: 1},
		},
	})
	native, req := newNativeTestRequest(t)
	ctx := WithAggregatePlan(context.Background(), plan)

	codexNative := &nativeResponsesFake{err: &providers.Error{Status: http.StatusTooManyRequests, Message: "rate limit"}}
	wbChat := &chatStreamFake{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "codexnative", Chat: &chatStreamFake{}, NativeResponses: codexNative})
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: wbChat})
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "cx1", Provider: "codexnative", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: []string{"deepseek-v4.1-flash"}})
	pool.Upsert(Item{ID: "wb1", Provider: "workbuddy", Region: "cn", Runtime: string(providers.RuntimeInProcess), Models: []string{"deepseek-v4.1-flash"}})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.Pool.SetAggregationStrategyOverride(true)

	res, err := ex.ChatStreamProxyNativeResponses(ctx, req, native, "", "")
	if err != nil {
		t.Fatalf("native failover: %v", err)
	}
	defer drainStream(t, res)
	if res.Provider != "workbuddy" || res.NativeResponses {
		t.Fatalf("result provider=%q native=%v, want workbuddy translated chat after native tier failure", res.Provider, res.NativeResponses)
	}
	if codexNative.calls.Load() != 1 || wbChat.calls.Load() != 1 {
		t.Fatalf("calls codexnative=%d workbuddyChat=%d, want 1/1", codexNative.calls.Load(), wbChat.calls.Load())
	}
}

func TestNativeResponsesRequiredOnlyRoutesNativeCapableSeats(t *testing.T) {
	plan := priorityNativeTestPlan()
	native, req := newNativeTestRequest(t)
	ctx := WithAggregatePlan(context.Background(), plan)

	wbChat := &chatStreamFake{}
	cuNative := &nativeResponsesFake{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: wbChat})
	registry.Register(providers.Adapter{ID: "custom", Chat: &chatStreamFake{}, NativeResponses: cuNative})
	ex := NewChatExecutor(priorityNativeTestPool(), "")
	ex.Providers = registry
	ex.Pool.SetAggregationStrategyOverride(true)

	res, err := ex.ChatStreamProxyNativeOnly(ctx, req, native, "", "")
	if err != nil {
		t.Fatalf("native-only: %v", err)
	}
	defer drainStream(t, res)
	if res.Provider != "custom" || res.AccountID != "cu1" || !res.NativeResponses {
		t.Fatalf("result provider=%q account=%q native=%v, want custom/cu1 native", res.Provider, res.AccountID, res.NativeResponses)
	}
	if wbChat.calls.Load() != 0 || cuNative.calls.Load() != 1 {
		t.Fatalf("calls workbuddyChat=%d customNative=%d, want 0/1", wbChat.calls.Load(), cuNative.calls.Load())
	}

	// A required native request whose only native adapter cannot speak
	// Responses must fail instead of silently degrading to chat.
	cuNative.err = providers.ErrUnsupported
	ex2 := NewChatExecutor(priorityNativeTestPool(), "")
	ex2.Providers = registry
	ex2.Pool.SetAggregationStrategyOverride(true)
	if _, err := ex2.ChatStreamProxyNativeOnly(ctx, req, native, "", ""); err == nil {
		t.Fatal("required native route must not fall back to chat")
	}
}
