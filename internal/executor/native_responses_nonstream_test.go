package executor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// nativeNonStreamProbe counts every upstream generation a Responses non-stream
// request can cause: the native Responses attempt, a chat stream, and a chat
// non-stream call.
type nativeNonStreamProbe struct {
	chatStreamCalls    atomic.Int32
	chatNonStreamCalls atomic.Int32
	nativeCalls        atomic.Int32
	nativeErr          error
}

func (p *nativeNonStreamProbe) ChatNonStream(context.Context, string, translate.ChatRequest) (providers.ChatOutcome, error) {
	p.chatNonStreamCalls.Add(1)
	return providers.ChatOutcome{Model: "m", Content: "chat", FinishReason: "stop"}, nil
}

func (p *nativeNonStreamProbe) ChatStream(context.Context, string, translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	p.chatStreamCalls.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"data: {\"choices\":[{\"delta\":{\"content\":\"chat\"}}]}\n\n" +
				"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
				"data: [DONE]\n\n")),
	}, providers.ResolvedChat{}, nil
}

func (p *nativeNonStreamProbe) ResponsesStream(context.Context, string, *translate.NativeResponsesRequest, providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	p.nativeCalls.Add(1)
	if p.nativeErr != nil {
		return nil, providers.ResolvedChat{}, p.nativeErr
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"model\":\"m\"," +
				"\"output\":[{\"type\":\"message\",\"id\":\"msg_1\",\"role\":\"assistant\",\"status\":\"completed\"," +
				"\"content\":[{\"type\":\"output_text\",\"text\":\"native\"}]}]," +
				"\"usage\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}}\n\n")),
	}, providers.ResolvedChat{}, nil
}

func nativeResponsesNonStreamRequest(t *testing.T) *translate.NativeResponsesRequest {
	t.Helper()
	native, err := translate.ParseResponses([]byte(`{"model":"m","input":"hi","stream":false}`))
	if err != nil {
		t.Fatal(err)
	}
	return native
}

func newNativeNonStreamExecutor(t *testing.T, pool *Pool, registry *providers.Registry) ChatExecutor {
	t.Helper()
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.StreamFirstByte = 2 * time.Second
	ex.StreamIdle = 2 * time.Second
	ex.NonStreamTimeout = 2 * time.Second
	return ex
}

// A non-stream Responses request that lands on an account without native
// Responses must not spend an upstream chat call inside the native path: the
// gateway answers such a request through ChatNonStream, so a chat stream here
// would be a second generation of the same answer.
func TestNativeResponsesNonStreamSkipsChatCallForNonNativeAccount(t *testing.T) {
	notReady := false
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "native", Provider: "resp", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}, Ready: &notReady})
	pool.Upsert(Item{ID: "chatonly", Provider: "chatonly", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})

	chat := &nativeNonStreamProbe{}
	native := &nativeNonStreamProbe{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "resp", Chat: chat, NativeResponses: native})
	registry.Register(providers.Adapter{ID: "chatonly", Chat: chat})
	ex := newNativeNonStreamExecutor(t, pool, registry)

	_, err := ex.NativeResponsesNonStream(context.Background(), translate.ChatRequest{Model: "m"}, nativeResponsesNonStreamRequest(t), "", "")
	if !errors.Is(err, providers.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported so the gateway falls back to ChatNonStream", err)
	}
	if got := chat.chatStreamCalls.Load(); got != 0 {
		t.Fatalf("chat stream calls = %d, want 0 (the native path must not generate before the gateway fallback)", got)
	}
	if got := chat.chatNonStreamCalls.Load(); got != 0 {
		t.Fatalf("chat non-stream calls = %d, want 0", got)
	}
	if got := native.nativeCalls.Load(); got != 0 {
		t.Fatalf("native calls = %d, want 0 for an account without native Responses", got)
	}
}

// An adapter that owns the native Responses slot but rejects this request must
// not turn the non-stream native path into a chat stream that is thrown away.
func TestNativeResponsesNonStreamDoesNotFallBackToChatStreamWhenAdapterRejectsNative(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a", Provider: "resp", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})

	chat := &nativeNonStreamProbe{}
	native := &nativeNonStreamProbe{nativeErr: providers.ErrUnsupported}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "resp", Chat: chat, NativeResponses: native})
	ex := newNativeNonStreamExecutor(t, pool, registry)

	_, err := ex.NativeResponsesNonStream(context.Background(), translate.ChatRequest{Model: "m"}, nativeResponsesNonStreamRequest(t), "", "")
	if !errors.Is(err, providers.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
	if got := native.nativeCalls.Load(); got != 1 {
		t.Fatalf("native calls = %d, want 1", got)
	}
	if got := chat.chatStreamCalls.Load(); got != 0 {
		t.Fatalf("chat stream calls = %d, want 0 (no discarded chat stream)", got)
	}
}

// A native Responses account still serves the request in one generation.
func TestNativeResponsesNonStreamKeepsSingleNativeGeneration(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a", Provider: "resp", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})

	chat := &nativeNonStreamProbe{}
	native := &nativeNonStreamProbe{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "resp", Chat: chat, NativeResponses: native})
	ex := newNativeNonStreamExecutor(t, pool, registry)

	result, err := ex.NativeResponsesNonStream(context.Background(), translate.ChatRequest{Model: "m"}, nativeResponsesNonStreamRequest(t), "", "")
	if err != nil {
		t.Fatalf("err = %v, want success", err)
	}
	if !strings.Contains(string(result.Response), `"text":"native"`) {
		t.Fatalf("native response = %s", result.Response)
	}
	if got := chat.chatStreamCalls.Load() + chat.chatNonStreamCalls.Load(); got != 0 {
		t.Fatalf("chat calls = %d, want 0 for a native Responses account", got)
	}
}

type bridgeDeadlineProvider struct {
	started  chan struct{}
	canceled chan struct{}
}

func (p *bridgeDeadlineProvider) MessagesNonStreamRaw(ctx context.Context, _ string, _ json.RawMessage, _ translate.ChatRequest, _ providers.RequestOptions) (json.RawMessage, providers.ResolvedChat, error) {
	close(p.started)
	<-ctx.Done()
	close(p.canceled)
	return nil, providers.ResolvedChat{}, ctx.Err()
}

// The Responses -> Anthropic bridge must stop at the route wall-clock budget
// like every other non-stream path, and an expired route budget must not cool
// the account that was merely slow.
func TestNativeAnthropicResponsesNonStreamHonorsRouteDeadline(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a", Provider: "anth", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})

	bridge := &bridgeDeadlineProvider{started: make(chan struct{}), canceled: make(chan struct{})}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "anth", NativeAnthropicNonStream: bridge})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.RouteWallClock = 40 * time.Millisecond
	ex.NonStreamTimeout = 5 * time.Second

	raw := json.RawMessage(`{"model":"m","input":"hi","max_output_tokens":16}`)
	started := time.Now()
	_, err := ex.NativeAnthropicResponsesNonStream(context.Background(), translate.ChatRequest{Model: "m"}, raw, "", "")
	if err == nil {
		t.Fatal("expected route deadline")
	}
	var executionErr *ExecutionError
	if !errors.As(err, &executionErr) || executionErr.Classified.Code != "route_deadline" || executionErr.Classified.Status != http.StatusGatewayTimeout {
		t.Fatalf("error = %#v, want classified route_deadline gateway timeout", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("route deadline took %s, want under one second", elapsed)
	}
	select {
	case <-bridge.started:
	default:
		t.Fatal("provider attempt did not start")
	}
	select {
	case <-bridge.canceled:
	case <-time.After(time.Second):
		t.Fatal("route deadline did not cancel the in-flight provider attempt")
	}
	item, ok := pool.ByID("a")
	if !ok || !item.DownUntil.IsZero() || !item.GatewayDownUntil.IsZero() || !item.UpstreamDownUntil.IsZero() {
		t.Fatalf("route deadline changed account cooldown state: %+v", item)
	}
}

type bridgeStreamProvider struct {
	mu    sync.Mutex
	calls map[string]int
	delay time.Duration
}

func (p *bridgeStreamProvider) MessagesStreamRaw(ctx context.Context, accountID string, _ json.RawMessage, _ translate.ChatRequest, _ providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	p.mu.Lock()
	if p.calls == nil {
		p.calls = map[string]int{}
	}
	p.calls[accountID]++
	p.mu.Unlock()
	select {
	case <-time.After(p.delay):
	case <-ctx.Done():
		return nil, providers.ResolvedChat{}, ctx.Err()
	}
	return nil, providers.ResolvedChat{}, providers.ErrUnsupported
}

func (p *bridgeStreamProvider) callsFor(accountID string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[accountID]
}

// A streaming bridge must not start another attempt once the route budget is
// gone, even on a failover path that does not consult the failover gate.
func TestNativeAnthropicResponsesStreamStopsWhenRouteBudgetExpired(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a", Provider: "anth", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})
	pool.Upsert(Item{ID: "b", Provider: "anth", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})

	bridge := &bridgeStreamProvider{delay: 80 * time.Millisecond}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "anth", NativeAnthropic: bridge})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.RouteWallClock = 20 * time.Millisecond
	ex.StreamFirstByte = 5 * time.Second

	raw := json.RawMessage(`{"model":"m","input":"hi","max_output_tokens":16}`)
	_, err := ex.NativeAnthropicResponsesStream(context.Background(), translate.ChatRequest{Model: "m", Stream: true}, raw, "", "")
	if err == nil {
		t.Fatal("expected route deadline")
	}
	var executionErr *ExecutionError
	if !errors.As(err, &executionErr) || executionErr.Classified.Code != "route_deadline" {
		t.Fatalf("error = %#v, want classified route_deadline", err)
	}
	if got := bridge.callsFor("a") + bridge.callsFor("b"); got != 1 {
		t.Fatalf("bridge stream attempts = %d (a=%d b=%d), want 1: no attempt may start after the route budget expired",
			got, bridge.callsFor("a"), bridge.callsFor("b"))
	}
}
