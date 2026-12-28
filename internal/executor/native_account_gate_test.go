package executor

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// gateNativeFake exposes every native slot like custom does and answers the
// per-account gate.
type gateNativeFake struct {
	allowed bool
}

func (g *gateNativeFake) SupportsNativeEntry(_ context.Context, _ string, _ providers.NativeEntry, _ string) bool {
	return g.allowed
}

func (g *gateNativeFake) ResponsesStream(_ context.Context, _ string, _ *translate.NativeResponsesRequest, _ providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	return nil, providers.ResolvedChat{}, providers.ErrUnsupported
}

func (g *gateNativeFake) MessagesStreamRaw(_ context.Context, _ string, _ json.RawMessage, _ translate.ChatRequest, _ providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	return nil, providers.ResolvedChat{}, providers.ErrUnsupported
}

func (g *gateNativeFake) MessagesNonStreamRaw(_ context.Context, _ string, _ json.RawMessage, _ translate.ChatRequest, _ providers.RequestOptions) (json.RawMessage, providers.ResolvedChat, error) {
	return nil, providers.ResolvedChat{}, providers.ErrUnsupported
}

func TestNativeRouteHintsRespectAccountGate(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "acc-gated", Provider: "gated", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})
	gate := &gateNativeFake{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{
		ID: "gated", Chat: &chatStreamFake{},
		NativeResponses: gate, NativeAnthropic: gate, NativeAnthropicNonStream: gate,
	})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	req := translate.ChatRequest{Model: "m"}
	ctx := context.Background()

	if ex.HasNativeResponsesRoute(ctx, req, "", "") {
		t.Fatal("gate denied responses: route hint must be false")
	}
	if ex.HasNativeAnthropicRoute(ctx, req, "", "") {
		t.Fatal("gate denied messages: route hint must be false")
	}

	gate.allowed = true
	if !ex.HasNativeResponsesRoute(ctx, req, "", "") {
		t.Fatal("gate allowed responses: route hint must be true")
	}
	if !ex.HasNativeAnthropicRoute(ctx, req, "", "") {
		t.Fatal("gate allowed messages: route hint must be true")
	}
}
