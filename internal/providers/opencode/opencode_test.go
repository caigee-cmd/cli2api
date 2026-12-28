package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func init() {
	providers.CloudDialGuardExempt.Store(true)
	// Keep catalog version discovery hermetic: without an explicit pin,
	// WarmAsync can fetch the live npm feed and change the UA mid-test.
	_ = os.Setenv("CLI2API_OPENCODE_VERSION", ClientVersion)
}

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
	if err := ValidateCredential([]byte(`{"api_key":"sk-test","base_url":"https://169.254.169.254/"}`)); err == nil {
		t.Fatal("link-local metadata base must be rejected")
	}
	if err := ValidateCredential([]byte(`{"api_key":"sk-test","base_url":"https://metadata.google.internal/"}`)); err == nil {
		t.Fatal("GCP metadata host must be rejected")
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

func TestParseCatalogMarksFreeFromZeroCost(t *testing.T) {
	raw := []byte(`{"data":[
		{"id":"beam-contributor","cost":{"text":{"input":{"price":0},"output":{"price":0}}}},
		{"id":"gemini-4-argon","cost":{"text":{"input":{"price":4},"output":{"price":20}}}},
		{"id":"priced-input-only","cost":{"text":{"input":{"price":0}}}},
		{"id":"no-cost-block"}
	]}`)
	models, err := ParseCatalogJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	free := map[string]bool{}
	for _, model := range models {
		free[model.PublicModel] = model.Free
	}
	if !free["beam-contributor"] {
		t.Fatal("cost 0/0 must be free")
	}
	if free["gemini-4-argon"] {
		t.Fatal("paid model must not be free")
	}
	if free["priced-input-only"] {
		t.Fatal("partial cost block must not be free")
	}
	if free["no-cost-block"] {
		t.Fatal("absent cost block must not be free")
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

func TestAnthropicToolChoiceOmitInventsNothing(t *testing.T) {
	falseVal := false
	req := translate.ChatRequest{
		Model:             "opencode/qwen3.6-plus",
		Messages:          []translate.ChatMessage{{Role: "user", Content: "hi"}},
		Tools:             json.RawMessage(`[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}]`),
		ParallelToolCalls: &falseVal,
	}
	raw, err := buildPayload(protoAnthropic, req, "qwen3.6-plus", 0)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	// Pass-through: omit tool_choice invents neither type:"auto" nor
	// disable_parallel_tool_use when the client only set parallel=false.
	if _, ok := body["tool_choice"]; ok {
		t.Fatalf("omit must not invent tool_choice: %#v", body["tool_choice"])
	}
	req.ToolChoice = json.RawMessage(`"auto"`)
	raw, err = buildPayload(protoAnthropic, req, "qwen3.6-plus", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	choice, _ := body["tool_choice"].(map[string]any)
	if choice["type"] != "auto" || choice["disable_parallel_tool_use"] != true {
		t.Fatalf("explicit auto+parallel=false = %#v", choice)
	}
}

func TestAnthropicDropsEmptyToolUseName(t *testing.T) {
	raw, err := buildPayload(protoAnthropic, translate.ChatRequest{
		Messages: []translate.ChatMessage{
			{Role: "user", Content: "run"},
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"call_1","function":{"name":"","arguments":"{}"}},{"id":"call_2","function":{"name":"read","arguments":"{\"path\":\"a\"}"}}]`)},
		},
	}, "claude", 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"name":"tool"`) {
		t.Fatalf("must not invent name tool: %s", raw)
	}
	if !strings.Contains(string(raw), `"name":"read"`) {
		t.Fatalf("named tool_use must survive: %s", raw)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	messages, _ := body["messages"].([]any)
	var uses int
	for _, rawMsg := range messages {
		msg, _ := rawMsg.(map[string]any)
		if msg["role"] != "assistant" {
			continue
		}
		for _, rawBlock := range msg["content"].([]any) {
			block, _ := rawBlock.(map[string]any)
			if block["type"] == "tool_use" {
				uses++
			}
		}
	}
	if uses != 1 {
		t.Fatalf("want one named tool_use, got %d in %s", uses, raw)
	}
}

func TestAnthropicDropsEmptyToolResultID(t *testing.T) {
	raw, err := buildPayload(protoAnthropic, translate.ChatRequest{
		Messages: []translate.ChatMessage{
			{Role: "user", Content: "run"},
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"call_2","function":{"name":"read","arguments":"{}"}}]`)},
			{Role: "tool", Content: "orphan-no-id"},
			{Role: "tool", ToolCallID: "call_2", Content: "done"},
		},
	}, "claude", 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"tool_use_id":"tool"`) || strings.Contains(string(raw), "orphan-no-id") {
		t.Fatalf("must drop id-less tool_result, not invent id tool: %s", raw)
	}
	if !strings.Contains(string(raw), `"tool_use_id":"call_2"`) {
		t.Fatalf("named tool_result must survive: %s", raw)
	}
}

func TestResponsesDropsEmptyCallID(t *testing.T) {
	raw, err := buildPayload(protoResponses, translate.ChatRequest{
		Messages: []translate.ChatMessage{
			{Role: "user", Content: "run"},
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"call_2","function":{"name":"read","arguments":"{}"}}]`)},
			{Role: "tool", Content: "orphan-no-id"},
			{Role: "tool", ToolCallID: "call_2", Content: "done"},
		},
	}, "gpt", 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"call_id":"tool"`) || strings.Contains(string(raw), "orphan-no-id") {
		t.Fatalf("must drop id-less function_call_output, not invent call_id tool: %s", raw)
	}
	if !strings.Contains(string(raw), `"call_id":"call_2"`) {
		t.Fatalf("named function_call_output must survive: %s", raw)
	}
}

func TestPayloads(t *testing.T) {
	req := translate.ChatRequest{
		Model:    "opencode/qwen3.6-plus",
		Messages: []translate.ChatMessage{{Role: "developer", Content: "rules"}, {Role: "user", Content: "hi"}},
		Tools:    json.RawMessage(`[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}]`),
	}
	anthropic, err := buildPayload(protoAnthropic, req, "qwen3.6-plus", 0)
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
	}, "gpt-5.6-luna", 0)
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
	}, "glm-5.3", 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(chat), "reasoning_effort") || strings.Contains(string(chat), "enable_thinking") {
		t.Fatalf("chat body kept gateway fields: %s", chat)
	}
}

func TestBuildChatBodyOmitsGatewayToolResultFields(t *testing.T) {
	chat, err := buildChatBody(translate.ChatRequest{
		Model: "glm-5.3",
		Messages: []translate.ChatMessage{{
			Role:       "tool",
			ToolCallID: "t1",
			Content:    "caption",
			ToolResultImages: []any{
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}},
			},
			ToolResultIsError: true,
		}},
	}, "glm-5.3", 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(chat), "tool_result_images") || strings.Contains(string(chat), "tool_result_is_error") {
		t.Fatalf("gateway-only fields leaked: %s", chat)
	}
	var got map[string]any
	if err := json.Unmarshal(chat, &got); err != nil {
		t.Fatal(err)
	}
	messages := got["messages"].([]any)
	message := messages[0].(map[string]any)
	parts, ok := message["content"].([]any)
	if !ok || len(parts) < 2 {
		t.Fatalf("vision tool image must fold into content parts: %#v", message["content"])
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
	// Pass-through: response.completed must not invent finish_reason "stop".
	if strings.Contains(buf.String(), `"finish_reason"`) {
		t.Fatalf("must not invent finish_reason stop: %s", buf.String())
	}
}

func TestResponsesTextDeltaPayloadGate(t *testing.T) {
	cases := []struct {
		payload string
		text    bool
		reason  bool
	}{
		{`{"type":"response.output_text.delta","delta":"hi"}`, true, false},
		{`{"type": "response.output_text.delta", "delta": "hi"}`, true, false},
		{`{"type":"response.reasoning_text.delta","delta":"think"}`, false, true},
		{`{"type":"response.completed"}`, false, false},
	}
	for _, tc := range cases {
		if got := responsesTextDeltaPayload(tc.payload); got != tc.text {
			t.Fatalf("responsesTextDeltaPayload(%s)=%v want %v", tc.payload, got, tc.text)
		}
		if got := responsesReasoningDeltaPayload(tc.payload); got != tc.reason {
			t.Fatalf("responsesReasoningDeltaPayload(%s)=%v want %v", tc.payload, got, tc.reason)
		}
	}
	if d, ok := responsesPlainDelta(`{"type":"response.output_text.delta","delta":"hi"}`); !ok || d != "hi" {
		t.Fatalf("responsesPlainDelta=%q ok=%v", d, ok)
	}
}

func TestAnthropicTextDeltaPayloadGate(t *testing.T) {
	cases := []struct {
		name      string
		payload   string
		text      bool
		thinking  bool
		wantText  string
		wantThink string
	}{
		{"text tight", `{"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}`, true, false, "hi", ""},
		{"text spaced", `{"type":"content_block_delta","delta":{"type": "text_delta","text":"hi"}}`, true, false, "hi", ""},
		{"thinking", `{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"plan"}}`, false, true, "", "plan"},
		{"tool args", `{"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{"}}`, false, false, "", ""},
		{"message stop", `{"type":"message_stop"}`, false, false, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := anthropicTextDeltaPayload(tc.payload); got != tc.text {
				t.Fatalf("anthropicTextDeltaPayload=%v want %v", got, tc.text)
			}
			if got := anthropicThinkingDeltaPayload(tc.payload); got != tc.thinking {
				t.Fatalf("anthropicThinkingDeltaPayload=%v want %v", got, tc.thinking)
			}
			if tc.text {
				if d, ok := anthropicPlainTextDelta(tc.payload); !ok || d != tc.wantText {
					t.Fatalf("anthropicPlainTextDelta=%q ok=%v", d, ok)
				}
			}
			if tc.thinking {
				if d, ok := anthropicPlainThinkingDelta(tc.payload); !ok || d != tc.wantThink {
					t.Fatalf("anthropicPlainThinkingDelta=%q ok=%v", d, ok)
				}
			}
		})
	}
	deltas, done, err := decodeAnthropic("content_block_delta", `{"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}`, &decodeState{toolIndex: -1})
	if err != nil || done || len(deltas) != 1 || deltas[0].content != "hi" {
		t.Fatalf("decodeAnthropic text gate: deltas=%+v done=%v err=%v", deltas, done, err)
	}
	deltas, done, err = decodeAnthropic("content_block_delta", `{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"plan"}}`, &decodeState{toolIndex: -1})
	if err != nil || done || len(deltas) != 1 || deltas[0].reasoning != "plan" {
		t.Fatalf("decodeAnthropic thinking gate: deltas=%+v done=%v err=%v", deltas, done, err)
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
	}, "claude", 0)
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

// The declared ceiling bounds max_tokens in both directions: an over-large
// client limit is pulled down, and the protocol default used when the client
// omits one is pulled down too. A zero ceiling means nothing is declared.
func TestRequestMaxTokensHonorsDeclaredCeiling(t *testing.T) {
	for _, test := range []struct {
		name    string
		request translate.ChatRequest
		ceiling int
		want    int
	}{
		{name: "omitted falls back to protocol default", want: defaultMaxTokens},
		{name: "client limit inside ceiling passes through", request: translate.ChatRequest{MaxTokens: json.RawMessage(`4096`)}, ceiling: 128000, want: 4096},
		{name: "client limit above ceiling is clamped", request: translate.ChatRequest{MaxTokens: json.RawMessage(`500000`)}, ceiling: 128000, want: 128000},
		{name: "max completion spelling wins", request: translate.ChatRequest{MaxTokens: json.RawMessage(`4096`), MaxCompletionTokens: json.RawMessage(`2048`)}, ceiling: 128000, want: 2048},
		{name: "protocol default above ceiling is clamped", ceiling: 4096, want: 4096},
		{name: "no ceiling leaves client limit alone", request: translate.ChatRequest{MaxTokens: json.RawMessage(`500000`)}, want: 500000},
		{name: "unusable client value uses protocol default", request: translate.ChatRequest{MaxTokens: json.RawMessage(`"nope"`)}, want: defaultMaxTokens},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := requestMaxTokens(test.request, test.ceiling); got != test.want {
				t.Fatalf("max_tokens=%d, want %d", got, test.want)
			}
		})
	}
}

// The chat-completions relay keeps the client's own JSON form when the value is
// already inside the ceiling, and rewrites only what exceeds it.
func TestClampWireTokens(t *testing.T) {
	for _, test := range []struct {
		name    string
		raw     json.RawMessage
		ceiling int
		want    string
	}{
		{name: "absent stays absent", raw: nil, ceiling: 128000, want: ""},
		{name: "null stays absent", raw: json.RawMessage(`null`), ceiling: 128000, want: ""},
		{name: "inside ceiling keeps form", raw: json.RawMessage(`4096`), ceiling: 128000, want: "4096"},
		{name: "above ceiling is rewritten", raw: json.RawMessage(`500000`), ceiling: 128000, want: "128000"},
		{name: "no ceiling keeps form", raw: json.RawMessage(`500000`), ceiling: 0, want: "500000"},
		{name: "unparsable is untouched", raw: json.RawMessage(`"nope"`), ceiling: 128000, want: `"nope"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := string(clampWireTokens(test.raw, test.ceiling)); got != test.want {
				t.Fatalf("wire=%s, want %s", got, test.want)
			}
		})
	}
}

// The ceiling must reach the chat body, not just the helper.
func TestBuildChatBodyClampsToCeiling(t *testing.T) {
	chat, err := buildChatBody(translate.ChatRequest{
		Model:     "glm-5.3",
		Messages:  []translate.ChatMessage{{Role: "user", Content: "hi"}},
		MaxTokens: json.RawMessage(`500000`),
	}, "glm-5.3", 64000)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(chat, &body); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, chat)
	}
	if got := string(body["max_tokens"]); got != "64000" {
		t.Fatalf("max_tokens=%s, want 64000", got)
	}
}
