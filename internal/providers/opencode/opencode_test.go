package opencode

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type fakeStore struct {
	account accounts.Account
	payload []byte
}

func (f fakeStore) Get(context.Context, string) (accounts.Account, error) { return f.account, nil }
func (f fakeStore) LoadCredentialPayload(context.Context, string) (string, []byte, error) {
	return CredentialFormat, f.payload, nil
}
func (f fakeStore) SaveCredentialPayload(context.Context, string, string, []byte) error { return nil }
func (f fakeStore) Observe(context.Context, string, string, string, string, string) error {
	return nil
}

func TestRouteProtocol(t *testing.T) {
	cases := []struct {
		region string
		model  string
		want   string
	}{
		{RegionGo, "glm-5.3", protoChat},
		{RegionGo, "opencode/glm-5.3", protoChat},
		{RegionGo, "gpt-5.6-luna", protoResponses},
		{RegionGo, "grok-4.7", protoResponses},
		{RegionGo, "muse-spark-1.3-contributor", protoResponses},
		{RegionGo, "minimax-m3", protoAnthropic},
		{RegionGo, "qwen3.6-plus", protoAnthropic},
		{RegionGo, "qwen3.8-max", protoAnthropic},
		{RegionGo, "claude-sonnet-4.5", protoChat},
		{RegionZen, "qwen3.8-max", protoChat},
		{RegionZen, "qwen3.6-plus", protoAnthropic},
		{RegionZen, "claude-opus-4.5", protoAnthropic},
		{RegionZen, "deepseek-v4-flash", protoChat},
	}
	for _, tc := range cases {
		got, err := routeProtocol(tc.region, tc.model)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.region, tc.model, err)
		}
		if got != tc.want {
			t.Fatalf("%s %s: got %s want %s", tc.region, tc.model, got, tc.want)
		}
	}
	if _, err := routeProtocol(RegionGo, "gemini-2.5-pro"); err == nil {
		t.Fatal("gemini must be refused")
	}
	if _, err := routeProtocol(RegionZen, "jev-alpha"); err == nil {
		t.Fatal("system one models must be refused")
	}
}

func TestCredentialRoundTrip(t *testing.T) {
	cred, err := DecodeCredential([]byte(`{"apiKey":" Bearer sk-test ","baseUrl":"https://opencode.ai/zen/go/v1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if cred.APIKey != "sk-test" || cred.BaseURL != "https://opencode.ai/zen/go/v1" {
		t.Fatalf("decoded %+v", cred)
	}
	if err := ValidateCredential([]byte(`{"token":"sk-test"}`)); err != nil {
		t.Fatal(err)
	}
	if err := ValidateCredential([]byte(`{"api_key":"sk-test","base_url":"http://127.0.0.1"}`)); err == nil {
		t.Fatal("http base must be rejected")
	}
}

func TestParseCatalogDropsUnsupported(t *testing.T) {
	raw := []byte(`{"data":[{"id":"glm-5.3","context_window":128000},{"id":"gemini-2.5-pro"},{"id":"deepseek-v4-flash-vision-exp"}]}`)
	models, err := ParseCatalogJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 {
		t.Fatalf("models=%d", len(models))
	}
	if !models[1].Capabilities.Images || models[0].Capabilities.Images {
		t.Fatalf("image flags: %+v %+v", models[0].Capabilities, models[1].Capabilities)
	}
	if models[0].Capabilities.ContextWindow != 128000 {
		t.Fatalf("context=%d", models[0].Capabilities.ContextWindow)
	}
}

func TestParseUsageWindows(t *testing.T) {
	raw := []byte(`{"usage":{"rolling":{"percent":80,"resetsAt":"2026-12-02T00:00:00Z","status":"ok"},"weekly":{"percent":10,"status":"exceeded"}}}`)
	info, err := parseUsage(raw, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if info == nil || info.ProviderID != ProviderID || info.Percentage != 80 || !info.Exceeded {
		t.Fatalf("info=%+v", info)
	}
	if len(info.Windows) != 2 || info.Windows[0].ID != "fiveHour" || info.Windows[0].Percentage != 80 || info.Windows[0].ResetAt == "" {
		t.Fatalf("windows=%+v", info.Windows)
	}
	if info.Windows[1].ID != "weekly" || !info.Windows[1].Exceeded {
		t.Fatalf("windows=%+v", info.Windows)
	}
}

func TestPayloads(t *testing.T) {
	req := translate.ChatRequest{
		Model:    "opencode/qwen3.6-plus",
		Messages: []translate.ChatMessage{{Role: "developer", Content: "rules"}, {Role: "user", Content: "hi"}},
		Tools:    json.RawMessage(`[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}]`),
	}
	anthropic, err := buildPayload(protoAnthropic, req, "qwen3.6-plus")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(anthropic), `"system":"rules"`) || !strings.Contains(string(anthropic), `"name":"read"`) {
		t.Fatalf("anthropic body %s", anthropic)
	}
	responses, err := buildPayload(protoResponses, translate.ChatRequest{
		Model:           "gpt-5.6-luna",
		Messages:        []translate.ChatMessage{{Role: "user", Content: "hi"}},
		ReasoningEffort: json.RawMessage(`"high"`),
		MaxTokens:       json.RawMessage(`128`),
	}, "gpt-5.6-luna")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(responses), `"max_output_tokens":128`) || !strings.Contains(string(responses), `"effort":"high"`) {
		t.Fatalf("responses body %s", responses)
	}
	chat, err := buildChatBody(translate.ChatRequest{
		Model:           "glm-5.3",
		Messages:        []translate.ChatMessage{{Role: "user", Content: "hi"}},
		ReasoningEffort: json.RawMessage(`"none"`),
		EnableThinking:  boolPtr(true),
	}, "glm-5.3")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(chat), "reasoning_effort") || strings.Contains(string(chat), "enable_thinking") {
		t.Fatalf("chat body kept gateway fields: %s", chat)
	}
}

func boolPtr(v bool) *bool { return &v }

func TestChatRoutesAndTranslates(t *testing.T) {
	previous := acceptChatBase
	acceptChatBase = func(parsed *url.URL) bool { return parsed != nil && parsed.Host != "" }
	t.Cleanup(func() { acceptChatBase = previous })

	var gotPath, gotUA, gotSession, gotVersion, gotKey string
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotUA = r.Header.Get("User-Agent")
		gotSession = r.Header.Get(headerSession)
		gotVersion = r.Header.Get(headerAnthropicVersion)
		gotKey = r.Header.Get(headerAPIKey)
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(r.URL.Path, "/messages") {
			_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n")
			_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	payload, _ := json.Marshal(Credential{APIKey: "sk-test", BaseURL: server.URL + "/v1"})
	client := NewClient(fakeStore{
		account: accounts.Account{ID: "acc", Provider: ProviderID, ProviderRegion: RegionGo},
		payload: payload,
	})
	outcome, err := client.ChatNonStream(context.Background(), "acc", translate.ChatRequest{
		Model:    "glm-5.3",
		Messages: []translate.ChatMessage{{Role: "user", Content: "ping"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/chat/completions" || outcome.Content != "ok" {
		t.Fatalf("path=%s outcome=%+v", gotPath, outcome)
	}
	if !strings.HasPrefix(gotUA, "opencode/") || gotSession == "" {
		t.Fatalf("ua=%q session=%q", gotUA, gotSession)
	}
	if strings.Contains(string(gotBody), `"model":"opencode/`) {
		t.Fatalf("body %s", gotBody)
	}

	client.store = fakeStore{
		account: accounts.Account{ID: "acc", Provider: ProviderID, ProviderRegion: RegionGo},
		payload: payload,
	}
	resp, _, err := client.ChatStream(context.Background(), "acc", translate.ChatRequest{
		Model:    "minimax-m3",
		Messages: []translate.ChatMessage{{Role: "user", Content: "ping"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if gotPath != "/v1/messages" || gotVersion != anthropicVersion || gotKey != "sk-test" {
		t.Fatalf("path=%s version=%s key=%s", gotPath, gotVersion, gotKey)
	}
	if !strings.Contains(string(body), `"content":"hi"`) || !strings.Contains(string(body), "data: [DONE]") {
		t.Fatalf("translated %s", body)
	}
}

func TestBasesMatchRegistry(t *testing.T) {
	descriptor, ok := providers.Get(ProviderID)
	if !ok {
		t.Fatal("opencode descriptor missing")
	}
	goRegion, ok := descriptor.Region(RegionGo)
	if !ok || goRegion.ChatBase != GoBaseURL {
		t.Fatalf("go region %+v", goRegion)
	}
	zenRegion, ok := descriptor.Region(RegionZen)
	if !ok || zenRegion.ChatBase != ZenBaseURL {
		t.Fatalf("zen region %+v", zenRegion)
	}
	if descriptor.DefaultRegion != RegionGo || !descriptor.SupportsCredentialFormat(CredentialFormat) {
		t.Fatalf("descriptor %+v", descriptor)
	}
	if descriptor.Capabilities.BrowserLogin || !descriptor.Capabilities.PATLogin {
		t.Fatal("opencode auth must be a pasted key")
	}
}

func TestResponsesStream(t *testing.T) {
	var buf strings.Builder
	src := strings.NewReader("data: {\"type\":\"response.output_text.delta\",\"delta\":\"yo\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n")
	if err := translateStream(&buf, src, protoResponses, "gpt-5.6-luna"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"content":"yo"`) || !strings.Contains(buf.String(), `"prompt_tokens":3`) {
		t.Fatalf("stream %s", buf.String())
	}
	if !strings.Contains(buf.String(), `"finish_reason":"stop"`) || strings.Contains(buf.String(), `"finish_reason":"tool_calls"`) {
		t.Fatalf("text finish %s", buf.String())
	}
}

func TestToolCallRoundTrip(t *testing.T) {
	parallel := strings.Join([]string{
		`data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_read","call_id":"call_read","name":"read","arguments":""}}`,
		``,
		`data: {"type":"response.output_item.added","output_index":2,"item":{"type":"function_call","id":"fc_grep","call_id":"call_grep","name":"grep","arguments":""}}`,
		``,
		`data: {"type":"response.function_call_arguments.delta","output_index":2,"item_id":"fc_grep","delta":"{\"q\":"}`,
		``,
		`data: {"type":"response.function_call_arguments.delta","output_index":1,"item_id":"fc_read","delta":"{\"path\":\"a\"}"}`,
		``,
		`data: {"type":"response.function_call_arguments.delta","output_index":2,"item_id":"fc_grep","delta":"\"z\"}"}`,
		``,
		`data: {"type":"response.function_call_arguments.done","output_index":1,"item_id":"fc_read","arguments":"{\"path\":\"a\"}"}`,
		``,
		`data: {"type":"response.function_call_arguments.done","output_index":2,"item_id":"fc_grep","arguments":"{\"q\":\"z\"}"}`,
		``,
		`data: {"type":"response.completed","response":{"usage":{"input_tokens":4,"output_tokens":2},"output":[{"type":"function_call","call_id":"call_read","name":"read","arguments":"{\"path\":\"a\"}"},{"type":"function_call","call_id":"call_grep","name":"grep","arguments":"{\"q\":\"z\"}"}]}}`,
		``,
		``,
	}, "\n")
	outcome := collectTranslated(t, protoResponses, "gpt-5", parallel)
	if outcome.FinishReason != "tool_calls" {
		t.Fatalf("finish %q body %s", outcome.FinishReason, outcome.ToolCalls)
	}
	calls := decodeCalls(t, outcome.ToolCalls)
	if len(calls) != 2 || calls[0].ID != "call_read" || calls[0].Name != "read" || calls[0].Args != `{"path":"a"}` {
		t.Fatalf("read call %+v", calls)
	}
	if calls[1].ID != "call_grep" || calls[1].Name != "grep" || calls[1].Args != `{"q":"z"}` {
		t.Fatalf("grep call %+v", calls)
	}

	doneOnly := strings.Join([]string{
		`data: {"type":"response.function_call_arguments.done","item_id":"fc_1","arguments":"{\"path\":\"b\"}"}`,
		``,
		`data: {"type":"response.completed","response":{"output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read","arguments":"{\"path\":\"b\"}"}]}}`,
		``,
		``,
	}, "\n")
	outcome = collectTranslated(t, protoResponses, "gpt-5", doneOnly)
	calls = decodeCalls(t, outcome.ToolCalls)
	if outcome.FinishReason != "tool_calls" || len(calls) != 1 || calls[0].ID != "call_1" || calls[0].Name != "read" || calls[0].Args != `{"path":"b"}` {
		t.Fatalf("done-only finish %q calls %+v", outcome.FinishReason, calls)
	}

	incomplete := strings.Join([]string{
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read"}}`,
		``,
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_1","delta":"{\"path\":"}`,
		``,
		`data: {"type":"response.incomplete","response":{"usage":{"input_tokens":1,"output_tokens":1}}}`,
		``,
		``,
	}, "\n")
	outcome = collectTranslated(t, protoResponses, "gpt-5", incomplete)
	if outcome.FinishReason != "length" {
		t.Fatalf("incomplete finish %q", outcome.FinishReason)
	}

	anthropic := strings.Join([]string{
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"read"}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"a\"}"}}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
		``,
	}, "\n")
	outcome = collectTranslated(t, protoAnthropic, "claude", anthropic)
	calls = decodeCalls(t, outcome.ToolCalls)
	if outcome.FinishReason != "tool_calls" || len(calls) != 1 || calls[0].ID != "toolu_1" || calls[0].Name != "read" || calls[0].Args != `{"path":"a"}` {
		t.Fatalf("anthropic finish %q calls %+v", outcome.FinishReason, calls)
	}

	raw, err := jsonCompletionToSSE([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"call_1","function":{"name":"read","arguments":"{}"}}]},"finish_reason":"stop"}]}`), "glm")
	if err != nil {
		t.Fatal(err)
	}
	outcome, err = collectChatSSE(strings.NewReader(string(raw)), "glm")
	if err != nil {
		t.Fatal(err)
	}
	calls = decodeCalls(t, outcome.ToolCalls)
	if outcome.FinishReason != "tool_calls" || len(calls) != 1 || calls[0].ID != "call_1" || calls[0].Args != "{}" {
		t.Fatalf("json finish %q calls %+v", outcome.FinishReason, calls)
	}

	body, err := buildPayload(protoAnthropic, translate.ChatRequest{
		Messages: []translate.ChatMessage{
			{Role: "user", Content: "find"},
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"read","arguments":"{\"path\":\"a\"}"}},{"id":"call_2","type":"function","function":{"name":"grep","arguments":"{}"}}]`)},
			{Role: "tool", ToolCallID: "call_1", Content: "file"},
			{Role: "tool", ToolCallID: "call_2", Content: "none", ToolResultIsError: true},
			{Role: "user", Content: "next"},
		},
	}, "claude")
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Type      string `json:"type"`
				ToolUseID string `json:"tool_use_id"`
				Text      string `json:"text"`
				IsError   bool   `json:"is_error"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Messages) != 3 || parsed.Messages[0].Role != "user" || parsed.Messages[1].Role != "assistant" || parsed.Messages[2].Role != "user" {
		t.Fatalf("roles %+v", parsed.Messages)
	}
	assistant := parsed.Messages[1].Content
	user := parsed.Messages[2].Content
	if len(assistant) != 2 || assistant[0].Type != "tool_use" || assistant[1].Type != "tool_use" {
		t.Fatalf("assistant %#v", assistant)
	}
	if len(user) != 3 || user[0].Type != "tool_result" || user[0].ToolUseID != "call_1" || user[1].ToolUseID != "call_2" || !user[1].IsError || user[2].Text != "next" {
		t.Fatalf("user %#v", user)
	}
}

type flatCall struct {
	ID   string
	Name string
	Args string
}

func collectTranslated(t *testing.T, protocol, model, raw string) providers.ChatOutcome {
	t.Helper()
	var buf strings.Builder
	if err := translateStream(&buf, strings.NewReader(raw), protocol, model); err != nil {
		t.Fatal(err)
	}
	outcome, err := collectChatSSE(strings.NewReader(buf.String()), model)
	if err != nil {
		t.Fatal(err)
	}
	return outcome
}

func decodeCalls(t *testing.T, raw json.RawMessage) []flatCall {
	t.Helper()
	var calls []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &calls); err != nil {
		t.Fatalf("tools %s: %v", raw, err)
	}
	out := make([]flatCall, len(calls))
	for i, call := range calls {
		out[i] = flatCall{ID: call.ID, Name: call.Function.Name, Args: call.Function.Arguments}
	}
	return out
}

func TestUsageURL(t *testing.T) {
	if got := usageURL(GoBaseURL); got != "https://opencode.ai/zen/go/v1/usage" {
		t.Fatal(got)
	}
	if got := usageURL(ZenBaseURL); got != "https://opencode.ai/zen/v1/usage" {
		t.Fatal(got)
	}
}
