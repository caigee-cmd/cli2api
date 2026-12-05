package custom

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type fakeStore struct {
	format  string
	payload []byte
}

func (s *fakeStore) Get(_ context.Context, id string) (accounts.Account, error) {
	return accounts.Account{ID: id, Provider: ProviderID, ProviderRegion: RegionAPI}, nil
}

func (s *fakeStore) LoadCredentialPayload(_ context.Context, _ string) (string, []byte, error) {
	return s.format, s.payload, nil
}

func (s *fakeStore) SaveCredentialPayload(context.Context, string, string, []byte) error { return nil }

func (s *fakeStore) Observe(context.Context, string, string, string, string, string) error {
	return nil
}

func (s *fakeStore) GetSecret(context.Context, string) (string, bool, error) { return "", false, nil }

func newTestClient(credential Credential) (*Client, string, func()) {
	encoded, _ := credential.Encode()
	store := &fakeStore{format: CredentialFormat, payload: encoded}
	return NewClient(store), "acc", func() {}
}

func TestDecodeCredentialAliasesAndValidation(t *testing.T) {
	credential, err := DecodeCredential([]byte(`{"apiKey":"Bearer sk-x","apiBase":"https://api.example.com/v1","protocol":"auto"}`))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if credential.APIKey != "sk-x" || credential.BaseURL != "https://api.example.com/v1" || credential.Protocol != ProtocolAuto {
		t.Fatalf("unexpected credential: %+v", credential)
	}
	if _, err := DecodeCredential([]byte(`{"api_key":"k","base_url":"https://api.example.com/v1/chat/completions"}`)); err == nil {
		t.Fatal("a full request path must be rejected")
	}
	if _, err := DecodeCredential([]byte(`{"api_key":"k","base_url":"https://api.example.com","protocol":"grpc"}`)); err == nil {
		t.Fatal("an unknown protocol must be rejected")
	}
	if _, err := DecodeCredential([]byte(`{"api_key":"k"}`)); err == nil {
		t.Fatal("a missing base url must be rejected")
	}
	if err := ValidateCredential([]byte(`{"api_key":"k","base_url":"http://127.0.0.1:11434"}`)); err != nil {
		t.Fatalf("local http endpoint should be accepted: %v", err)
	}
}

func TestJoinEndpoint(t *testing.T) {
	cases := []struct{ base, endpoint, want string }{
		{"https://api.example.com", "/v1/chat/completions", "https://api.example.com/v1/chat/completions"},
		{"https://api.example.com/v1", "/v1/chat/completions", "https://api.example.com/v1/chat/completions"},
		{"https://api.example.com/v1/", "/v1/chat/completions", "https://api.example.com/v1/chat/completions"},
		{"https://api.example.com", "/v1/models", "https://api.example.com/v1/models"},
		{"https://api.example.com/v4", "/v1/chat/completions", "https://api.example.com/v4/chat/completions"},
		{"https://generativelanguage.example.com/v1beta", "/v1/models", "https://generativelanguage.example.com/v1beta/models"},
		{"https://api.example.com/v1", "/chat/completions", "https://api.example.com/v1/chat/completions"},
		{"https://api.example.com/v1/chat/completions", "/v1/chat/completions", "https://api.example.com/v1/chat/completions"},
		{"https://api.anthropic.com", "/v1/messages", "https://api.anthropic.com/v1/messages"},
		{"https://api.anthropic.com/v1", "/messages", "https://api.anthropic.com/v1/messages"},
	}
	for _, tc := range cases {
		if got := joinEndpoint(tc.base, tc.endpoint); got != tc.want {
			t.Errorf("joinEndpoint(%q, %q) = %q, want %q", tc.base, tc.endpoint, got, tc.want)
		}
	}
}

func TestResolveRoute(t *testing.T) {
	credential := Credential{BaseURL: "https://api.example.com", Protocol: ProtocolAuto}
	protocol, model, err := resolveRoute(credential, "custom/anthropic/claude-sonnet-4")
	if err != nil || protocol != translate.UpstreamAnthropic || model != "claude-sonnet-4" {
		t.Fatalf("auto prefix: %v %q %v", protocol, model, err)
	}
	protocol, model, err = resolveRoute(credential, "responses/gpt-5")
	if err != nil || protocol != translate.UpstreamResponses || model != "gpt-5" {
		t.Fatalf("responses prefix: %v %q %v", protocol, model, err)
	}
	protocol, model, err = resolveRoute(credential, "llama3.2")
	if err != nil || protocol != translate.UpstreamOpenAI || model != "llama3.2" {
		t.Fatalf("auto default: %v %q %v", protocol, model, err)
	}
	explicit := Credential{BaseURL: "https://api.example.com", Protocol: ProtocolOpenAI}
	_, model, _ = resolveRoute(explicit, "openai/gpt-4o")
	if model != "openai/gpt-4o" {
		t.Fatalf("explicit protocol must not strip a vendor prefix, got %q", model)
	}
}

func TestParseCatalogJSON(t *testing.T) {
	models, err := ParseCatalogJSON([]byte(`{"data":[{"id":"gpt-4o"},{"id":"claude-sonnet-4","display_name":"Claude"}]}`))
	if err != nil || len(models) != 2 {
		t.Fatalf("catalog: %v %v", models, err)
	}
	if models[1].DisplayName != "Claude" || !models[0].Capabilities.Tools {
		t.Fatalf("unexpected entry: %+v", models[1])
	}
	if _, err := ParseCatalogJSON([]byte(`[]`)); err == nil {
		t.Fatal("an empty bare array must fail")
	}
}

func chatRequest(model string) translate.ChatRequest {
	return translate.ChatRequest{
		Model:    model,
		Messages: []translate.ChatMessage{{Role: "system", Content: "be brief"}, {Role: "user", Content: "hi"}},
	}
}

func TestChatNonStreamOpenAI(t *testing.T) {
	const completion = `data: {"choices":[{"delta":{"role":"assistant","content":"Hello"},"finish_reason":null}]}` + "\n\n" +
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}` + "\n\n" +
		"data: [DONE]\n\n"
	var path, auth, body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, completion)
	}))
	defer server.Close()
	client, accountID, _ := newTestClient(Credential{APIKey: "sk-test", BaseURL: server.URL, Protocol: ProtocolOpenAI})
	outcome, err := client.ChatNonStream(context.Background(), accountID, chatRequest("gpt-4o"))
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	if path != "/v1/chat/completions" || auth != "Bearer sk-test" {
		t.Fatalf("unexpected request: %s %s", path, auth)
	}
	if !strings.Contains(body, `"model":"gpt-4o"`) || !strings.Contains(body, `"stream":true`) {
		t.Fatalf("unexpected body: %s", body)
	}
	if outcome.Content != "Hello" || outcome.PromptTokens != 3 || outcome.CompletionTokens != 2 || outcome.FinishReason != "stop" {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}
}

func TestChatNonStreamAnthropic(t *testing.T) {
	const stream = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"hmm\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello there\"}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	var path, apiKey, version, body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, apiKey, version = r.URL.Path, r.Header.Get("x-api-key"), r.Header.Get("anthropic-version")
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, stream)
	}))
	defer server.Close()
	client, accountID, _ := newTestClient(Credential{APIKey: "sk-ant", BaseURL: server.URL + "/v1", Protocol: ProtocolAnthropic})
	outcome, err := client.ChatNonStream(context.Background(), accountID, chatRequest("claude-sonnet-4"))
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	if path != "/v1/messages" || apiKey != "sk-ant" || version != anthropicVersion {
		t.Fatalf("unexpected request: %s %s %s", path, apiKey, version)
	}
	if !strings.Contains(body, `"system":"be brief"`) || !strings.Contains(body, `"max_tokens":8192`) {
		t.Fatalf("unexpected body: %s", body)
	}
	if outcome.Content != "Hello there" || outcome.Reasoning != "hmm" || outcome.PromptTokens != 10 || outcome.CompletionTokens != 5 {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}
}

func TestChatStreamAnthropicRelaysChatDeltas(t *testing.T) {
	const stream = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":4}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hi\"}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, stream)
	}))
	defer server.Close()
	client, accountID, _ := newTestClient(Credential{APIKey: "k", BaseURL: server.URL, Protocol: ProtocolAnthropic})
	resp, _, err := client.ChatStream(context.Background(), accountID, chatRequest("claude-sonnet-4"))
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	text := string(raw)
	if !strings.Contains(text, `"content":"Hi"`) || !strings.Contains(text, `"finish_reason":"stop"`) || !strings.Contains(text, "data: [DONE]") {
		t.Fatalf("unexpected relayed stream: %s", text)
	}
}

func TestChatNonStreamResponsesCollectsToolCalls(t *testing.T) {
	const stream = "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"id\":\"fc_1\",\"call_id\":\"call_1\",\"name\":\"lookup\",\"arguments\":\"\"}}\n\n" +
		"event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":0,\"item_id\":\"fc_1\",\"delta\":\"{\\\"q\\\":\\\"x\\\"}\"}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":7,\"output_tokens\":3},\"output\":[]}}\n\n"
	var path, body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, stream)
	}))
	defer server.Close()
	client, accountID, _ := newTestClient(Credential{APIKey: "k", BaseURL: server.URL + "/v1", Protocol: ProtocolResponses})
	outcome, err := client.ChatNonStream(context.Background(), accountID, chatRequest("gpt-5"))
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	if path != "/v1/responses" {
		t.Fatalf("unexpected path: %s", path)
	}
	if !strings.Contains(body, `"instructions":"be brief"`) || !strings.Contains(body, `"input_text"`) {
		t.Fatalf("unexpected body: %s", body)
	}
	if !strings.Contains(string(outcome.ToolCalls), "lookup") || outcome.FinishReason != "tool_calls" {
		t.Fatalf("unexpected outcome: %+v tools=%s", outcome, outcome.ToolCalls)
	}
	if outcome.PromptTokens != 7 || outcome.CompletionTokens != 3 {
		t.Fatalf("unexpected usage: %+v", outcome)
	}
}

func TestProbeManualCatalogWithoutModelsRoute(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer server.Close()
	client, accountID, _ := newTestClient(Credential{APIKey: "k", BaseURL: server.URL, Models: []string{"m1"}})
	health, err := client.Probe(context.Background(), accountID)
	if err != nil || !health.Ready {
		t.Fatalf("probe: %+v %v", health, err)
	}
	models, err := client.Models(context.Background(), accountID)
	if err != nil || len(models) != 1 || models[0].NativeModel != "m1" {
		t.Fatalf("manual catalog: %+v %v", models, err)
	}
}

func TestClassify(t *testing.T) {
	if got := Classify(401, "bad key"); got.Kind != accounts.KindAuth {
		t.Fatalf("401 kind: %+v", got)
	}
	if got := Classify(429, ""); got.Kind != accounts.KindRateLimit {
		t.Fatalf("429 kind: %+v", got)
	}
	if got := Classify(502, "bad gateway"); got.Kind != accounts.KindUnavailable {
		t.Fatalf("502 kind: %+v", got)
	}
	if got := Classify(400, "tool schema invalid"); got.Kind != accounts.KindInvalidRequest {
		t.Fatalf("400 kind: %+v", got)
	}
}

var _ providers.ModelCatalogProvider = (*Client)(nil)
