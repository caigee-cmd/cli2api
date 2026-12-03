package opencode

import (
	"context"
	"encoding/json"
	"errors"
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
	fetched := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	raw := []byte(`{"usage":{"rolling":{"percent":80,"resetsAt":"2026-12-02T00:00:00.949Z","status":"ok"},"weekly":{"percentage":"10","reset_at":1764633600000,"status":"Exceeded"},"monthly":null}}`)
	info, err := parseUsage(raw, fetched)
	if err != nil {
		t.Fatal(err)
	}
	if info == nil || info.ProviderID != ProviderID || info.Percentage != 80 || !info.Exceeded || info.Remaining != 20 {
		t.Fatalf("info=%+v", info)
	}
	if len(info.Windows) != 2 || info.Windows[0].ID != "fiveHour" || info.Windows[0].Percentage != 80 || info.Windows[0].ResetAt != "2026-12-02T00:00:00Z" {
		t.Fatalf("windows=%+v", info.Windows)
	}
	if info.Windows[1].ID != "weekly" || !info.Windows[1].Exceeded || info.Windows[1].Percentage != 10 || info.Windows[1].ResetAt != "2025-12-02T00:00:00Z" {
		t.Fatalf("weekly=%+v", info.Windows[1])
	}

	over, err := parseUsage([]byte(`{"rolling":{"percent":130,"status":"ok","resetsAt":"not-a-time"},"weekly":{},"monthly":{"status":"ok"}}`), fetched)
	if err != nil {
		t.Fatal(err)
	}
	if over == nil || over.Percentage != 130 || over.Remaining != 0 || !over.Exceeded || len(over.Windows) != 2 {
		t.Fatalf("over=%+v windows=%+v", over, overWindows(over))
	}
	if over.Windows[0].ID != "fiveHour" || over.Windows[0].ResetAt != "" || over.Windows[0].Remaining != 0 {
		t.Fatalf("rolling=%+v", over.Windows[0])
	}
	if over.Windows[1].ID != "monthly" || over.Windows[1].Percentage != 0 || over.Windows[1].Exceeded {
		t.Fatalf("monthly=%+v", over.Windows[1])
	}

	for _, raw := range []string{``, `null`, `{}`, `{"usage":null}`, `{"usage":{}}`, `{"usage":{"rolling":null}}`} {
		info, err := parseUsage([]byte(raw), fetched)
		if err != nil || info != nil {
			t.Fatalf("raw %q info=%+v err=%v", raw, info, err)
		}
	}
	if _, err := parseUsage([]byte(`{"usage":[1]}`), fetched); err == nil {
		t.Fatal("expected a parse error")
	}
	negative, err := parseUsage([]byte(`{"rolling":{"percent":-4,"status":"depleted"}}`), fetched)
	if err != nil || negative == nil || negative.Percentage != 0 || !negative.Exceeded || negative.Windows[0].Remaining != 100 {
		t.Fatalf("negative=%+v err=%v", negative, err)
	}

	// Documented Go usage body: integer percents, rate-limited at 100, ISO resets.
	official, err := parseUsage([]byte(`{"usage":{"monthly":{"status":"ok","percent":50,"resetsAt":"2026-12-01T00:00:00.000Z"},"rolling":{"status":"ok","percent":30,"resetsAt":"2026-11-21T15:00:00.000Z"},"weekly":{"status":"rate-limited","percent":100,"resetsAt":"2026-11-23T00:00:00.000Z"}}}`), fetched)
	if err != nil || official == nil || official.Percentage != 100 || official.Remaining != 0 || !official.Exceeded || len(official.Windows) != 3 {
		t.Fatalf("official=%+v err=%v windows=%+v", official, err, overWindows(official))
	}
	if official.Windows[0].ID != "fiveHour" || official.Windows[0].Percentage != 30 || official.Windows[0].Exceeded || official.Windows[0].ResetAt != "2026-11-21T15:00:00Z" {
		t.Fatalf("rolling=%+v", official.Windows[0])
	}
	if official.Windows[1].ID != "weekly" || !official.Windows[1].Exceeded || official.Windows[1].ResetAt != "2026-11-23T00:00:00Z" {
		t.Fatalf("weekly=%+v", official.Windows[1])
	}
	if official.Windows[2].ID != "monthly" || official.Windows[2].Percentage != 50 || official.Windows[2].Exceeded {
		t.Fatalf("monthly=%+v", official.Windows[2])
	}

	// A fresh allowance is a real 0% snapshot, including the placeholder reset.
	fresh, err := parseUsage([]byte(`{"usage":{"rolling":{"status":"ok","percent":0,"resetsAt":"2026-12-02T05:00:00Z"},"weekly":{"status":"ok","percent":10.4},"monthly":{"status":"OK","percent":0}}}`), fetched)
	if err != nil || fresh == nil || fresh.Percentage != 10.4 || fresh.Exceeded || len(fresh.Windows) != 3 || fresh.Windows[0].Percentage != 0 || fresh.Windows[0].ResetAt != "2026-12-02T05:00:00Z" {
		t.Fatalf("fresh=%+v err=%v windows=%+v", fresh, err, overWindows(fresh))
	}

	// rate-limited below 100, a limited flag, and a tighter sibling all mark the account.
	limited, err := parseUsage([]byte(`{"usage":{"rolling":{"percent":10,"status":"depleted"},"weekly":{"percent":99,"status":"Rate Limited"},"monthly":{"percent":40,"limited":true,"resetsAt":1792890000000}}}`), fetched)
	if err != nil || limited == nil || limited.Percentage != 99 || limited.Remaining != 1 || !limited.Exceeded || len(limited.Windows) != 3 {
		t.Fatalf("limited=%+v err=%v windows=%+v", limited, err, overWindows(limited))
	}
	if !limited.Windows[0].Exceeded || !limited.Windows[1].Exceeded || !limited.Windows[2].Exceeded || limited.Windows[2].ResetAt == "" {
		t.Fatalf("flags=%+v", limited.Windows)
	}
	if got := time.UnixMilli(1792890000000).UTC().Format(time.RFC3339); limited.Windows[2].ResetAt != got {
		t.Fatalf("reset=%s want %s", limited.Windows[2].ResetAt, got)
	}
}

func overWindows(info *providers.QuotaInfo) []providers.QuotaWindow {
	if info == nil {
		return nil
	}
	return info.Windows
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
	goURLs := usageCandidates(RegionGo, GoBaseURL, false)
	if len(goURLs) != 2 || goURLs[0] != "https://opencode.ai/zen/go/v1/usage" || goURLs[1] != InferenceGoUsageURL {
		t.Fatalf("go candidates %v", goURLs)
	}
	if got := usageCandidates(RegionZen, ZenBaseURL, false); len(got) != 1 || got[0] != "https://opencode.ai/zen/v1/usage" {
		t.Fatalf("zen candidates %v", got)
	}
	if got := usageCandidates(RegionGo, "https://example.com/v1", true); len(got) != 1 || got[0] != "https://example.com/v1/usage" {
		t.Fatalf("explicit candidates %v", got)
	}
	if got := usageCandidates("", GoBaseURL, false); len(got) != 2 {
		t.Fatalf("default region candidates %v", got)
	}
}

func TestQuotaHTTP(t *testing.T) {
	previous := acceptChatBase
	acceptChatBase = func(parsed *url.URL) bool { return parsed != nil && parsed.Host != "" }
	t.Cleanup(func() { acceptChatBase = previous })

	official := []byte(`{"usage":{"rolling":{"status":"ok","percent":30,"resetsAt":"2026-11-21T15:00:00.000Z"},"weekly":{"status":"rate-limited","percent":100,"resetsAt":"2026-11-23T00:00:00.000Z"},"monthly":{"status":"ok","percent":50,"resetsAt":"2026-12-01T00:00:00.000Z"}}}`)
	mode := "ok"
	var hits int
	var auth, accept, ua string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		auth = r.Header.Get("Authorization")
		accept = r.Header.Get("Accept")
		ua = r.Header.Get("User-Agent")
		if r.URL.Path != "/v1/usage" {
			http.NotFound(w, r)
			return
		}
		switch mode {
		case "empty":
			w.WriteHeader(http.StatusOK)
		case "missing":
			w.WriteHeader(http.StatusNotFound)
		case "method":
			w.WriteHeader(http.StatusMethodNotAllowed)
		case "denied":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"type":"authentication_error","message":"invalid api key"}}`))
		case "entitlement":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"EntitlementError","message":"OpenCode Go subscription required."}}`))
		case "down":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`upstream down`))
		case "bad":
			_, _ = w.Write([]byte(`{"usage":[1]}`))
		default:
			_, _ = w.Write(official)
		}
	}))
	defer server.Close()

	payload, err := json.Marshal(Credential{APIKey: "sk-test", BaseURL: server.URL + "/v1"})
	if err != nil {
		t.Fatal(err)
	}
	client := NewClient(fakeStore{
		account: accounts.Account{ID: "acc", Provider: ProviderID, ProviderRegion: RegionGo},
		payload: payload,
	})
	call := func() (*providers.QuotaInfo, error) {
		hits = 0
		return client.Quota(context.Background(), "acc")
	}

	info, err := call()
	if err != nil || info == nil || info.Percentage != 100 || len(info.Windows) != 3 || hits != 1 {
		t.Fatalf("info=%+v hits=%d err=%v", info, hits, err)
	}
	if auth != "Bearer sk-test" || accept != "application/json" || !strings.HasPrefix(ua, "opencode/") {
		t.Fatalf("auth=%q accept=%q ua=%q", auth, accept, ua)
	}

	for _, next := range []string{"empty", "missing", "method"} {
		mode = next
		info, err = call()
		if err != nil || info != nil || hits != 1 {
			t.Fatalf("mode %s info=%+v hits=%d err=%v", next, info, hits, err)
		}
	}

	mode = "denied"
	if _, err = call(); err == nil || !strings.Contains(err.Error(), "invalid api key") {
		t.Fatalf("denied err=%v", err)
	}
	mode = "entitlement"
	_, err = call()
	var providerErr *providers.Error
	if err == nil || !strings.Contains(err.Error(), "OpenCode Go subscription required.") || !errors.As(err, &providerErr) || providerErr.Kind != accounts.KindAuth {
		t.Fatalf("entitlement err=%v", err)
	}
	mode = "down"
	if _, err = call(); err == nil || !strings.Contains(err.Error(), "upstream down") {
		t.Fatalf("down err=%v", err)
	}
	mode = "bad"
	if _, err = call(); err == nil || !strings.Contains(err.Error(), "opencode usage") {
		t.Fatalf("bad err=%v", err)
	}
}

func TestQuotaFallback(t *testing.T) {
	var primaryHits, fallbackHits int
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits++
		w.WriteHeader(http.StatusNotFound)
	}))
	defer primary.Close()
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackHits++
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("auth %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"usage":{"rolling":{"status":"ok","percent":12,"resetsAt":"2026-12-02T05:00:00Z"}}}`))
	}))
	defer fallback.Close()

	info, err := readUsage(context.Background(), primary.Client(), []string{
		primary.URL + "/v1/usage",
		fallback.URL + "/v1/usage",
	}, "sk-test")
	if err != nil || info == nil || info.Percentage != 12 || len(info.Windows) != 1 || info.Windows[0].ID != "fiveHour" {
		t.Fatalf("info=%+v err=%v", info, err)
	}
	if primaryHits != 1 || fallbackHits != 1 {
		t.Fatalf("hits primary=%d fallback=%d", primaryHits, fallbackHits)
	}

	primaryHits, fallbackHits = 0, 0
	info, err = readUsage(context.Background(), primary.Client(), []string{primary.URL + "/usage"}, "sk-test")
	if err != nil || info != nil || primaryHits != 1 || fallbackHits != 0 {
		t.Fatalf("zen info=%+v hits=%d/%d err=%v", info, primaryHits, fallbackHits, err)
	}
}

func TestBuildPayloadKeepsToolsAndMapsChoiceAcrossProtocols(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]`)
	cases := []struct {
		protocol string
		choice   string
		want     any
	}{
		{protoAnthropic, `"none"`, map[string]any{"type": "none"}},
		{protoAnthropic, `"required"`, map[string]any{"type": "any"}},
		{protoResponses, `"none"`, "none"},
		{protoResponses, `"required"`, "required"},
		{protoChat, `"none"`, "none"},
	}
	for _, tc := range cases {
		raw, err := buildPayload(tc.protocol, translate.ChatRequest{
			Model:      "gpt-5",
			Tools:      tools,
			ToolChoice: json.RawMessage(tc.choice),
			Messages:   []translate.ChatMessage{{Role: "user", Content: "hi"}},
		}, "gpt-5")
		if err != nil {
			t.Fatalf("%s/%s: %v", tc.protocol, tc.choice, err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		if _, ok := body["tools"]; !ok {
			t.Fatalf("%s/%s dropped tools: %s", tc.protocol, tc.choice, raw)
		}
		got, _ := body["tool_choice"].(map[string]any)
		if wantMap, ok := tc.want.(map[string]any); ok {
			for key, value := range wantMap {
				if got[key] != value {
					t.Fatalf("%s/%s tool_choice=%v want %v", tc.protocol, tc.choice, body["tool_choice"], tc.want)
				}
			}
			continue
		}
		if got, _ := body["tool_choice"].(string); got != tc.want {
			t.Fatalf("%s/%s tool_choice=%v want %v", tc.protocol, tc.choice, body["tool_choice"], tc.want)
		}
	}
}

func TestCollectChatSSERejectsErrorAndTruncatedStreams(t *testing.T) {
	if _, err := collectChatSSE(strings.NewReader(`data: {"error":{"message":"quota exhausted","code":"1113"}}`+"\n\n"), "gpt-5"); err == nil || !strings.Contains(err.Error(), "quota exhausted") {
		t.Fatalf("error frame error = %v", err)
	}
	if _, err := collectChatSSE(strings.NewReader(`data: {"choices":[{"delta":{"content":"partial"}}]}`+"\n\n"), "gpt-5"); err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Fatalf("truncated stream error = %v", err)
	}
	if outcome, err := collectChatSSE(strings.NewReader(`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`+"\n\n"), "gpt-5"); err != nil || outcome.FinishReason != "stop" {
		t.Fatalf("finish-only stream outcome=%+v err=%v", outcome, err)
	}
}
