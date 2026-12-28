package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type fallbackChatProvider struct {
	streamCalls    atomic.Int32
	nonStreamCalls atomic.Int32
}

func (p *fallbackChatProvider) ChatNonStream(context.Context, string, translate.ChatRequest) (providers.ChatOutcome, error) {
	p.nonStreamCalls.Add(1)
	return providers.ChatOutcome{Model: "m", Content: "chat", FinishReason: "stop", PromptTokens: 1, CompletionTokens: 1}, nil
}

func (p *fallbackChatProvider) ChatStream(context.Context, string, translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	p.streamCalls.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"data: {\"choices\":[{\"delta\":{\"content\":\"chat\"}}]}\n\n" +
				"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
				"data: [DONE]\n\n")),
	}, providers.ResolvedChat{}, nil
}

func (p *fallbackChatProvider) total() int32 {
	return p.streamCalls.Load() + p.nonStreamCalls.Load()
}

type rejectingNativeResponses struct {
	calls atomic.Int32
}

func (p *rejectingNativeResponses) ResponsesStream(context.Context, string, *translate.NativeResponsesRequest, providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	p.calls.Add(1)
	return nil, providers.ResolvedChat{}, providers.ErrUnsupported
}

type countingNativeResponses struct {
	calls atomic.Int32
}

func (p *countingNativeResponses) ResponsesStream(context.Context, string, *translate.NativeResponsesRequest, providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	p.calls.Add(1)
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

type countingAnthropicBridge struct {
	calls atomic.Int32
}

func (p *countingAnthropicBridge) MessagesStreamRaw(context.Context, string, json.RawMessage, translate.ChatRequest, providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	p.calls.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(matrixAnthropicSSE)),
	}, providers.ResolvedChat{}, nil
}

func (p *countingAnthropicBridge) MessagesNonStreamRaw(context.Context, string, json.RawMessage, translate.ChatRequest, providers.RequestOptions) (json.RawMessage, providers.ResolvedChat, error) {
	p.calls.Add(1)
	return json.RawMessage(`{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"bridge"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":1}}`), providers.ResolvedChat{}, nil
}

func newFallbackGatewayHandler(pool *executor.Pool, registry *providers.Registry) *Handler {
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.StreamFirstByte = 2 * time.Second
	ex.StreamIdle = 2 * time.Second
	ex.NonStreamTimeout = 2 * time.Second
	crossPool := new(atomic.Bool)
	crossPool.Store(true)
	return &Handler{Executor: ex, Pool: pool, CrossProviderPool: crossPool}
}

func postResponses(t *testing.T, h *Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.HandleResponses(rec, req)
	return rec
}

// A non-stream Responses request whose account cannot serve native Responses
// must cost exactly one upstream generation: the gateway's ChatNonStream
// fallback. The native path must not generate a chat stream it then discards.
func TestResponsesNonStreamFallbackGeneratesOnce(t *testing.T) {
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "a", Provider: "custom", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})

	chat := &fallbackChatProvider{}
	native := &rejectingNativeResponses{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "custom", Chat: chat, NativeResponses: native})
	h := newFallbackGatewayHandler(pool, registry)

	rec := postResponses(t, h, `{"model":"m","input":"hi","stream":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if total := chat.total(); total != 1 {
		t.Fatalf("upstream chat generations = %d (stream=%d non-stream=%d), want 1",
			total, chat.streamCalls.Load(), chat.nonStreamCalls.Load())
	}
	if !strings.Contains(rec.Body.String(), `"object":"response"`) {
		t.Fatalf("response body = %s", rec.Body.String())
	}
}

// A pool that mixes an Anthropic-native account with a native Responses
// account must not reject the whole request when the Responses body cannot be
// converted to Anthropic Messages: another candidate can still serve it.
func TestResponsesMixedPoolServesNativeResponsesWhenAnthropicBridgeCannotConvert(t *testing.T) {
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "resp1", Provider: "resp", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})
	pool.Upsert(executor.Item{ID: "anth1", Provider: "anth", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})

	respChat := &fallbackChatProvider{}
	respNative := &countingNativeResponses{}
	anthChat := &fallbackChatProvider{}
	anthBridge := &countingAnthropicBridge{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "resp", Chat: respChat, NativeResponses: respNative})
	registry.Register(providers.Adapter{
		ID:                       "anth",
		Chat:                     anthChat,
		NativeAnthropic:          anthBridge,
		NativeAnthropicNonStream: anthBridge,
		NativeEntries:            []providers.NativeEntry{providers.NativeEntryMessages},
	})
	h := newFallbackGatewayHandler(pool, registry)

	// No max_output_tokens: the Responses -> Anthropic bridge cannot carry it.
	rec := postResponses(t, h, `{"model":"m","input":"hi","stream":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := anthBridge.calls.Load(); got != 0 {
		t.Fatalf("anthropic bridge calls = %d, want 0 for a request it cannot convert", got)
	}
	if total := respChat.total() + anthChat.total(); total != 0 || respNative.calls.Load() != 1 || !strings.Contains(rec.Body.String(), `"text":"native"`) {
		t.Fatalf("expected one lossless native generation, got native=%d chat=%d body=%s", respNative.calls.Load(), total, rec.Body.String())
	}
	stream := postResponses(t, h, `{"model":"m","input":"hi","stream":true}`)
	if stream.Code != 200 || respNative.calls.Load() != 2 || !strings.Contains(stream.Body.String(), "response.completed") {
		t.Fatalf("native mixed stream: %d %s", stream.Code, stream.Body.String())
	}
}

// A Responses body that converts cleanly still takes the single-hop bridge.
func TestResponsesMixedPoolUsesAnthropicBridgeWhenConvertible(t *testing.T) {
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "anth1", Provider: "anth", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})

	anthChat := &fallbackChatProvider{}
	anthBridge := &countingAnthropicBridge{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{
		ID:                       "anth",
		Chat:                     anthChat,
		NativeAnthropic:          anthBridge,
		NativeAnthropicNonStream: anthBridge,
		NativeEntries:            []providers.NativeEntry{providers.NativeEntryMessages},
	})
	h := newFallbackGatewayHandler(pool, registry)

	rec := postResponses(t, h, `{"model":"m","input":"hi","max_output_tokens":32,"stream":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := anthBridge.calls.Load(); got != 1 {
		t.Fatalf("anthropic bridge calls = %d, want 1", got)
	}
	if total := anthChat.total(); total != 0 {
		t.Fatalf("chat generations = %d, want 0 when the bridge serves the request", total)
	}
}
