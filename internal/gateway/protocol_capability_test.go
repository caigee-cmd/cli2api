package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type memoryResponseStateStore struct {
	mu   sync.Mutex
	rows map[string][]byte
}

func newMemoryResponseStateStore() *memoryResponseStateStore {
	return &memoryResponseStateStore{rows: map[string][]byte{}}
}

func (s *memoryResponseStateStore) key(apiKeyID, sessionID, responseID string) string {
	return apiKeyID + "\x00" + sessionID + "\x00" + responseID
}

func (s *memoryResponseStateStore) LoadResponseState(_ context.Context, apiKeyID, sessionID, responseID string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.rows[s.key(apiKeyID, sessionID, responseID)]
	if !ok {
		return nil, false, nil
	}
	return append([]byte(nil), value...), true, nil
}

func (s *memoryResponseStateStore) SaveResponseState(_ context.Context, apiKeyID, sessionID, responseID string, payload []byte, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[s.key(apiKeyID, sessionID, responseID)] = append([]byte(nil), payload...)
	return nil
}

type capabilityChatProvider struct {
	mu       sync.Mutex
	messages []translate.ChatRequest
	content  string
	stream   string
}

func (p *capabilityChatProvider) ChatNonStream(_ context.Context, _ string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.messages = append(p.messages, req)
	content := p.content
	if content == "" {
		content = "ok"
	}
	return providers.ChatOutcome{Model: req.Model, Content: content, FinishReason: "stop", PromptTokens: 2, CompletionTokens: 1}, nil
}

func (p *capabilityChatProvider) ChatStream(_ context.Context, _ string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.messages = append(p.messages, req)
	body := p.stream
	if body == "" {
		body = "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"streamed\"}}]}\n\n" +
			"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n"
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}, providers.ResolvedChat{}, nil
}

func (p *capabilityChatProvider) last() translate.ChatRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.messages) == 0 {
		return translate.ChatRequest{}
	}
	return p.messages[len(p.messages)-1]
}

func newCapabilityChatHandler(t *testing.T, provider *capabilityChatProvider, states ResponseStateStore) *Handler {
	t.Helper()
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "acct-1", Provider: "testchat", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "testchat", Chat: provider})
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.NonStreamTimeout = 2 * time.Second
	ex.StreamFirstByte = 2 * time.Second
	ex.StreamIdle = 2 * time.Second
	crossPool := new(atomic.Bool)
	crossPool.Store(true)
	return &Handler{Executor: ex, Pool: pool, CrossProviderPool: crossPool, ResponseStates: states}
}

func responsesRequestWithKey(t *testing.T, body, keyID string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.Identity{Kind: auth.KindKey, KeyID: keyID}))
	return req
}

func responseIDFromBody(t *testing.T, body []byte) string {
	t.Helper()
	var payload struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.ID == "" {
		t.Fatalf("missing response id in %s", body)
	}
	return payload.ID
}

func TestResponsesPreviousResponseIDUsesEncryptedStoreBoundary(t *testing.T) {
	provider := &capabilityChatProvider{content: "first answer"}
	states := newMemoryResponseStateStore()
	h := newCapabilityChatHandler(t, provider, states)

	rec := httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, `{"model":"m","input":"first question","max_output_tokens":16}`, "key-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("first status=%d body=%s", rec.Code, rec.Body.String())
	}
	responseID := responseIDFromBody(t, rec.Body.Bytes())
	if len(states.rows) == 0 {
		t.Fatal("first response was not persisted")
	}

	rec = httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, `{"model":"m","input":"second question","previous_response_id":"`+responseID+`","max_output_tokens":16}`, "key-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("second status=%d body=%s", rec.Code, rec.Body.String())
	}
	last := provider.last()
	if len(last.Messages) == 0 || !strings.Contains(translate.ContentToString(last.Messages[0].Content), "first question") || !strings.Contains(translate.ContentToString(last.Messages[len(last.Messages)-1].Content), "second question") {
		t.Fatalf("merged messages=%+v", last.Messages)
	}
	if strings.Contains(strings.Join(translate.MessageRoles(last.Messages), ","), "system") {
		t.Fatalf("unexpected system message: %+v", last.Messages)
	}

	// Same response id under a different API key is isolated.
	rec = httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, `{"model":"m","input":"other","previous_response_id":"`+responseID+`","max_output_tokens":16}`, "key-b"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"invalid_previous_response_id"`) {
		t.Fatalf("isolated status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestResponsesConversationStatePersistsAndMerges(t *testing.T) {
	provider := &capabilityChatProvider{content: "conversation answer"}
	states := newMemoryResponseStateStore()
	h := newCapabilityChatHandler(t, provider, states)
	first := `{"model":"m","input":"hello","conversation":"conv-1","max_output_tokens":16}`
	rec := httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, first, "key-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("first status=%d body=%s", rec.Code, rec.Body.String())
	}
	second := `{"model":"m","input":"follow up","conversation":"conv-1","max_output_tokens":16}`
	rec = httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, second, "key-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("second status=%d body=%s", rec.Code, rec.Body.String())
	}
	last := provider.last()
	if len(last.Messages) < 3 || !strings.Contains(translate.ContentToString(last.Messages[0].Content), "hello") || !strings.Contains(translate.ContentToString(last.Messages[len(last.Messages)-1].Content), "follow up") {
		t.Fatalf("conversation messages=%+v", last.Messages)
	}
}

func TestResponsesStreamPersistsStateForFollowup(t *testing.T) {
	provider := &capabilityChatProvider{}
	states := newMemoryResponseStateStore()
	h := newCapabilityChatHandler(t, provider, states)
	rec := httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, `{"model":"m","input":"stream start","stream":true,"max_output_tokens":16}`, "key-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("stream status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "response.completed") {
		t.Fatalf("stream missing completion: %s", rec.Body.String())
	}
	var responseID string
	for _, row := range states.rows {
		payload, err := decodeResponseStatePayload(row)
		if err == nil && payload.ResponseID != "" && payload.ResponseID != responseConversationStateID {
			responseID = payload.ResponseID
			break
		}
	}
	if responseID == "" {
		t.Fatal("stream response state not persisted")
	}
	rec = httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, `{"model":"m","input":"followup","previous_response_id":"`+responseID+`","max_output_tokens":16}`, "key-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("followup status=%d body=%s", rec.Code, rec.Body.String())
	}
	last := provider.last()
	if len(last.Messages) != 3 ||
		translate.ContentToString(last.Messages[0].Content) != "stream start" ||
		last.Messages[1].Role != "assistant" || translate.ContentToString(last.Messages[1].Content) != "streamed" ||
		translate.ContentToString(last.Messages[2].Content) != "followup" {
		t.Fatalf("stream history not merged: %+v", last.Messages)
	}
}

type nativeResponsesTestProvider struct {
	mu            sync.Mutex
	body          []byte
	afterTerminal io.Reader
}

func (p *nativeResponsesTestProvider) ResponsesStream(_ context.Context, _ string, req *translate.NativeResponsesRequest, _ providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	p.mu.Lock()
	p.body = req.Body()
	p.mu.Unlock()
	fields := req.Fields()
	model, _ := jsonString(fields["model"])
	if model == "" {
		model = req.Model()
	}
	sse := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_native\",\"object\":\"response\",\"status\":\"in_progress\",\"model\":\"" + model + "\",\"output\":[]}}\n\n" +
		"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"id\":\"msg_1\",\"type\":\"message\",\"status\":\"in_progress\",\"role\":\"assistant\",\"content\":[]}}\n\n" +
		"event: response.content_part.added\ndata: {\"type\":\"response.content_part.added\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"part\":{\"type\":\"output_text\",\"text\":\"\",\"annotations\":[]}}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"native reply\"}\n\n" +
		"event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"id\":\"msg_1\",\"type\":\"message\",\"status\":\"completed\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"native reply\"}]}}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_native\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"" + model + "\",\"output\":[{\"id\":\"msg_1\",\"type\":\"message\",\"status\":\"completed\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"native reply\"}]}],\"usage\":{\"input_tokens\":2,\"output_tokens\":2,\"total_tokens\":4}}}\n\n"
	var body io.Reader = strings.NewReader(sse)
	if p.afterTerminal != nil {
		body = io.MultiReader(body, p.afterTerminal)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(body)}, providers.ResolvedChat{}, nil
}

func TestNativeResponsesStreamSavesHistoryAtTerminalEvent(t *testing.T) {
	provider := &nativeResponsesTestProvider{afterTerminal: iotest.ErrReader(errors.New("read after terminal"))}
	h := newNativeResponsesHandler(t, provider)
	states := newMemoryResponseStateStore()
	h.ResponseStates = states
	request := responsesRequestWithKey(t, `{"model":"m","input":"hello","stream":true,"conversation":"conv-1"}`, "key-a")
	rec := httptest.NewRecorder()
	h.HandleResponses(rec, request)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "event: response.completed") || strings.Contains(rec.Body.String(), "event: response.failed") {
		t.Fatalf("unexpected stream status %d body %s", rec.Code, rec.Body.String())
	}
	for _, id := range []string{"resp_native", responseConversationStateID} {
		data, found, err := states.LoadResponseState(t.Context(), "key-a", "conv-1", id)
		if err != nil || !found {
			t.Fatalf("state %s found=%v error=%v", id, found, err)
		}
		payload, err := decodeResponseStatePayload(data)
		if err != nil || len(payload.Items) != 2 || !strings.Contains(string(payload.Items[1]), "native reply") {
			t.Fatalf("state %s payload=%+v error=%v", id, payload, err)
		}
	}
	if h.Pool.AnyInFlight() {
		t.Fatal("native stream left its slot occupied")
	}
}

func jsonString(raw json.RawMessage) (string, bool) {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

func newNativeResponsesHandler(t *testing.T, provider *nativeResponsesTestProvider) *Handler {
	t.Helper()
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "acct-r", Provider: "testresponses", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "testresponses", NativeResponses: provider})
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.NonStreamTimeout = 2 * time.Second
	ex.StreamFirstByte = 2 * time.Second
	ex.StreamIdle = 2 * time.Second
	crossPool := new(atomic.Bool)
	crossPool.Store(true)
	return &Handler{Executor: ex, Pool: pool, CrossProviderPool: crossPool}
}

func TestAnthropicToResponsesBridgeUsesSingleHop(t *testing.T) {
	provider := &nativeResponsesTestProvider{}
	h := newNativeResponsesHandler(t, provider)
	body := `{"model":"m","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.HandleAnthropicMessages(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var message struct {
		Type    string `json:"type"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &message); err != nil {
		t.Fatal(err)
	}
	if message.Type != "message" || len(message.Content) != 1 || message.Content[0].Text != "native reply" {
		t.Fatalf("anthropic response=%s", rec.Body.String())
	}
	provider.mu.Lock()
	captured := append([]byte(nil), provider.body...)
	provider.mu.Unlock()
	if !strings.Contains(string(captured), `"max_output_tokens":16`) || !strings.Contains(string(captured), `"input"`) {
		t.Fatalf("converted Responses request=%s", captured)
	}
}

func TestResponsesToAnthropicBridgeUsesSingleHop(t *testing.T) {
	provider := &nativeAnthropicTestProvider{}
	h := newNativeAnthropicHandler(t, provider)
	body := `{"model":"m","input":"hello","max_output_tokens":16}`
	rec := httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, body, "key-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var response struct {
		Object string `json:"object"`
		Status string `json:"status"`
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Object != "response" || response.Status != "completed" || len(response.Output) != 1 || response.Output[0].Content[0].Text != "anthropic reply" {
		t.Fatalf("responses response=%s", rec.Body.String())
	}
	provider.mu.Lock()
	captured := append([]byte(nil), provider.raw...)
	provider.mu.Unlock()
	if !strings.Contains(string(captured), `"max_tokens":16`) || !strings.Contains(string(captured), `"messages"`) {
		t.Fatalf("converted Anthropic request=%s", captured)
	}
}

type nativeAnthropicTestProvider struct {
	mu  sync.Mutex
	raw []byte
}

func (p *nativeAnthropicTestProvider) MessagesNonStreamRaw(_ context.Context, _ string, raw json.RawMessage, _ translate.ChatRequest, _ providers.RequestOptions) (json.RawMessage, providers.ResolvedChat, error) {
	p.mu.Lock()
	p.raw = append([]byte(nil), raw...)
	p.mu.Unlock()
	return json.RawMessage(`{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"anthropic reply"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":2,"output_tokens":2}}`), providers.ResolvedChat{}, nil
}

func (p *nativeAnthropicTestProvider) MessagesStreamRaw(_ context.Context, _ string, raw json.RawMessage, _ translate.ChatRequest, _ providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	p.mu.Lock()
	p.raw = append([]byte(nil), raw...)
	p.mu.Unlock()
	sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"m\",\"content\":[],\"usage\":{\"input_tokens\":2}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"anthropic stream\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, providers.ResolvedChat{}, nil
}

func newNativeAnthropicHandler(t *testing.T, provider *nativeAnthropicTestProvider) *Handler {
	t.Helper()
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "acct-a", Provider: "testanthropic", Region: "global", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "testanthropic", NativeAnthropic: provider, NativeAnthropicNonStream: provider})
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.NonStreamTimeout = 2 * time.Second
	ex.StreamFirstByte = 2 * time.Second
	ex.StreamIdle = 2 * time.Second
	crossPool := new(atomic.Bool)
	crossPool.Store(true)
	return &Handler{Executor: ex, Pool: pool, CrossProviderPool: crossPool}
}

func TestResponsesPreviousResponseIDBridgesToAnthropicWithMaterializedHistory(t *testing.T) {
	provider := &nativeAnthropicTestProvider{}
	states := newMemoryResponseStateStore()
	h := newNativeAnthropicHandler(t, provider)
	h.ResponseStates = states

	rec := httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, `{"model":"m","input":"first question","max_output_tokens":16}`, "key-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("first status=%d body=%s", rec.Code, rec.Body.String())
	}
	responseID := responseIDFromBody(t, rec.Body.Bytes())
	if len(states.rows) == 0 {
		t.Fatal("first response was not persisted")
	}

	rec = httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, `{"model":"m","input":"second question","previous_response_id":"`+responseID+`","max_output_tokens":16}`, "key-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("second status=%d body=%s", rec.Code, rec.Body.String())
	}
	provider.mu.Lock()
	captured := string(provider.raw)
	provider.mu.Unlock()
	if !strings.Contains(captured, "first question") || !strings.Contains(captured, "second question") {
		t.Fatalf("materialized history not bridged to Anthropic: %s", captured)
	}
	if strings.Contains(captured, "previous_response_id") {
		t.Fatalf("gateway-owned state leaked upstream: %s", captured)
	}
}

type overLimitResponseStateStore struct {
	inner *memoryResponseStateStore
}

func (s *overLimitResponseStateStore) LoadResponseState(ctx context.Context, apiKeyID, sessionID, responseID string) ([]byte, bool, error) {
	return s.inner.LoadResponseState(ctx, apiKeyID, sessionID, responseID)
}

func (s *overLimitResponseStateStore) SaveResponseState(ctx context.Context, apiKeyID, sessionID, responseID string, payload []byte, ttl time.Duration) error {
	if int64(len(payload)) > 256 {
		return &chatHTTPError{Status: http.StatusRequestEntityTooLarge, Code: "response_state_too_large", Message: "response state exceeds size limit"}
	}
	return s.inner.SaveResponseState(ctx, apiKeyID, sessionID, responseID, payload, ttl)
}

func TestResponsesStateSaveFailureDoesNotReturnSuccess(t *testing.T) {
	provider := &capabilityChatProvider{content: strings.Repeat("state", 128)}
	inner := newMemoryResponseStateStore()
	states := &overLimitResponseStateStore{inner: inner}
	h := newCapabilityChatHandler(t, provider, states)
	rec := httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, `{"model":"m","input":"too large state","max_output_tokens":16}`, "key-a"))
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), `"code":"response_state_too_large"`) {
		t.Fatalf("status=%d body=%s, want state save failure", rec.Code, rec.Body.String())
	}
	if len(inner.rows) != 0 {
		t.Fatalf("partial state was stored despite save failure: %d rows", len(inner.rows))
	}
}

func TestResponsesStateSessionFallbackIsStableAndKeyScoped(t *testing.T) {
	reqA1 := responsesRequestWithKey(t, `{}`, "key-a")
	reqA2 := responsesRequestWithKey(t, `{}`, "key-a")
	reqB := responsesRequestWithKey(t, `{}`, "key-b")
	a1, fallbackA1 := responseStateSessionID(reqA1, nil, "key-a", "m")
	a2, fallbackA2 := responseStateSessionID(reqA2, nil, "key-a", "m")
	b1, fallbackB1 := responseStateSessionID(reqB, nil, "key-b", "m")
	if !fallbackA1 || !fallbackA2 || !fallbackB1 {
		t.Fatalf("fallback flags = %v/%v/%v", fallbackA1, fallbackA2, fallbackB1)
	}
	if a1 == "" || a1 != a2 || a1 == b1 {
		t.Fatalf("fallback session isolation = %q / %q / %q", a1, a2, b1)
	}
	reqA1.Header.Set("X-Session-Id", "session-x")
	reqB.Header.Set("X-Session-Id", "session-x")
	ha, _ := responseStateSessionID(reqA1, nil, "key-a", "m")
	hb, _ := responseStateSessionID(reqB, nil, "key-b", "m")
	if ha == "" || ha == hb {
		t.Fatalf("header session must still be key-scoped: %q / %q", ha, hb)
	}
}

func TestResponsesStateRejectsMergedInputOverLimit(t *testing.T) {
	provider := &capabilityChatProvider{}
	inner := newMemoryResponseStateStore()
	h := newCapabilityChatHandler(t, provider, inner)
	// Seed a known prior response just below the input ceiling without forcing
	// the first request itself over the capture limit.
	prefix := strings.Repeat("a", maxResponseStateInputBytes-1024)
	histPayload, err := json.Marshal(responseStatePayload{
		Version: responseStateVersion, ResponseID: "resp_seed", Model: "m",
		Items: []json.RawMessage{json.RawMessage(`"` + prefix + `"`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := responsesRequestWithKey(t, `{"model":"m","input":"seed","max_output_tokens":16}`, "key-a")
	seedSession, _ := responseStateSessionID(req, nil, "key-a", "m")
	if err := inner.SaveResponseState(context.Background(), "key-a", seedSession, "resp_seed", histPayload, time.Hour); err != nil {
		t.Fatal(err)
	}
	second := `{"model":"m","input":"` + strings.Repeat("b", maxResponseStateInputBytes/2) + `","previous_response_id":"resp_seed","max_output_tokens":16}`
	rec := httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, second, "key-a"))
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "response_state_too_large") {
		t.Fatalf("merged over-limit status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(provider.messages) != 0 {
		t.Fatalf("over-limit request reached upstream: %+v", provider.last().Messages)
	}
}

func TestResponsesStatelessInputUsesRequestLimit(t *testing.T) {
	provider := &capabilityChatProvider{}
	states := newMemoryResponseStateStore()
	h := newCapabilityChatHandler(t, provider, states)
	h.MaxRequestBodyBytes = 12 << 20
	input := strings.Repeat("x", maxResponseStateInputBytes+64)
	request := "{\"model\":\"m\",\"input\":\"" + input + "\",\"max_output_tokens\":16}"
	rec := httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, request, "key-a"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s, want accepted stateless input", rec.Code, rec.Body.String())
	}
	if got := translate.ContentToString(provider.last().Messages[0].Content); got != input {
		t.Fatalf("routed input length=%d, want %d", len(got), len(input))
	}
	if len(states.rows) != 0 {
		t.Fatal("over-budget history was written to response state")
	}
}

func TestResponsesStoreFalseSkipsLocalResponseState(t *testing.T) {
	provider := &capabilityChatProvider{}
	states := newMemoryResponseStateStore()
	h := newCapabilityChatHandler(t, provider, states)
	rec := httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, "{\"model\":\"m\",\"input\":\"hi\",\"store\":false}", "key-a"))
	if rec.Code != http.StatusOK || len(states.rows) != 0 {
		t.Fatalf("status=%d persisted states=%d, want a stateless response", rec.Code, len(states.rows))
	}
}

func TestResponsesRejectsPreviousResponseIDTogetherWithConversation(t *testing.T) {
	provider := &capabilityChatProvider{}
	states := newMemoryResponseStateStore()
	h := newCapabilityChatHandler(t, provider, states)
	rec := httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, `{"model":"m","input":"hi","previous_response_id":"resp_1","conversation":"conv_1"}`, "key-a"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("conflicting state selectors status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}
	if len(provider.messages) != 0 || len(states.rows) != 0 {
		t.Fatalf("conflicting request touched upstream or state: messages=%d rows=%d", len(provider.messages), len(states.rows))
	}
}

type failConversationStateStore struct {
	*memoryResponseStateStore
	savedIDs []string
}

func (s *failConversationStateStore) SaveResponseState(ctx context.Context, apiKeyID, sessionID, responseID string, payload []byte, ttl time.Duration) error {
	if responseID == responseConversationStateID {
		return errors.New("injected conversation write failure")
	}
	if err := s.memoryResponseStateStore.SaveResponseState(ctx, apiKeyID, sessionID, responseID, payload, ttl); err != nil {
		return err
	}
	s.savedIDs = append(s.savedIDs, responseID)
	return nil
}

func (s *failConversationStateStore) DeleteResponseState(_ context.Context, _, _ string, responseID string) error {
	for key := range s.rows {
		var stored responseStatePayload
		if json.Unmarshal(s.rows[key], &stored) == nil && stored.ResponseID == responseID {
			delete(s.rows, key)
		}
	}
	return nil
}

func TestResponsesConversationSecondRowFailureRollsBackFirstRow(t *testing.T) {
	provider := &capabilityChatProvider{content: "hello"}
	states := &failConversationStateStore{memoryResponseStateStore: newMemoryResponseStateStore()}
	h := newCapabilityChatHandler(t, provider, states)
	rec := httptest.NewRecorder()
	h.HandleResponses(rec, responsesRequestWithKey(t, `{"model":"m","input":"hi","conversation":"conv-rollback"}`, "key-a"))
	if rec.Code == http.StatusOK {
		t.Fatalf("partial state failure returned 200: %s", rec.Body.String())
	}
	if len(states.rows) != 0 {
		t.Fatalf("orphan response state survived compensation rollback: %d rows", len(states.rows))
	}
}

func TestAnthropicCapabilityErrorBodyIncludesStandardCodeAndField(t *testing.T) {
	h := newNativeResponsesHandler(t, &nativeResponsesTestProvider{})
	rec := httptest.NewRecorder()
	body := `{"model":"m","max_tokens":16,"thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"hi"}]}`
	h.HandleAnthropicMessages(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Error struct {
			Code  string `json:"code"`
			Field string `json:"field"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Error.Code != CapabilityUnsupportedCode || payload.Error.Field != "thinking" {
		t.Fatalf("anthropic capability error body = %+v (%s)", payload.Error, rec.Body.String())
	}
}

func TestAnthropicChatOnlyRouteRejectsLossySignedThinkingBlocks(t *testing.T) {
	provider := &capabilityChatProvider{}
	h := newCapabilityChatHandler(t, provider, nil)
	rec := httptest.NewRecorder()
	body := `{"model":"m","max_tokens":16,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"plan","signature":"sig-123"},{"type":"text","text":"prior"}]},{"role":"user","content":"next"}]}`
	h.HandleAnthropicMessages(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":"unsupported_capability"`) {
		t.Fatalf("signed thinking on chat-only route status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(provider.messages) != 0 {
		t.Fatal("lossy Anthropic request reached chat provider")
	}
}
