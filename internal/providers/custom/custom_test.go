package custom

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
	"golang.org/x/text/encoding/simplifiedchinese"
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
	if err := ValidateCredential([]byte(`{"api_key":"k","base_url":"http://192.168.1.10:8080"}`)); err != nil {
		t.Fatalf("LAN admin endpoint should be accepted: %v", err)
	}
	if err := ValidateCredential([]byte(`{"api_key":"k","base_url":"http://169.254.169.254/"}`)); err == nil {
		t.Fatal("cloud metadata link-local must be rejected")
	}
	if err := ValidateCredential([]byte(`{"api_key":"k","base_url":"http://metadata.google.internal/"}`)); err == nil {
		t.Fatal("cloud metadata hostname must be rejected")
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
	protocol, model, err = resolveRoute(credential, "custom/auto/anthropic/claude-sonnet-4")
	if err != nil || protocol != translate.UpstreamAnthropic || model != "claude-sonnet-4" {
		t.Fatalf("nested auto prefix: %v %q %v", protocol, model, err)
	}
	// The executor strips the registered custom/ pin first, leaving the auto token.
	protocol, model, err = resolveRoute(credential, "auto/anthropic/claude-sonnet-4")
	if err != nil || protocol != translate.UpstreamAnthropic || model != "claude-sonnet-4" {
		t.Fatalf("auto token after provider strip: %v %q %v", protocol, model, err)
	}
	protocol, model, err = resolveRoute(credential, "auto/gpt-4o")
	if err != nil || protocol != translate.UpstreamOpenAI || model != "gpt-4o" {
		t.Fatalf("auto token without a wire prefix: %v %q %v", protocol, model, err)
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

func TestParseCatalogJSONAcceptsGB18030ProviderEnvelope(t *testing.T) {
	const text = `{"code":"GROUP_CLOSED","message":"API Key 所属分组未到开启时间"}`
	encoded, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	_, err = ParseCatalogJSON(encoded)
	providerErr, ok := err.(*providers.Error)
	if !ok {
		t.Fatalf("error type = %T, want provider error", err)
	}
	if providerErr.Code != "GROUP_CLOSED" || providerErr.Message != "API Key 所属分组未到开启时间" {
		t.Fatalf("provider error = %+v", providerErr)
	}
	if got := Classify(http.StatusBadRequest, string(encoded)); got.Kind != accounts.KindUnavailable || got.Status != http.StatusServiceUnavailable {
		t.Fatalf("GB18030 GROUP_CLOSED must classify as unavailable, got %+v", got)
	}
}

func TestParseCatalogJSONSurfacesProviderErrorEnvelope(t *testing.T) {
	const body = `{"code":"GROUP_CLOSED","message":"API Key 所属分组未到开启时间"}`
	_, err := ParseCatalogJSON([]byte(body))
	providerErr, ok := err.(*providers.Error)
	if !ok {
		t.Fatalf("error type=%T, want *providers.Error: %v", err, err)
	}
	if providerErr.Kind != accounts.KindUnavailable || providerErr.Status != http.StatusServiceUnavailable {
		t.Fatalf("classified provider error = %+v", providerErr)
	}
	if providerErr.Code != "GROUP_CLOSED" || providerErr.Message != "API Key 所属分组未到开启时间" {
		t.Fatalf("provider error should expose the nested message without the JSON envelope: %+v", providerErr)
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
	if strings.Contains(body, `"stream_options"`) || strings.Contains(body, `"include_usage"`) {
		t.Fatalf("pass-through must not invent stream_options: %s", body)
	}
	if outcome.Content != "Hello" || outcome.PromptTokens != 3 || outcome.CompletionTokens != 2 || outcome.FinishReason != "stop" {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}
}

func TestChatNonStreamOpenAIPreservesRefusal(t *testing.T) {
	const refusal = "I cannot help with that request."
	for _, test := range []struct {
		name, contentType, payload string
	}{
		{
			name: "stream", contentType: "text/event-stream",
			payload: `data: {"choices":[{"delta":{"refusal":"I cannot help "},"finish_reason":null}]}` + "\n\n" +
				`data: {"choices":[{"delta":{"refusal":"with that request."},"finish_reason":"content_filter"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}` + "\n\n" +
				"data: [DONE]\n\n",
		},
		{
			name: "JSON fallback", contentType: "application/json",
			payload: `{"choices":[{"message":{"role":"assistant","content":null,"refusal":"` + refusal + `"},"finish_reason":"content_filter"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", test.contentType)
				_, _ = io.WriteString(w, test.payload)
			}))
			defer server.Close()
			client, accountID, _ := newTestClient(Credential{APIKey: "sk-test", BaseURL: server.URL, Protocol: ProtocolOpenAI})
			outcome, err := client.ChatNonStream(t.Context(), accountID, chatRequest("gpt-4o"))
			if err != nil {
				t.Fatal(err)
			}
			if outcome.Refusal != refusal || outcome.Content != "" || outcome.FinishReason != "content_filter" {
				t.Fatalf("unexpected outcome: %+v", outcome)
			}
			if outcome.PromptTokens != 3 || outcome.CompletionTokens != 2 || outcome.UsageSource != "upstream" {
				t.Fatalf("unexpected usage: %+v", outcome)
			}
		})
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
	// Pass-through: message_stop with no stop_reason must not invent finish_reason:"stop".
	if !strings.Contains(text, `"content":"Hi"`) || strings.Contains(text, `"finish_reason":"stop"`) || !strings.Contains(text, "data: [DONE]") {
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

func TestChatNonStreamFallsBackToSingleManualModel(t *testing.T) {
	const completion = "data: {\"choices\":[{\"delta\":{\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, completion)
	}))
	defer server.Close()
	client, accountID, _ := newTestClient(Credential{APIKey: "k", BaseURL: server.URL, Models: []string{"only-one"}, Protocol: ProtocolOpenAI})
	if _, err := client.ChatNonStream(context.Background(), accountID, chatRequest("")); err != nil {
		t.Fatalf("chat: %v", err)
	}
	if !strings.Contains(body, `"model":"only-one"`) {
		t.Fatalf("a single manual model must fill a missing request model: %s", body)
	}
}

func TestProbeManualCatalogWithoutModelsRoute(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusUnauthorized, http.StatusForbidden} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
		}))
		client, accountID, _ := newTestClient(Credential{APIKey: "k", BaseURL: server.URL, Models: []string{"m1"}})
		health, err := client.Probe(context.Background(), accountID)
		server.Close()
		if err != nil || !health.Ready {
			t.Fatalf("a %d on /models must not fail a manual-catalog account: %+v %v", status, health, err)
		}
	}
}

func TestCatalogUsesAnthropicAuthHeaders(t *testing.T) {
	var apiKey, version string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		apiKey, version = r.Header.Get("x-api-key"), r.Header.Get("anthropic-version")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"id":"claude-sonnet-4"}]}`)
	}))
	defer server.Close()
	client, accountID, _ := newTestClient(Credential{APIKey: "sk-ant", BaseURL: server.URL + "/v1", Protocol: ProtocolAnthropic})
	models, err := client.Models(context.Background(), accountID)
	if err != nil || len(models) != 1 {
		t.Fatalf("catalog: %+v %v", models, err)
	}
	if apiKey != "sk-ant" || version != anthropicVersion {
		t.Fatalf("unexpected auth headers: key=%q version=%q", apiKey, version)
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
	if got := Classify(400, "insufficient max_tokens for this prompt"); got.Kind != accounts.KindInvalidRequest {
		t.Fatalf("a 400 about max_tokens is the request, not the balance: %+v", got)
	}
	if got := Classify(400, "authentication header format is invalid"); got.Kind != accounts.KindInvalidRequest {
		t.Fatalf("a 400 about header format is the request, not the credential: %+v", got)
	}
	if got := Classify(403, "quota exceeded"); got.Kind != accounts.KindQuota {
		t.Fatalf("403 with a quota body: %+v", got)
	}
	if got := Classify(http.StatusBadRequest, `{"code":"GROUP_CLOSED","message":"API key group is not open yet"}`); got.Kind != accounts.KindUnavailable || got.Status != http.StatusServiceUnavailable {
		t.Fatalf("GROUP_CLOSED must be retryable provider unavailability: %+v", got)
	}
	if got := Classify(502, "账户余额不足"); got.Kind != accounts.KindQuota {
		t.Fatalf("a 5xx relayed as an empty balance: %+v", got)
	}
}

func TestChatStreamFirstByteTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	client, accountID, _ := newTestClient(Credential{APIKey: "k", BaseURL: server.URL, Protocol: ProtocolOpenAI})
	client.firstByteTimeout = 50 * time.Millisecond
	_, _, err := client.ChatStream(context.Background(), accountID, chatRequest("gpt-4o"))
	if !errors.Is(err, providers.ErrFirstByteTimeout) {
		t.Fatalf("want first-byte timeout, got %v", err)
	}
}

func TestChatStreamIdleBodyTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hi\"}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		time.Sleep(200 * time.Millisecond)
	}))
	defer server.Close()
	client, accountID, _ := newTestClient(Credential{APIKey: "k", BaseURL: server.URL, Protocol: ProtocolOpenAI})
	client.streamIdleTimeout = 50 * time.Millisecond
	resp, _, err := client.ChatStream(context.Background(), accountID, chatRequest("gpt-4o"))
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer resp.Body.Close()
	if _, err := io.ReadAll(resp.Body); !errors.Is(err, providers.ErrFirstByteTimeout) {
		t.Fatalf("want idle timeout, got %v", err)
	}
}

func TestChatNonStreamTotalTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		time.Sleep(200 * time.Millisecond)
	}))
	defer server.Close()
	client, accountID, _ := newTestClient(Credential{APIKey: "k", BaseURL: server.URL, Protocol: ProtocolOpenAI})
	client.nonStreamTimeout = 50 * time.Millisecond
	client.streamIdleTimeout = 90 * time.Second
	_, err := client.ChatNonStream(context.Background(), accountID, chatRequest("gpt-4o"))
	if !errors.Is(err, providers.ErrNonStreamTimeout) {
		t.Fatalf("want non-stream timeout, got %v", err)
	}
}

func TestMessagesNonStreamRawReturnsAnthropicJSON(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":3}}`)
	}))
	defer server.Close()
	client, accountID, _ := newTestClient(Credential{APIKey: "k", BaseURL: server.URL, Protocol: ProtocolAnthropic})
	raw := []byte(`{"model":"client-model","stream":false,"metadata":{"trace":"keep-me"},"messages":[{"role":"user","content":"hi"}]}`)
	body, _, err := client.MessagesNonStreamRaw(context.Background(), accountID, raw, translate.ChatRequest{Model: "client-model", Protocol: "anthropic_messages"}, providers.RequestOptions{Model: "upstream-model"})
	if err != nil {
		t.Fatalf("native messages non-stream: %v", err)
	}
	if got["model"] != "upstream-model" || got["stream"] != false {
		t.Fatalf("model/stream not rewritten: %+v", got)
	}
	if _, ok := got["metadata"].(map[string]any); !ok {
		t.Fatalf("unknown top-level field dropped: %+v", got)
	}
	var message map[string]any
	if err := json.Unmarshal(body, &message); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if message["type"] != "message" || message["id"] != "msg_1" {
		t.Fatalf("response changed: %+v", message)
	}
}

func TestMessagesStreamRawPreservesAnthropicBody(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("path = %s", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\"}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer server.Close()
	client, accountID, _ := newTestClient(Credential{APIKey: "k", BaseURL: server.URL, Protocol: ProtocolAnthropic})
	raw := []byte(`{
		"model":"client-model",
		"stream":false,
		"metadata":{"trace":"keep-me"},
		"system":[{"type":"text","text":"rules","cache_control":{"type":"ephemeral"}}],
		"tools":[{"name":"foo.bar","description":"x","input_schema":{"type":"object"}}],
		"messages":[
			{"role":"user","content":"go"},
			{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"foo.bar","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"done"}]}
		]
	}`)
	resp, _, err := client.MessagesStreamRaw(context.Background(), accountID, raw, translate.ChatRequest{Model: "client-model", Protocol: "anthropic_messages"}, providers.RequestOptions{Model: "upstream-model"})
	if err != nil {
		t.Fatalf("native messages stream: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
	if got["model"] != "upstream-model" || got["stream"] != true {
		t.Fatalf("model/stream not rewritten: %+v", got)
	}
	if _, ok := got["metadata"].(map[string]any); !ok {
		t.Fatalf("unknown top-level field dropped: %+v", got)
	}
	tools, _ := got["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools changed: %+v", tools)
	}
	tool, _ := tools[0].(map[string]any)
	if tool["name"] != "foo_bar" {
		t.Fatalf("tool name not sanitized: %+v", tool)
	}
	messages, _ := got["messages"].([]any)
	message, _ := messages[1].(map[string]any)
	parts, _ := message["content"].([]any)
	part, _ := parts[0].(map[string]any)
	if part["name"] != "foo_bar" {
		t.Fatalf("historical tool_use name not sanitized: %+v", part)
	}
	if system, ok := got["system"].([]any); !ok || len(system) != 1 {
		t.Fatalf("system cache_control dropped: %+v", got["system"])
	}
}

func TestChatStreamRawPreservesOpenAIBody(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	client, accountID, _ := newTestClient(Credential{APIKey: "k", BaseURL: server.URL, Protocol: ProtocolOpenAI})
	raw := []byte(`{
		"model":"client-model",
		"stream":false,
		"stream_options":{"include_usage":true},
		"metadata":{"trace":"keep-me"},
		"messages":[
			{"role":"developer","content":"rules"},
			{"role":"user","content":[{"type":"text","text":"hi"},{"type":"custom_part","value":{"a":1}}]}
		]
	}`)
	resp, _, err := client.ChatStreamRaw(context.Background(), accountID, raw, chatRequest("client-model"), providers.RequestOptions{Model: "upstream-model"})
	if err != nil {
		t.Fatalf("native stream: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
	if got["model"] != "upstream-model" || got["stream"] != true {
		t.Fatalf("model/stream not rewritten: %+v", got)
	}
	if _, ok := got["metadata"].(map[string]any); !ok {
		t.Fatalf("unknown top-level field dropped: %+v", got)
	}
	if opts, ok := got["stream_options"].(map[string]any); !ok || opts["include_usage"] != true {
		t.Fatalf("stream_options dropped: %+v", got)
	}
	messages, _ := got["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("messages changed: %+v", messages)
	}
	first, _ := messages[0].(map[string]any)
	if first["role"] != "system" {
		t.Fatalf("developer role not normalized: %+v", first)
	}
	second, _ := messages[1].(map[string]any)
	parts, _ := second["content"].([]any)
	if len(parts) != 2 {
		t.Fatalf("unknown content part dropped: %+v", second)
	}
}

func TestBuildNativeResponsesBodyKeepsCallerSystem(t *testing.T) {
	req, err := translate.ParseNativeResponses([]byte(`{
		"model":"client",
		"instructions":"keep?",
		"input":[
			{"type":"message","role":"system","content":[{"type":"input_text","text":"sys"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}
		],
		"stream":false
	}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	body, err := buildNativeResponsesBody(req, "upstream")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["model"] != "upstream" || got["stream"] != true {
		t.Fatalf("rewrites = %#v", got)
	}
	if got["instructions"] != "keep?" {
		t.Fatalf("caller instructions must pass through: %#v", got["instructions"])
	}
	input, _ := got["input"].([]any)
	if len(input) != 2 {
		t.Fatalf("system input must pass through: %#v", input)
	}
}

func TestChatStreamRawOmitsNullAndGatewayOnly(t *testing.T) {
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	client, accountID, _ := newTestClient(Credential{APIKey: "k", BaseURL: server.URL, Protocol: ProtocolOpenAI})
	raw := []byte(`{
		"model":"client-model",
		"temperature":null,
		"is_reasoning":false,
		"max_input_tokens":128000,
		"messages":[
			{"role":"system","content":"rules"},
			{"role":"user","content":"hi"}
		]
	}`)
	resp, _, err := client.ChatStreamRaw(context.Background(), accountID, raw, chatRequest("client-model"), providers.RequestOptions{
		Model: "upstream-model",
	})
	if err != nil {
		t.Fatalf("native stream: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
	for _, key := range []string{"temperature", "is_reasoning", "max_input_tokens"} {
		if _, ok := got[key]; ok {
			t.Fatalf("pass-through must omit %s: %#v", key, got)
		}
	}
	messages, _ := got["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("harness system must pass through: %#v", messages)
	}
}

var _ providers.ModelCatalogProvider = (*Client)(nil)

func TestValidateUsageURL(t *testing.T) {
	cases := []struct {
		url     string
		wantErr bool
	}{
		{"https://api.example.com/user/balance", false},
		{"http://localhost:3000/api/user/self", false},
		{"http://127.0.0.1:3000/api/status", false},
		{"http://[::1]:3000/api/status", false},
		{"http://api.example.com/user/balance", true},
		{"ftp://api.example.com/balance", true},
		{"https://user:pass@api.example.com/balance", true},
		{"", true},
	}
	for _, tc := range cases {
		err := validateUsageURL(tc.url)
		if (err != nil) != tc.wantErr {
			t.Fatalf("validateUsageURL(%q) error = %v, wantErr %v", tc.url, err, tc.wantErr)
		}
	}
}

func TestCollectChatSSEOmitsInventedFinishReason(t *testing.T) {
	raw := strings.NewReader(
		`data: {"choices":[{"delta":{"content":"Hi"}}]}` + "\n\n" +
			"data: [DONE]\n\n",
	)
	outcome, err := collectChatSSE(raw, "m")
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if outcome.Content != "Hi" {
		t.Fatalf("content=%q", outcome.Content)
	}
	if outcome.FinishReason != "" {
		t.Fatalf("pass-through must not invent finish_reason: %q", outcome.FinishReason)
	}
	// Pass-through: omit invented usage.source when upstream sent no usage.
	if outcome.UsageSource != "" || outcome.PromptTokens != 0 || outcome.CompletionTokens != 0 {
		t.Fatalf("must not invent usage: source=%q tokens=%d/%d", outcome.UsageSource, outcome.PromptTokens, outcome.CompletionTokens)
	}
}

func TestChatContentDeltaPayloadGate(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    bool
	}{
		{"content only", `{"choices":[{"delta":{"content":"hi"}}]}`, true},
		{"reasoning only", `{"choices":[{"delta":{"reasoning_content":"think"}}]}`, true},
		{"null finish", `{"choices":[{"delta":{"content":"hi"},"finish_reason":null}]}`, true},
		{"finish stop", `{"choices":[{"delta":{},"finish_reason":"stop"}]}`, false},
		{"usage", `{"choices":[{"delta":{}}],"usage":{"prompt_tokens":1}}`, false},
		{"tool_calls", `{"choices":[{"delta":{"tool_calls":[{"index":0}]}}]}`, false},
		{"error", `{"error":{"message":"boom"}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := chatContentDeltaPayload(tc.payload); got != tc.want {
				t.Fatalf("chatContentDeltaPayload=%v want %v", got, tc.want)
			}
		})
	}
	content, reasoning, refusal, ok := chatPlainContentDelta(`{"choices":[{"delta":{"content":"hi","reasoning_content":"r","refusal":"unable"}}]}`)
	if !ok || content != "hi" || reasoning != "r" || refusal != "unable" {
		t.Fatalf("chatPlainContentDelta content=%q reasoning=%q refusal=%q ok=%v", content, reasoning, refusal, ok)
	}
	outcome, err := collectChatSSE(strings.NewReader(strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"hi"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`,
		`data: [DONE]`,
		"",
	}, "\n")), "m")
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Content != "hi" || outcome.FinishReason != "stop" || outcome.PromptTokens != 2 || outcome.UsageSource != "upstream" {
		t.Fatalf("collectChatSSE via gate: %+v", outcome)
	}
}

func TestCollectChatSSELabelsPresentUsage(t *testing.T) {
	raw := strings.NewReader(
		`data: {"choices":[{"delta":{"content":"Hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}` + "\n\n" +
			"data: [DONE]\n\n",
	)
	outcome, err := collectChatSSE(raw, "m")
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if outcome.UsageSource != "upstream" || outcome.PromptTokens != 3 || outcome.CompletionTokens != 2 {
		t.Fatalf("present usage must label source: %+v", outcome)
	}
}

func TestJSONCompletionToSSEOmitsInventedFinishReason(t *testing.T) {
	sse, err := jsonCompletionToSSE([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`), "m")
	if err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	text := string(sse)
	if !strings.Contains(text, `"content":"ok"`) || !strings.Contains(text, "data: [DONE]") {
		t.Fatalf("unexpected rewrite: %s", text)
	}
	if strings.Contains(text, `"finish_reason"`) {
		t.Fatalf("pass-through must omit invented finish_reason: %s", text)
	}
}

// A custom relay that publishes limits must have them advertised, so a client
// sizes its context from declared data instead of assuming a huge window.
func TestParseCatalogReadsDeclaredLimits(t *testing.T) {
	raw := []byte(`{"data":[
		{"id":"m-context-window","context_window":200000,"max_input_tokens":150000,"max_output_tokens":32000},
		{"id":"m-context-length","context_length":128000,"max_tokens":8192},
		{"id":"m-plain","object":"model"}
	]}`)
	models, err := ParseCatalogJSON(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	byID := map[string]providers.ModelInfo{}
	for _, model := range models {
		byID[model.NativeModel] = model
	}

	first := byID["m-context-window"].Capabilities
	if first.ContextWindow != 200000 || first.PromptMaxTokens != 150000 || first.MaxOutput != 32000 {
		t.Fatalf("context_window spelling = %+v", first)
	}
	second := byID["m-context-length"].Capabilities
	if second.ContextWindow != 128000 || second.MaxOutput != 8192 {
		t.Fatalf("context_length spelling = %+v", second)
	}

	// An endpoint that declares nothing must stay undeclared rather than get a
	// guessed window.
	plain := byID["m-plain"].Capabilities
	if plain.ContextWindow != 0 || plain.MaxOutput != 0 || plain.PromptMaxTokens != 0 {
		t.Fatalf("undeclared limits must stay zero, got %+v", plain)
	}
	if !plain.Tools || !plain.Images {
		t.Fatalf("generic endpoint capabilities must survive: %+v", plain)
	}
}

// A non-positive or malformed declared limit must not become a capability.
func TestParseCatalogIgnoresNonPositiveLimits(t *testing.T) {
	raw := []byte(`{"data":[{"id":"m","context_window":0,"max_output_tokens":-5,"max_input_tokens":0}]}`)
	models, err := ParseCatalogJSON(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	caps := models[0].Capabilities
	if caps.ContextWindow != 0 || caps.MaxOutput != 0 || caps.PromptMaxTokens != 0 {
		t.Fatalf("non-positive limits must be dropped, got %+v", caps)
	}
}
