package zhipu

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

func init() {
	providers.CloudDialGuardExempt.Store(true)
	acceptChatBase = func(parsed *url.URL) bool {
		if parsed == nil || parsed.Host == "" {
			return false
		}
		if strings.EqualFold(parsed.Scheme, "https") {
			return true
		}
		return parsed.Scheme == "http" && (parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "localhost")
	}
}

func TestCredentialDefaultsToPayGAndRejectsBadBase(t *testing.T) {
	credential, err := DecodeCredential([]byte(`{"apiKey":" Bearer sk-test ","account_mode":"coding","zhipu_organization":"org-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	if credential.APIKey != "sk-test" || credential.Mode != ModeCoding || credential.Organization != "org-1" {
		t.Fatalf("decoded credential = %+v", credential)
	}
	base, err := credential.ChatBase()
	if err != nil || base != CodingBaseURL {
		t.Fatalf("chat base = %q err=%v", base, err)
	}
	credential.BaseURL = "http://open.bigmodel.cn/api/paas/v4"
	if err := ValidateCredential(mustJSON(t, credential)); err == nil {
		t.Fatal("http base url must be rejected")
	}
}

func TestRejectOverrideHostBlocksMetadata(t *testing.T) {
	if err := rejectOverrideHost("169.254.169.254"); err == nil {
		t.Fatal("link-local metadata must be rejected")
	}
	if err := rejectOverrideHost("metadata.google.internal"); err == nil {
		t.Fatal("GCP metadata host must be rejected")
	}
	if err := rejectOverrideHost("open.bigmodel.cn"); err != nil {
		t.Fatalf("official host rejected: %v", err)
	}
	prev := acceptChatBase
	acceptChatBase = func(parsed *url.URL) bool {
		if parsed == nil || parsed.Host == "" || !strings.EqualFold(parsed.Scheme, "https") {
			return false
		}
		return rejectOverrideHost(parsed.Hostname()) == nil
	}
	t.Cleanup(func() { acceptChatBase = prev })
	bad := Credential{APIKey: "sk-test", BaseURL: "https://169.254.169.254/"}
	if err := ValidateCredential(mustJSON(t, bad)); err == nil {
		t.Fatal("link-local https base must be rejected under production acceptChatBase")
	}
}

func TestChatEndpointKeepsV4(t *testing.T) {
	got := chatEndpoint(CodingBaseURL, "/v1/chat/completions")
	want := CodingBaseURL + "/chat/completions"
	if got != want {
		t.Fatalf("chat endpoint = %q, want %q", got, want)
	}
	if got := chatEndpoint("https://example.test", "/v1/models"); got != "https://example.test/v1/models" {
		t.Fatalf("bare origin endpoint = %q", got)
	}
}

func TestBuildChatBodyOmitsNullAndGatewayFields(t *testing.T) {
	raw, err := buildChatBody(translate.ChatRequest{
		Model:    "glm-5.2",
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
		// Gateway-only / prepare fields must not leak onto the OpenAI wire.
		IsReasoning:    boolPtr(false),
		EnableThinking: boolPtr(true),
		MaxInputTokens: json.RawMessage(`128000`),
		IsMaxMode:      boolPtr(true),
	}, "glm-5.2", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"temperature", "max_tokens", "top_p",
		"is_reasoning", "enable_thinking", "enable_reasoning", "thinking",
		"reasoning_budget_tokens", "context_length", "max_input_tokens", "is_max_mode",
		"reasoning_effort",
	} {
		if _, ok := got[key]; ok {
			t.Fatalf("pass-through must not invent or leak %s: %#v", key, got[key])
		}
	}
	if got["stream"] != true || got["model"] != "glm-5.2" {
		t.Fatalf("outbound body = %#v", got)
	}
}

func TestBuildChatBodyOmitsGatewayToolResultFields(t *testing.T) {
	raw, err := buildChatBody(translate.ChatRequest{
		Model: "glm-5.2",
		Messages: []translate.ChatMessage{{
			Role:       "tool",
			ToolCallID: "t1",
			Content:    "caption",
			ToolResultImages: []any{
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}},
			},
			ToolResultIsError: true,
		}},
	}, "glm-5.2", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "tool_result_images") || strings.Contains(string(raw), "tool_result_is_error") {
		t.Fatalf("gateway-only fields leaked: %s", raw)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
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

func TestGLMReasoningScale(t *testing.T) {
	cases := []struct {
		model string
		level string
		want  string
	}{
		{"glm-5.2", "low", "high"},
		{"glm-5.2", "medium", "high"},
		{"glm-5.2", "xhigh", "max"},
		{"glm-5.3", "low", "low"},
		{"glm-5.3", "max", "max"},
		{"glm-4.7", "none", ""},
	}
	for _, tc := range cases {
		body, err := buildChatBody(translate.ChatRequest{
			Model:           tc.model,
			Messages:        []translate.ChatMessage{{Role: "developer", Content: "rules"}, {Role: "user", Content: "hi"}},
			ReasoningEffort: json.RawMessage(`"` + tc.level + `"`),
		}, tc.model, zhipuEffort(tc.model, tc.level), 0)
		if tc.level == "none" {
			body, err = buildChatBody(translate.ChatRequest{
				Model:    tc.model,
				Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
			}, tc.model, "", 0)
		}
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if json.Unmarshal(body, &got) != nil {
			t.Fatalf("body is not json: %s", body)
		}
		if tc.want == "" {
			if _, ok := got["reasoning_effort"]; ok {
				t.Fatalf("%s %s kept reasoning_effort", tc.model, tc.level)
			}
		} else if got["reasoning_effort"] != tc.want {
			t.Fatalf("%s %s effort = %v, want %s", tc.model, tc.level, got["reasoning_effort"], tc.want)
		}
		messages := got["messages"].([]any)
		first := messages[0].(map[string]any)
		if tc.model == "glm-4.7" {
			continue
		}
		if first["role"] != "system" {
			t.Fatalf("developer role was not rewritten: %v", first["role"])
		}
	}
}

func TestCatalogDeclaresGLM53Low(t *testing.T) {
	models, err := ParseCatalogJSON([]byte(`{"data":[{"id":"glm-5.3"},{"id":"glm-5.2"},{"id":"glm-5.3"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 {
		t.Fatalf("models = %d, want 2 after dedup", len(models))
	}
	if got := strings.Join(models[0].Capabilities.ReasoningOptions, ","); got != "low,high,max" {
		t.Fatalf("glm-5.3 options = %s", got)
	}
	if got := strings.Join(models[1].Capabilities.ReasoningOptions, ","); got != "high,max" {
		t.Fatalf("glm-5.2 options = %s", got)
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := chatContentDeltaPayload(tc.payload); got != tc.want {
				t.Fatalf("chatContentDeltaPayload=%v want %v", got, tc.want)
			}
		})
	}
	content, reasoning, ok := chatPlainContentDelta(`{"choices":[{"delta":{"content":"hi","reasoning_content":"r"}}]}`)
	if !ok || content != "hi" || reasoning != "r" {
		t.Fatalf("chatPlainContentDelta content=%q reasoning=%q ok=%v", content, reasoning, ok)
	}
}

func TestCollectChatSSEOmitsInventedFinishReason(t *testing.T) {
	body := strings.NewReader(strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"hi"}}]}`,
		`data: {"choices":[{"delta":{}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`,
		`data: [DONE]`,
		"",
	}, "\n"))
	outcome, err := collectChatSSE(body, "glm-5.2")
	if err != nil {
		t.Fatal(err)
	}
	// Pass-through: upstream omit must not invent finish_reason "stop".
	if outcome.FinishReason != "" {
		t.Fatalf("must not invent finish_reason: %q", outcome.FinishReason)
	}
	if outcome.Content != "hi" || outcome.UsageSource != "upstream" || outcome.PromptTokens != 2 || outcome.CompletionTokens != 1 {
		t.Fatalf("present usage must label source: %+v", outcome)
	}
}

func TestCollectChatSSEOmitsInventedUsageSource(t *testing.T) {
	body := strings.NewReader(strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"hi"}}]}`,
		`data: [DONE]`,
		"",
	}, "\n"))
	outcome, err := collectChatSSE(body, "glm-5.2")
	if err != nil {
		t.Fatal(err)
	}
	// Pass-through: omit invented usage.source when upstream sent no usage tokens.
	if outcome.UsageSource != "" || outcome.PromptTokens != 0 || outcome.CompletionTokens != 0 {
		t.Fatalf("must not invent usage: source=%q tokens=%d/%d", outcome.UsageSource, outcome.PromptTokens, outcome.CompletionTokens)
	}
}

func TestCollectChatSSEToolCallsDeriveFinish(t *testing.T) {
	body := strings.NewReader(strings.Join([]string{
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"read","arguments":"{\"p\":\"a\"}"}}]}}]}`,
		`data: {"choices":[{"delta":{}}]}`,
		`data: [DONE]`,
		"",
	}, "\n"))
	outcome, err := collectChatSSE(body, "glm-5.2")
	if err != nil {
		t.Fatal(err)
	}
	if outcome.FinishReason != "tool_calls" {
		t.Fatalf("tools present must derive finish_reason tool_calls, got %q", outcome.FinishReason)
	}
	if len(outcome.ToolCalls) == 0 {
		t.Fatal("expected tool_calls payload")
	}
}

func TestChatStreamPostsBearerAndRelaysSSE(t *testing.T) {
	var gotAuth, gotPath string
	var gotBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":1}}\n\ndata: [DONE]\n")
	}))
	defer upstream.Close()

	store := &memoryStore{payload: mustJSON(t, Credential{APIKey: "sk-live", BaseURL: upstream.URL + "/v4"})}
	client := NewClient(store)
	resp, resolved, err := client.ChatStream(context.Background(), "acc", translate.ChatRequest{
		Model:           "glm-5.2",
		Messages:        []translate.ChatMessage{{Role: "user", Content: "hi"}},
		ReasoningEffort: json.RawMessage(`"medium"`),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if gotAuth != "Bearer sk-live" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	if gotPath != "/v4/chat/completions" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotBody["reasoning_effort"] != "high" || gotBody["stream"] != true {
		t.Fatalf("outbound body = %#v", gotBody)
	}
	if resolved.ReasoningLevel != "high" {
		t.Fatalf("resolved level = %q", resolved.ReasoningLevel)
	}
	outcome, err := collectChatSSE(resp.Body, "glm-5.2")
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Content != "ok" || outcome.UsageSource != "upstream" || outcome.PromptTokens != 3 || outcome.CompletionTokens != 1 {
		t.Fatalf("present usage must label source: %+v", outcome)
	}
}

func TestChatNonStreamStalledCollectFailsStreamIdle(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"partial"}}]}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer upstream.Close()

	store := &memoryStore{payload: mustJSON(t, Credential{APIKey: "sk-live", BaseURL: upstream.URL + "/v4"})}
	client := NewClient(store)
	client.streamIdleTimeout = 60 * time.Millisecond
	started := time.Now()
	_, err := client.ChatNonStream(context.Background(), "acc", translate.ChatRequest{
		Model:    "glm-5.2",
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if !errors.Is(err, providers.ErrStreamIdle) {
		t.Fatalf("err=%v, want ErrStreamIdle", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("stalled collect took %s; idle guard did not fire", elapsed)
	}
}

func TestChatNonStreamProgressingLongCollectSucceeds(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		for i := 0; i < 6; i++ {
			_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"x"},"finish_reason":null}]}`+"\n\n")
			flusher.Flush()
			if i < 5 {
				time.Sleep(20 * time.Millisecond)
			}
		}
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`+"\n\n")
	}))
	defer upstream.Close()

	store := &memoryStore{payload: mustJSON(t, Credential{APIKey: "sk-live", BaseURL: upstream.URL + "/v4"})}
	client := NewClient(store)
	client.streamIdleTimeout = 60 * time.Millisecond
	outcome, err := client.ChatNonStream(context.Background(), "acc", translate.ChatRequest{
		Model:    "glm-5.2",
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("progressing collect failed: %v", err)
	}
	if outcome.Content != "xxxxxx" {
		t.Fatalf("content=%q, want xxxxxx", outcome.Content)
	}
}

func TestCodingQuotaURLAndWindows(t *testing.T) {
	target, err := quotaURL("https://open.bigmodel.cn/api/coding/paas/v4", "org-1")
	if err != nil {
		t.Fatal(err)
	}
	if target != CNQuotaHost+QuotaPath+"?type=2" {
		t.Fatalf("cn quota url = %s", target)
	}
	global, err := quotaURL("https://api.z.ai/api/coding/paas/v4", "")
	if err != nil {
		t.Fatal(err)
	}
	if global != GlobalQuotaHost+QuotaPath {
		t.Fatalf("global quota url = %s", global)
	}
	info, err := parseQuota([]byte(`{"success":true,"data":{"level":"pro","limits":[{"type":"TOKENS_LIMIT","unit":3,"percentage":20,"nextResetTime":1710000000000},{"type":"TOKENS_LIMIT","unit":6,"percentage":80},{"type":"CREDIT_LIMIT","unit":3,"percentage":99}]}}`), time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if info.Plan != "pro" || info.Percentage != 80 || len(info.Windows) != 2 {
		t.Fatalf("quota = %+v", info)
	}
	if info.Windows[0].ID != "5h" || info.Windows[0].ResetAt == "" || info.Windows[1].ID != "weekly" {
		t.Fatalf("windows = %+v", info.Windows)
	}
}

func TestClassifyHidesBearerAndMapsQuota(t *testing.T) {
	got := Classify(402, `{"error":"balance low","authorization":"Bearer sk-secret-value"}`)
	if got.Kind != accounts.KindQuota {
		t.Fatalf("kind = %s", got.Kind)
	}
	if strings.Contains(got.Message, "sk-secret-value") {
		t.Fatalf("secret leaked: %s", got.Message)
	}
}

type memoryStore struct {
	payload []byte
}

func (s *memoryStore) Get(context.Context, string) (accounts.Account, error) {
	return accounts.Account{}, nil
}
func (s *memoryStore) LoadCredentialPayload(context.Context, string) (string, []byte, error) {
	return CredentialFormat, append([]byte(nil), s.payload...), nil
}
func (s *memoryStore) SaveCredentialPayload(context.Context, string, string, []byte) error {
	return nil
}
func (s *memoryStore) Observe(context.Context, string, string, string, string, string) error {
	return nil
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestZhipuClampWireTokens(t *testing.T) {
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
func TestZhipuBuildChatBodyClampsToCeiling(t *testing.T) {
	chat, err := buildChatBody(translate.ChatRequest{
		Model:     "glm-5.3",
		Messages:  []translate.ChatMessage{{Role: "user", Content: "hi"}},
		MaxTokens: json.RawMessage(`500000`),
	}, "glm-5.3", "", 64000)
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
