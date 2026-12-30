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

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	applogs "github.com/caigee-cmd/cli2api/internal/logs"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

const matrixOpenAISSE = "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"plan\"}}]}\n\n" +
	"data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n" +
	"data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
	"data: {\"id\":\"c1\",\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":4,\"total_tokens\":7}}\n\n" +
	"data: [DONE]\n\n"

type matrixProvider struct {
	outcome        providers.ChatOutcome
	nonStreamErr   error
	streamErr      error
	streamBody     string
	streamResolved providers.ResolvedChat
	nativeChatRaw  json.RawMessage
	nativeAnthRaw  json.RawMessage
	nativeAnthSSE  string
	nativeRespSSE  string
}

func TestGatewayLogsOutputLimitAsIncomplete(t *testing.T) {
	chatBody := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	messagesBody := `{"model":"m","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`
	chat := &matrixProvider{
		outcome:       providers.ChatOutcome{Content: "partial", FinishReason: "length"},
		streamBody:    strings.Replace(matrixOpenAISSE, `"finish_reason":"stop"`, `"finish_reason":"length"`, 1),
		nativeChatRaw: json.RawMessage(`{"choices":[{"message":{"content":"partial"},"finish_reason":"length"}]}`),
		nativeAnthRaw: json.RawMessage(`{"type":"message","content":[{"type":"text","text":"partial"}],"stop_reason":"max_tokens"}`),
	}
	for _, test := range []struct {
		name, path, body, terminal string
		adapter                    providers.Adapter
	}{
		{"chat", "/v1/chat/completions", chatBody, `"finish_reason":"length"`, providers.Adapter{Chat: chat}},
		{"chat stream", "/v1/chat/completions", `{"stream":true,` + chatBody[1:], `"finish_reason":"length"`, providers.Adapter{Chat: chat}},
		{"messages", "/v1/messages", messagesBody, `"stop_reason":"max_tokens"`, providers.Adapter{Chat: chat}},
		{"messages stream", "/v1/messages", `{"stream":true,` + messagesBody[1:], `"stop_reason":"max_tokens"`, providers.Adapter{Chat: chat}},
		{"responses", "/v1/responses", `{"model":"m","input":"hi"}`, `"reason":"max_output_tokens"`, providers.Adapter{Chat: chat}},
		{"native chat", "/v1/chat/completions", chatBody, `"finish_reason":"length"`, providers.Adapter{
			Chat: chat, UpstreamDialect: providers.DialectOpenAIChat,
			NativeEntries: []providers.NativeEntry{providers.NativeEntryChat}, NativeChatNonStream: chat,
		}},
		{"native messages", "/v1/messages", messagesBody, `"stop_reason":"max_tokens"`, providers.Adapter{
			Chat: chat, UpstreamDialect: providers.DialectAnthropicMessages,
			NativeEntries: []providers.NativeEntry{providers.NativeEntryMessages}, NativeAnthropicNonStream: chat,
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &recordingRequestStore{}
			recorder := applogs.NewRequestRecorder(store)
			defer recorder.Close()
			response := runCacheUsageGateway(t, test.adapter, "workbuddy", test.path, test.body, recorder)
			recorder.Close()
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), test.terminal) {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			if entry := latestCacheUsageLog(t, store); entry.Status != accounts.RequestStatusIncomplete || entry.ErrorCode != "" {
				t.Fatalf("request log status=%s error=%q", entry.Status, entry.ErrorCode)
			}
		})
	}
}

func (p *matrixProvider) ChatNonStream(context.Context, string, translate.ChatRequest) (providers.ChatOutcome, error) {
	if p.nonStreamErr != nil {
		return providers.ChatOutcome{}, p.nonStreamErr
	}
	return p.outcome, nil
}

func (p *matrixProvider) ChatStream(context.Context, string, translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	if p.streamErr != nil {
		return nil, providers.ResolvedChat{}, p.streamErr
	}
	body := p.streamBody
	if body == "" {
		body = matrixOpenAISSE
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, p.streamResolved, nil
}

func (p *matrixProvider) ChatStreamRaw(context.Context, string, json.RawMessage, translate.ChatRequest, providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	return p.ChatStream(context.Background(), "", translate.ChatRequest{})
}

func (p *matrixProvider) ChatNonStreamRaw(context.Context, string, json.RawMessage, translate.ChatRequest, providers.RequestOptions) (json.RawMessage, providers.ResolvedChat, error) {
	if len(p.nativeChatRaw) == 0 {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	return p.nativeChatRaw, providers.ResolvedChat{}, nil
}

func (p *matrixProvider) MessagesStreamRaw(context.Context, string, json.RawMessage, translate.ChatRequest, providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	if p.nativeAnthSSE == "" {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(p.nativeAnthSSE)),
	}, providers.ResolvedChat{}, nil
}

func (p *matrixProvider) MessagesNonStreamRaw(context.Context, string, json.RawMessage, translate.ChatRequest, providers.RequestOptions) (json.RawMessage, providers.ResolvedChat, error) {
	if len(p.nativeAnthRaw) == 0 {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	return p.nativeAnthRaw, providers.ResolvedChat{}, nil
}

func (p *matrixProvider) ResponsesStream(context.Context, string, *translate.NativeResponsesRequest, providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	if p.nativeRespSSE == "" {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(p.nativeRespSSE)),
	}, providers.ResolvedChat{}, nil
}

func runMatrixGateway(t *testing.T, adapter providers.Adapter, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "p1", Provider: "workbuddy", Region: "cn", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})
	if adapter.ID == "" {
		adapter.ID = "workbuddy"
	}
	registry := providers.NewRegistry()
	registry.Register(adapter)
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.StreamFirstByte = 2 * time.Second
	ex.StreamIdle = 2 * time.Second
	ex.NonStreamTimeout = 2 * time.Second
	crossPool := new(atomic.Bool)
	crossPool.Store(true)
	h := &Handler{Executor: ex, Pool: pool, CrossProviderPool: crossPool}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", h.HandleChatCompletions)
	mux.HandleFunc("/v1/messages", h.HandleAnthropicMessages)
	mux.HandleFunc("/v1/responses", h.HandleResponses)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func matrixCompatOutcome() providers.ChatOutcome {
	cacheRead := 2
	cacheWrite := 1
	return providers.ChatOutcome{
		Model:            "m",
		Content:          "answer",
		Reasoning:        "plan",
		ToolCalls:        json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"get_time","arguments":"{}"}}]`),
		FinishReason:     "tool_calls",
		PromptTokens:     5,
		CompletionTokens: 7,
		CacheReadTokens:  &cacheRead,
		CacheWriteTokens: &cacheWrite,
		UsageSource:      "upstream",
	}
}

func TestGatewayProtocolMatrixCompatNonStream(t *testing.T) {
	adapter := providers.Adapter{ID: "workbuddy", Chat: &matrixProvider{outcome: matrixCompatOutcome()}}

	t.Run("chat", func(t *testing.T) {
		rec := runMatrixGateway(t, adapter, "/v1/chat/completions", `{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"get_time","parameters":{"type":"object"}}}]}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		choice := body["choices"].([]any)[0].(map[string]any)
		message := choice["message"].(map[string]any)
		if message["content"] != "answer" || message["reasoning_content"] != "plan" || choice["finish_reason"] != "tool_calls" {
			t.Fatalf("chat body=%s", rec.Body.String())
		}
		if calls, _ := message["tool_calls"].([]any); len(calls) != 1 {
			t.Fatalf("tool_calls lost: %s", rec.Body.String())
		}
		usage := body["usage"].(map[string]any)
		if usage["prompt_tokens"] != float64(5) || usage["completion_tokens"] != float64(7) || usage["total_tokens"] != float64(12) {
			t.Fatalf("usage=%v", usage)
		}
	})

	t.Run("messages", func(t *testing.T) {
		rec := runMatrixGateway(t, adapter, "/v1/messages", `{"model":"m","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["type"] != "message" || body["stop_reason"] != "tool_use" {
			t.Fatalf("messages body=%s", rec.Body.String())
		}
		blocks := body["content"].([]any)
		var sawThinking, sawText, sawTool bool
		for _, raw := range blocks {
			block := raw.(map[string]any)
			switch block["type"] {
			case "thinking":
				sawThinking = block["thinking"] == "plan"
			case "text":
				sawText = block["text"] == "answer"
			case "tool_use":
				sawTool = block["name"] == "get_time"
			}
		}
		if !sawThinking || !sawText || !sawTool {
			t.Fatalf("messages blocks=%v", blocks)
		}
		usage := body["usage"].(map[string]any)
		if usage["input_tokens"] != float64(2) || usage["output_tokens"] != float64(7) || usage["cache_read_input_tokens"] != float64(2) || usage["cache_creation_input_tokens"] != float64(1) {
			t.Fatalf("usage=%v", usage)
		}
	})

	t.Run("responses", func(t *testing.T) {
		rec := runMatrixGateway(t, adapter, "/v1/responses", `{"model":"m","input":"hi","stream":false}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["object"] != "response" || body["status"] != "completed" {
			t.Fatalf("responses body=%s", rec.Body.String())
		}
		output, _ := body["output"].([]any)
		var sawText, sawCall bool
		for _, raw := range output {
			item := raw.(map[string]any)
			if item["type"] == "message" {
				sawText = true
			}
			if item["type"] == "function_call" && item["name"] == "get_time" {
				sawCall = true
			}
		}
		if !sawText || !sawCall {
			t.Fatalf("responses output=%v", output)
		}
	})
}

func TestGatewayProtocolMatrixCompatStream(t *testing.T) {
	adapter := providers.Adapter{ID: "workbuddy", Chat: &matrixProvider{streamBody: matrixOpenAISSE}}

	t.Run("chat", func(t *testing.T) {
		rec := runMatrixGateway(t, adapter, "/v1/chat/completions", `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		raw := rec.Body.String()
		if !strings.Contains(raw, `"content":"hi"`) || !strings.Contains(raw, "data: [DONE]") {
			t.Fatalf("chat stream=%s", raw)
		}
	})

	t.Run("messages", func(t *testing.T) {
		rec := runMatrixGateway(t, adapter, "/v1/messages", `{"model":"m","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		raw := rec.Body.String()
		for _, want := range []string{"event: message_start", "event: content_block_delta", `"text":"hi"`, "event: message_stop"} {
			if !strings.Contains(raw, want) {
				t.Fatalf("messages stream missing %q: %s", want, raw)
			}
		}
		events := parseAnthropicEvents(t, raw)
		validateAnthropicEventOrder(t, events)
	})

	t.Run("responses", func(t *testing.T) {
		rec := runMatrixGateway(t, adapter, "/v1/responses", `{"model":"m","input":"hi","stream":true}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		raw := rec.Body.String()
		if !strings.Contains(raw, "response.completed") || !strings.Contains(raw, `"delta":"hi"`) {
			t.Fatalf("responses stream=%s", raw)
		}
	})
}

func TestGatewayProtocolMatrixToolTerminalAndUsage(t *testing.T) {
	// The usage-only chunk follows finish_reason. Neither it nor [DONE]
	// should add another generation, lose the tool, or reset the finish.
	wire := openAIChunk(map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_1", "type": "function", "function": map[string]any{"name": "get_time", "arguments": `{}`},
	}}}) + openAIFinishChunk("tool_calls") + openAIUsageChunk() + "data: [DONE]\n\n"
	for _, tc := range []struct{ path, body, terminal, finish string }{
		{"/v1/messages", `{"model":"m","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, "message_stop", `"stop_reason":"tool_use"`},
		{"/v1/responses", `{"model":"m","input":"hi","stream":true}`, "response.completed", `"status":"completed"`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			adapter := providers.Adapter{ID: "workbuddy", Chat: &matrixProvider{streamBody: wire}}
			rec := runMatrixGateway(t, adapter, tc.path, tc.body)
			raw := rec.Body.String()
			if rec.Code != 200 || strings.Count(raw, "event: "+tc.terminal+"\n") != 1 || !strings.Contains(raw, tc.finish) || !strings.Contains(raw, `"name":"get_time"`) || !strings.Contains(raw, `"output_tokens":5`) {
				t.Fatalf("unexpected converted stream: %d %s", rec.Code, raw)
			}
		})
	}
}

func TestGatewayProtocolMatrixNative(t *testing.T) {
	t.Run("native chat non-stream preserves unknown fields", func(t *testing.T) {
		raw := json.RawMessage(`{"id":"up-1","object":"chat.completion","model":"upstream-model","x_vendor":"keep","choices":[{"index":0,"message":{"role":"assistant","content":"native"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`)
		adapter := providers.Adapter{
			ID: "workbuddy", UpstreamDialect: providers.DialectOpenAIChat,
			NativeEntries:       []providers.NativeEntry{providers.NativeEntryChat},
			Chat:                &matrixProvider{outcome: matrixCompatOutcome()},
			NativeChat:          &matrixProvider{nativeChatRaw: raw},
			NativeChatNonStream: &matrixProvider{nativeChatRaw: raw},
		}
		rec := runMatrixGateway(t, adapter, "/v1/chat/completions", `{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"x_vendor":"keep"`) || !strings.Contains(rec.Body.String(), `"content":"native"`) {
			t.Fatalf("native chat body lost fields: %s", rec.Body.String())
		}
	})

	t.Run("native anthropic non-stream preserves cache usage", func(t *testing.T) {
		raw := json.RawMessage(`{"id":"msg_up","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"native"}],"stop_reason":"end_turn","x_vendor":"keep","usage":{"input_tokens":4,"output_tokens":2,"cache_read_input_tokens":3,"cache_creation_input_tokens":1}}`)
		adapter := providers.Adapter{
			ID: "workbuddy", UpstreamDialect: providers.DialectAnthropicMessages,
			NativeEntries:            []providers.NativeEntry{providers.NativeEntryMessages},
			Chat:                     &matrixProvider{outcome: matrixCompatOutcome()},
			NativeAnthropic:          &matrixProvider{nativeAnthSSE: matrixAnthropicSSE},
			NativeAnthropicNonStream: &matrixProvider{nativeAnthRaw: raw},
		}
		rec := runMatrixGateway(t, adapter, "/v1/messages", `{"model":"m","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `"x_vendor":"keep"`) || !strings.Contains(rec.Body.String(), `"cache_read_input_tokens":3`) {
			t.Fatalf("native anthropic body lost fields: %s", rec.Body.String())
		}
	})

	t.Run("native anthropic stream relays verbatim", func(t *testing.T) {
		adapter := providers.Adapter{
			ID: "workbuddy", UpstreamDialect: providers.DialectAnthropicMessages,
			NativeEntries:            []providers.NativeEntry{providers.NativeEntryMessages},
			Chat:                     &matrixProvider{outcome: matrixCompatOutcome()},
			NativeAnthropic:          &matrixProvider{nativeAnthSSE: matrixAnthropicSSE},
			NativeAnthropicNonStream: &matrixProvider{nativeAnthRaw: json.RawMessage(`{}`)},
		}
		rec := runMatrixGateway(t, adapter, "/v1/messages", `{"model":"m","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		raw := rec.Body.String()
		if !strings.Contains(raw, `"text":"hi"`) || !strings.Contains(raw, "message_stop") {
			t.Fatalf("native anthropic stream=%s", raw)
		}
		if strings.Contains(raw, "chat.completion.chunk") {
			t.Fatalf("native anthropic stream was translated: %s", raw)
		}
	})

	t.Run("native responses stream and collect", func(t *testing.T) {
		sse := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"status\":\"in_progress\"}}\n\n" +
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"native\"}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"model\":\"m\",\"output\":[{\"type\":\"message\",\"id\":\"msg_1\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"native\"}]}],\"usage\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}}\n\n"
		adapter := providers.Adapter{
			ID: "workbuddy", UpstreamDialect: providers.DialectOpenAIResponses,
			NativeEntries:   []providers.NativeEntry{providers.NativeEntryResponses},
			Chat:            &matrixProvider{outcome: matrixCompatOutcome()},
			NativeResponses: &matrixProvider{nativeRespSSE: sse},
		}
		streamRec := runMatrixGateway(t, adapter, "/v1/responses", `{"model":"m","input":"hi","stream":true}`)
		if streamRec.Code != http.StatusOK {
			t.Fatalf("stream status=%d body=%s", streamRec.Code, streamRec.Body.String())
		}
		if !strings.Contains(streamRec.Body.String(), "response.completed") || !strings.Contains(streamRec.Body.String(), `"delta":"native"`) {
			t.Fatalf("native responses stream=%s", streamRec.Body.String())
		}
		nonStreamRec := runMatrixGateway(t, adapter, "/v1/responses", `{"model":"m","input":"hi","stream":false}`)
		if nonStreamRec.Code != http.StatusOK {
			t.Fatalf("non-stream status=%d body=%s", nonStreamRec.Code, nonStreamRec.Body.String())
		}
		if !strings.Contains(nonStreamRec.Body.String(), `"text":"native"`) || !strings.Contains(nonStreamRec.Body.String(), `"status":"completed"`) {
			t.Fatalf("native responses non-stream=%s", nonStreamRec.Body.String())
		}
	})
}

const matrixAnthropicSSE = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"m\",\"usage\":{\"input_tokens\":2}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

func TestGatewayProtocolMatrixMalformedAndUpstreamErrors(t *testing.T) {
	adapter := providers.Adapter{ID: "workbuddy", Chat: &matrixProvider{outcome: matrixCompatOutcome()}}

	malformed := []struct {
		name      string
		path      string
		body      string
		anthropic bool
	}{
		{"chat invalid json", "/v1/chat/completions", `{"model":"m",`, false},
		{"messages invalid json", "/v1/messages", `{"model":"m",`, true},
		{"responses invalid json", "/v1/responses", `{"model":"m",`, false},
		{"chat missing messages", "/v1/chat/completions", `{"model":"m"}`, false},
		{"messages bad role", "/v1/messages", `{"model":"m","max_tokens":10,"messages":[{"role":"employee","content":"x"}]}`, true},
		{"responses previous_response_id", "/v1/responses", `{"model":"m","input":"hi","previous_response_id":"resp_1"}`, false},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			rec := runMatrixGateway(t, adapter, tc.path, tc.body)
			want := http.StatusBadRequest
			if tc.name == "responses previous_response_id" {
				// The Responses state feature is now explicit: without an injected
				// response-state store the field is a typed capability error (501)
				// rather than a generic malformed-request rejection.
				want = http.StatusNotImplemented
			}
			if rec.Code != want {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("error body is not JSON: %s", rec.Body.String())
			}
			errObj, _ := body["error"].(map[string]any)
			if errObj == nil || errObj["message"] == "" {
				t.Fatalf("error envelope missing: %s", rec.Body.String())
			}
			if tc.anthropic && errObj["type"] != "invalid_request_error" {
				t.Fatalf("anthropic error type=%v body=%s", errObj["type"], rec.Body.String())
			}
		})
	}

	rateLimited := providers.Adapter{ID: "workbuddy", Chat: &matrixProvider{
		nonStreamErr: &providers.Error{Kind: accounts.KindRateLimit, Status: http.StatusTooManyRequests, Message: "rate limited"},
		streamErr:    &providers.Error{Kind: accounts.KindRateLimit, Status: http.StatusTooManyRequests, Message: "rate limited"},
	}}
	for _, tc := range []struct {
		name string
		path string
		body string
	}{
		{"chat error", "/v1/chat/completions", `{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`},
		{"messages error", "/v1/messages", `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`},
		{"responses error", "/v1/responses", `{"model":"m","input":"hi","stream":false}`},
		{"chat stream error", "/v1/chat/completions", `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`},
		{"messages stream error", "/v1/messages", `{"model":"m","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`},
		{"responses stream error", "/v1/responses", `{"model":"m","input":"hi","stream":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := runMatrixGateway(t, rateLimited, tc.path, tc.body)
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "rate limited") {
				t.Fatalf("error message lost: %s", rec.Body.String())
			}
		})
	}
}
