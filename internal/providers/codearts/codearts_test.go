package codearts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/policy"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func writeSSE(t *testing.T, w io.Writer, payload any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
		t.Fatal(err)
	}
}

type memoryStore struct {
	mu      sync.Mutex
	payload []byte
	account accounts.Account
	setting accounts.ProviderModelSetting
	saved   []byte
}

func (s *memoryStore) Get(context.Context, string) (accounts.Account, error) {
	return s.account, nil
}

func (s *memoryStore) LoadCredentialPayload(context.Context, string) (string, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return CredentialFormat, append([]byte(nil), s.payload...), nil
}

func (s *memoryStore) SaveCredentialPayload(_ context.Context, _ string, _ string, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.payload = append([]byte(nil), payload...)
	s.saved = append([]byte(nil), payload...)
	return nil
}

func (s *memoryStore) Observe(context.Context, string, string, string, string, string) error {
	return nil
}

func (s *memoryStore) GetProviderModelSetting(context.Context, string, string) (accounts.ProviderModelSetting, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setting, nil
}

func testCredential() Credential {
	return Credential{
		Format:          CredentialFormat,
		AccessKeyID:     "AK",
		SecretAccessKey: "SK",
		SecurityToken:   "STS",
		ExpiresAt:       time.Now().Add(24 * time.Hour).Format(time.RFC3339Nano),
		UserID:          "user-1",
		UserName:        "tester",
		DomainID:        "domain-1",
	}
}

func newTestClient(t *testing.T, server *httptest.Server) (*Client, *memoryStore) {
	t.Helper()
	credential := testCredential()
	payload, err := credential.Encode()
	if err != nil {
		t.Fatal(err)
	}
	store := &memoryStore{
		payload: payload,
		account: accounts.Account{ID: "acct-1", Provider: ProviderID, ProviderRegion: "cn-north-4", ProxyURL: ""},
	}
	client := NewClient(store)
	client.baseURL = server.URL
	client.benefitBase = server.URL
	client.stsHost = server.URL
	client.portalHost = server.URL
	client.nowFn = func() time.Time { return time.Now() }
	return client, store
}

func TestCanonicalModelRejectsUnknownModel(t *testing.T) {
	models := []providers.ModelInfo{{NativeModel: "GLM-5.2", PublicModel: "GLM-5.2"}}
	if got, ok := canonicalModel(models, "glm-5.2"); !ok || got != "GLM-5.2" {
		t.Fatalf("canonicalModel = %q, %v", got, ok)
	}
	if _, ok := canonicalModel(models, "not-a-model"); ok {
		t.Fatal("unknown model accepted")
	}
}

func TestValidateCredential(t *testing.T) {
	valid, _ := testCredential().Encode()
	if err := ValidateCredential(valid); err != nil {
		t.Fatalf("valid credential rejected: %v", err)
	}
	if err := ValidateCredential([]byte(`{"access_key_id":"AK"}`)); err == nil {
		t.Fatal("credential without secrets accepted")
	}
	if err := ValidateCredential([]byte(`{"refresh_token":"r","code_verifier":"v"}`)); err != nil {
		t.Fatalf("refresh-only credential rejected: %v", err)
	}
}

func TestChatNonStreamAndToolMapping(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case chatPath:
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &gotBody)
			if r.Header.Get("x-auth-token") != "STS" || r.Header.Get("Authorization") == "" {
				t.Errorf("missing auth headers: %+v", r.Header)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			writeSSE(t, w, map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant"}}}})
			writeSSE(t, w, map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"reasoning_content": "think"}}}})
			writeSSE(t, w, map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "hello"}}}})
			writeSSE(t, w, map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{
				"index": 0, "id": "call_1", "type": "function",
				"function": map[string]any{"name": "lookup", "arguments": `{"q":"x"}`},
			}}}}}})
			writeSSE(t, w, map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}}})
			writeSSE(t, w, map[string]any{"choices": []any{}, "usage": map[string]any{"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8}})
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)

	tools := json.RawMessage(`[{"type":"function","function":{"name":"lookup","description":"look up","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}}]`)
	req := translate.ChatRequest{
		Model:      "GLM-5.2",
		Messages:   []translate.ChatMessage{{Role: "user", Content: "hi"}},
		Tools:      tools,
		ToolChoice: json.RawMessage(`{"type":"function","function":{"name":"lookup"}}`),
	}
	outcome, err := client.ChatNonStream(context.Background(), "acct-1", req)
	if err != nil {
		t.Fatalf("ChatNonStream: %v", err)
	}
	if outcome.Content != "hello" || outcome.Reasoning != "think" {
		t.Fatalf("content/reasoning = %q/%q", outcome.Content, outcome.Reasoning)
	}
	if outcome.FinishReason != "tool_calls" || len(outcome.ToolCalls) == 0 {
		t.Fatalf("tool outcome = %+v", outcome)
	}
	if outcome.PromptTokens != 5 || outcome.CompletionTokens != 3 {
		t.Fatalf("usage = %d/%d", outcome.PromptTokens, outcome.CompletionTokens)
	}
	if gotBody["tool_choice"] != "required" {
		t.Fatalf("tool_choice = %v", gotBody["tool_choice"])
	}
	if gotBody["model"] != "GLM-5.2" {
		t.Fatalf("model = %v", gotBody["model"])
	}
}

func TestChatForwardsImagePartsForVisionModel(t *testing.T) {
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != chatPath {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(t, w, map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "seen"}}}})
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	client.rememberCatalog("acct-1", []providers.ModelInfo{{
		NativeModel: "vision-model", PublicModel: "vision-model",
		Capabilities: providers.ModelCapabilities{Images: true},
	}}, nil)

	_, err := client.ChatNonStream(context.Background(), "acct-1", translate.ChatRequest{
		Model: "vision-model",
		Messages: []translate.ChatMessage{{
			Role: "user",
			Content: []any{
				map[string]any{"type": "text", "text": "describe"},
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAAA"}},
			},
		}},
	})
	if err != nil {
		t.Fatalf("ChatNonStream: %v", err)
	}
	messages, _ := gotBody["messages"].([]any)
	if len(messages) == 0 {
		t.Fatalf("messages = %#v", gotBody["messages"])
	}
	first, _ := messages[0].(map[string]any)
	parts, ok := first["content"].([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("image content parts = %#v", first["content"])
	}
	image, _ := parts[1].(map[string]any)
	imageValue, _ := image["image_url"].(map[string]any)
	if image["type"] != "image_url" || imageValue["url"] != "data:image/png;base64,AAAA" {
		t.Fatalf("image part = %#v", image)
	}
}

func TestChatRejectsImageForTextModel(t *testing.T) {
	client, _ := newTestClient(t, httptest.NewServer(http.NotFoundHandler()))
	client.rememberCatalog("acct-1", []providers.ModelInfo{{
		NativeModel: "text-model", PublicModel: "text-model",
		Capabilities: providers.ModelCapabilities{Images: false},
	}}, nil)
	_, err := client.ChatNonStream(context.Background(), "acct-1", translate.ChatRequest{
		Model: "text-model",
		Messages: []translate.ChatMessage{{
			Role: "user",
			Content: []any{map[string]any{
				"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAAA"},
			}},
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "does not support image input") {
		t.Fatalf("error = %v", err)
	}
}

func TestModelsAdvertiseImageSupport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case modelBuiltinPath:
			_, _ = io.WriteString(w, `{"builtinModels":[{"model_id":"vision-model","supports_images":true,"context_window":1000,"max_tokens":100},{"model_id":"text-model","supports_images":false,"context_window":1000,"max_tokens":100}]}`)
		case agentListPath, agentDetailPath:
			http.NotFound(w, r)
		case benefitClaim:
			_, _ = io.WriteString(w, `{"error_code":"0000"}`)
		case benefitConfig:
			_, _ = io.WriteString(w, `{"error_code":"0000","result":{"models":[]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	models, err := client.Models(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]providers.ModelInfo{}
	for _, model := range models {
		byID[model.NativeModel] = model
	}
	if !byID["vision-model"].Capabilities.Images {
		t.Fatalf("vision model images = %+v", byID["vision-model"].Capabilities)
	}
	if byID["text-model"].Capabilities.Images {
		t.Fatalf("text model images = %+v", byID["text-model"].Capabilities)
	}
}

func TestModelsDeclareThinkingVariantLevels(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case modelBuiltinPath:
			_, _ = io.WriteString(w, `{"builtinModels":[{"model_id":"GLM-5.2","context_window":202752,"max_tokens":65536}]}`)
		case agentListPath, agentDetailPath:
			http.NotFound(w, r)
		case benefitClaim:
			_, _ = io.WriteString(w, `{"error_code":"0000"}`)
		case benefitConfig:
			_, _ = io.WriteString(w, `{"error_code":"0000","result":{"models":[]}}`)
		case thinkingVariants:
			_, _ = io.WriteString(w, `{"data":{"variants":{"GLM-5.2":{"strengths":["high","max"]}}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	models, err := client.Models(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 {
		t.Fatalf("models = %+v", models)
	}
	options := models[0].Capabilities.ReasoningOptions
	if len(options) != 2 || options[0] != "high" || options[1] != "max" {
		t.Fatalf("reasoning options = %+v", options)
	}
	if models[0].Capabilities.ReasoningDefault != "high" {
		t.Fatalf("reasoning default = %q", models[0].Capabilities.ReasoningDefault)
	}
}

func TestResolveMaxReasoningHonorsRequestedLevel(t *testing.T) {
	client := NewClient(&memoryStore{payload: mustTestCredential(t)})
	client.rememberCatalog("acct-1", []providers.ModelInfo{{
		NativeModel: "GLM-5.2", PublicModel: "GLM-5.2",
		Capabilities: providers.ModelCapabilities{
			ReasoningOptions: []string{"high", "max"}, ReasoningDefault: "high",
		},
	}}, nil)
	level, caps := client.resolveLevel(context.Background(), "acct-1", "GLM-5.2", "max")
	if level != "max" {
		t.Fatalf("resolved level = %q", level)
	}
	body, err := buildChatBody(context.Background(), "acct-1", translate.ChatRequest{
		Model: "GLM-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "GLM-5.2", level, caps.Images)
	if err != nil {
		t.Fatal(err)
	}
	if body["reasoning_effort"] != "max" {
		t.Fatalf("body reasoning_effort = %#v", body["reasoning_effort"])
	}
	// Pass-through: plain text turns must not invent tool_stream.
	if _, ok := body["tool_stream"]; ok {
		t.Fatalf("omit tools must not invent tool_stream: %#v", body["tool_stream"])
	}
	if body["prompt_cache_key"] == nil || body["prompt_cache_key"] == "" {
		t.Fatal("user-anchored turn must set prompt_cache_key")
	}
	if body["chat_id"] != body["prompt_cache_key"] {
		t.Fatalf("chat_id=%v prompt_cache_key=%v", body["chat_id"], body["prompt_cache_key"])
	}
}

func TestApplyOutputLimitUsesCatalogAndClientLimits(t *testing.T) {
	for _, test := range []struct {
		name    string
		request translate.ChatRequest
		maximum int
		want    int
	}{
		{name: "catalog maximum when omitted", maximum: 65536, want: 65536},
		{name: "client limit below maximum", request: translate.ChatRequest{MaxTokens: json.RawMessage(`32000`)}, maximum: 65536, want: 32000},
		{name: "client limit clamped to maximum", request: translate.ChatRequest{MaxCompletionTokens: json.RawMessage(`128000`)}, maximum: 65536, want: 65536},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := map[string]any{"max_completion_tokens": json.Number("128000")}
			applyOutputLimit(body, test.request, test.maximum)
			if body["max_tokens"] != test.want {
				t.Fatalf("max_tokens=%v, want %d", body["max_tokens"], test.want)
			}
			if _, ok := body["max_completion_tokens"]; ok {
				t.Fatalf("max_completion_tokens was not removed: %v", body)
			}
		})
	}
}

func TestChatNonStreamOmitsInventedFinishReason(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != chatPath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(t, w, map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "hi"}}}})
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	outcome, err := client.ChatNonStream(context.Background(), "acct-1", translate.ChatRequest{
		Model:    "GLM-5.2",
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Content != "hi" {
		t.Fatalf("content = %q", outcome.Content)
	}
	// Pass-through: upstream omit must not invent finish_reason "stop"
	// or usage source "upstream".
	if outcome.FinishReason != "" {
		t.Fatalf("must not invent finish_reason: %q", outcome.FinishReason)
	}
	if outcome.UsageSource != "" || outcome.PromptTokens != 0 || outcome.CompletionTokens != 0 {
		t.Fatalf("must not invent usage: source=%q tokens=%d/%d", outcome.UsageSource, outcome.PromptTokens, outcome.CompletionTokens)
	}
}

func TestBuildChatBodyOmitsToolStreamWithoutTools(t *testing.T) {
	t.Setenv("CLI2API_SHADOW_INVENT", "1")
	policy.RefreshShadowInvent()
	policy.ResetInvent()
	defer func() {
		t.Setenv("CLI2API_SHADOW_INVENT", "")
		policy.RefreshShadowInvent()
	}()

	withTools, err := buildChatBody(context.Background(), "acct-1", translate.ChatRequest{
		Model:    "GLM-5.2",
		Messages: []translate.ChatMessage{{Role: "user", Content: "weather?"}},
		Tools:    json.RawMessage(`[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}]`),
	}, "GLM-5.2", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if withTools["tool_stream"] != true {
		t.Fatalf("tools present must set tool_stream, got %#v", withTools["tool_stream"])
	}
	// Protocol scaffolding on a rebuilt body: silent fill, no per-request invent.
	for _, ev := range policy.RecentInvent() {
		if ev.Provider == "codearts" && ev.Field == "tool_stream" {
			t.Fatalf("tool_stream must not LogInvent on every tool turn, got %+v", policy.RecentInvent())
		}
	}
	if _, ok := withTools["tools"]; !ok {
		t.Fatal("tools missing")
	}
	// Pass-through: tools present + omitted tool_choice invents nothing.
	if _, ok := withTools["tool_choice"]; ok {
		t.Fatalf("omit must not invent tool_choice: %#v", withTools["tool_choice"])
	}

	explicitAuto, err := buildChatBody(context.Background(), "acct-1", translate.ChatRequest{
		Model:      "GLM-5.2",
		Messages:   []translate.ChatMessage{{Role: "user", Content: "weather?"}},
		Tools:      json.RawMessage(`[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}]`),
		ToolChoice: json.RawMessage(`"auto"`),
	}, "GLM-5.2", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if explicitAuto["tool_choice"] != "auto" {
		t.Fatalf("explicit auto lost: %#v", explicitAuto["tool_choice"])
	}

	objectAuto, err := buildChatBody(context.Background(), "acct-1", translate.ChatRequest{
		Model:      "GLM-5.2",
		Messages:   []translate.ChatMessage{{Role: "user", Content: "weather?"}},
		Tools:      json.RawMessage(`[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}]`),
		ToolChoice: json.RawMessage(`{"type":"auto"}`),
	}, "GLM-5.2", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if objectAuto["tool_choice"] != "auto" {
		t.Fatalf("object auto must pass through as string, got %#v", objectAuto["tool_choice"])
	}

	for _, malformed := range []json.RawMessage{
		json.RawMessage(`"nonsense"`),
		json.RawMessage(`{"type":"any"}`),
		json.RawMessage(`{"type":"function","function":{"name":""}}`),
		json.RawMessage(`{"type":"function","function":{}}`),
		json.RawMessage(`[1]`),
	} {
		body, err := buildChatBody(context.Background(), "acct-1", translate.ChatRequest{
			Model:      "GLM-5.2",
			Messages:   []translate.ChatMessage{{Role: "user", Content: "weather?"}},
			Tools:      json.RawMessage(`[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}]`),
			ToolChoice: malformed,
		}, "GLM-5.2", "", false)
		if err != nil {
			t.Fatalf("malformed %s: %v", malformed, err)
		}
		if got, ok := body["tool_choice"]; ok {
			t.Fatalf("malformed present tool_choice %s must omit, not invent: %#v", malformed, got)
		}
	}

	// No user text → chatIDFor returns ""; omit invents neither cache key nor chat_id.
	emptyAnchor, err := buildChatBody(context.Background(), "acct-1", translate.ChatRequest{
		Model:    "GLM-5.2",
		Messages: []translate.ChatMessage{{Role: "system", Content: "rules only"}},
	}, "GLM-5.2", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := emptyAnchor["prompt_cache_key"]; ok {
		t.Fatalf("empty anchor must not invent prompt_cache_key: %#v", emptyAnchor["prompt_cache_key"])
	}
	if _, ok := emptyAnchor["chat_id"]; ok {
		t.Fatalf("empty anchor must not invent chat_id: %#v", emptyAnchor["chat_id"])
	}
	if _, ok := emptyAnchor["tool_stream"]; ok {
		t.Fatalf("no tools must not invent tool_stream: %#v", emptyAnchor["tool_stream"])
	}
}

func TestChatIDForPrefersConversationOverFirstUser(t *testing.T) {
	ctx := providers.WithConversation(context.Background(), "cc-thread-1")
	first, err := buildChatBody(ctx, "acct-1", translate.ChatRequest{
		Model:    "GLM-5.2",
		Messages: []translate.ChatMessage{{Role: "user", Content: "turn one"}},
	}, "GLM-5.2", "", false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := buildChatBody(ctx, "acct-1", translate.ChatRequest{
		Model: "GLM-5.2",
		Messages: []translate.ChatMessage{
			{Role: "user", Content: "turn one"},
			{Role: "assistant", Content: "ok"},
			{Role: "user", Content: "turn two"},
		},
	}, "GLM-5.2", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if first["prompt_cache_key"] == nil || first["prompt_cache_key"] == "" {
		t.Fatal("conversation-scoped turn must set prompt_cache_key")
	}
	if first["prompt_cache_key"] != second["prompt_cache_key"] {
		t.Fatalf("multi-turn cache key drifted: %#v vs %#v", first["prompt_cache_key"], second["prompt_cache_key"])
	}
	otherAcct, err := buildChatBody(ctx, "acct-2", translate.ChatRequest{
		Model:    "GLM-5.2",
		Messages: []translate.ChatMessage{{Role: "user", Content: "turn one"}},
	}, "GLM-5.2", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if otherAcct["prompt_cache_key"] == first["prompt_cache_key"] {
		t.Fatal("different accounts must not share prompt_cache_key")
	}
	// No conversation → first-user hash; must not equal conversation-scoped id.
	noConv, err := buildChatBody(context.Background(), "acct-1", translate.ChatRequest{
		Model:    "GLM-5.2",
		Messages: []translate.ChatMessage{{Role: "user", Content: "turn one"}},
	}, "GLM-5.2", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if noConv["prompt_cache_key"] == first["prompt_cache_key"] {
		t.Fatal("user-text fallback must differ from conversation-scoped key")
	}
	// System-only + conversation still gets a cache lane.
	systemOnly, err := buildChatBody(ctx, "acct-1", translate.ChatRequest{
		Model:    "GLM-5.2",
		Messages: []translate.ChatMessage{{Role: "system", Content: "rules only"}},
	}, "GLM-5.2", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if systemOnly["prompt_cache_key"] != first["prompt_cache_key"] {
		t.Fatalf("conversation key must apply without user text: %#v", systemOnly["prompt_cache_key"])
	}
}

func TestResolveStoredMaxReasoningHonorsConsoleSetting(t *testing.T) {
	store := &memoryStore{
		payload: mustTestCredential(t),
		setting: accounts.ProviderModelSetting{ReasoningEffort: "max"},
	}
	client := NewClient(store)
	client.rememberCatalog("acct-1", []providers.ModelInfo{{
		NativeModel: "GLM-5.2", PublicModel: "GLM-5.2",
		Capabilities: providers.ModelCapabilities{
			Reasoning: true, ReasoningOptions: []string{"high", "max"}, ReasoningDefault: "high",
			CanDisableThinking: true,
		},
	}}, nil)
	// Pass-through: console stored effort is not invented when the client omits it.
	level, _ := client.resolveLevel(context.Background(), "acct-1", "GLM-5.2", "")
	if level != "" {
		t.Fatalf("must not invent stored reasoning, got %q", level)
	}
}

func mustTestCredential(t *testing.T) []byte {
	t.Helper()
	payload, err := testCredential().Encode()
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func TestImageURLFromPartVariants(t *testing.T) {
	cases := []struct {
		name  string
		block map[string]any
		want  string
	}{
		{"object", map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}}, "https://example.com/a.png"},
		{"string map", map[string]any{"type": "image_url", "image_url": map[string]string{"url": "https://example.com/b.png"}}, "https://example.com/b.png"},
		{"string", map[string]any{"type": "image_url", "image_url": "https://example.com/c.png"}, "https://example.com/c.png"},
		{"anthropic source", map[string]any{"type": "image", "source": map[string]any{"data": "AAAA", "media_type": "image/png"}}, "data:image/png;base64,AAAA"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := imageURLFromPart(test.block); got != test.want {
				t.Fatalf("url = %q, want %q", got, test.want)
			}
		})
	}
}

func TestChatStreamEmitsDeltasAndDone(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != chatPath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(t, w, map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "one"}}}})
		writeSSE(t, w, map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": " two"}, "finish_reason": "stop"}}})
		writeSSE(t, w, map[string]any{"choices": []any{}, "usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 2}})
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	resp, resolved, err := client.ChatStream(context.Background(), "acct-1", translate.ChatRequest{
		Model:    "GLM-5.2",
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	body := string(raw)
	if !strings.Contains(body, `"content":"one"`) || !strings.Contains(body, `"content":" two"`) {
		t.Fatalf("stream body missing content: %s", body)
	}
	if !strings.Contains(body, `"usage":{`) || !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("stream body missing usage/done: %s", body)
	}
	if resolved.ReasoningLevel != "" {
		t.Fatalf("unexpected reasoning level %q", resolved.ReasoningLevel)
	}
}

func TestModelsAndQuota(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/model/builtin":
			_, _ = io.WriteString(w, `{"builtinModels":[{"model_id":"GLM-5.2","model_name":"GLM-5.2","context_window":200000,"max_tokens":131072}]}`)
		case "/v1/agent-center/agents/useragents":
			http.NotFound(w, r)
		case statisticsPath:
			_, _ = io.WriteString(w, `{"end_date":"2026-12-31","package":{"spec_code":"free","package_name_en":"Free"},"metrics":[{"name":"usageTotalPackageCredit","show":true,"package_credit_amount":500,"package_credit_used":100,"package_credit_remain":400,"value":20},{"name":"usageTokenChatMessages","show":true,"usage_token_num":1000,"package_token_amount":10000,"value":10}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)

	models, err := client.Models(context.Background(), "acct-1")
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if len(models) != 1 {
		t.Fatalf("models = %+v", models)
	}
	found := false
	for _, model := range models {
		if model.NativeModel == "GLM-5.2" {
			found = true
			if model.Capabilities.ContextWindow != 200000 || model.Capabilities.MaxOutput != 65536 {
				t.Fatalf("capabilities = %+v", model.Capabilities)
			}
		}
	}
	if !found {
		t.Fatal("GLM-5.2 missing")
	}
	quota, err := client.Quota(context.Background(), "acct-1")
	if err != nil {
		t.Fatalf("Quota: %v", err)
	}
	if quota.Total != 500 || quota.Remaining != 400 || quota.Unit != "积分" {
		t.Fatalf("quota = %+v", quota)
	}
	if len(quota.Windows) != 2 {
		t.Fatalf("windows = %+v", quota.Windows)
	}
}

func TestLoginCallbackAndRefresh(t *testing.T) {
	var refreshed bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case oauthTokensPath:
			if err := r.ParseForm(); err != nil {
				t.Errorf("parse token form: %v", err)
			}
			if r.Form.Get("grant_type") == "refresh_token" {
				refreshed = true
			}
			if r.Header.Get("DPoP") == "" {
				t.Error("token request missing DPoP proof")
			}
			_, _ = io.WriteString(w, `{"user_id":"user-2","user_name":"login-user","domain_id":"domain-2","refresh_token":"refresh-2","credentials":{"access_key_id":"AK2","secret_access_key":"SK2","security_token":"STS2","expiration":"`+time.Now().Add(24*time.Hour).Format(time.RFC3339Nano)+`"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, store := newTestClient(t, server)
	client.stsHost = server.URL
	client.portalHost = server.URL

	session, err := client.StartLogin(context.Background(), "acct-1")
	if err != nil {
		t.Fatalf("StartLogin: %v", err)
	}
	parsed, err := url.Parse(session.AuthURL)
	if err != nil {
		t.Fatal(err)
	}
	port := parsed.Query().Get("port")
	if port == "" {
		t.Fatalf("auth URL has no port: %s", session.AuthURL)
	}
	response, err := http.Get("http://127.0.0.1:" + port + OAuthRedirect + "?code=test-code")
	if err != nil {
		t.Fatalf("callback: %v", err)
	}
	_ = response.Body.Close()
	done, message, err := client.PollLogin(context.Background(), "acct-1")
	if err != nil || !done {
		t.Fatalf("PollLogin = %v, %q, %v", done, message, err)
	}
	credential, err := DecodeCredential(store.payload)
	if err != nil {
		t.Fatal(err)
	}
	if credential.UserID != "user-2" || credential.SecurityToken != "STS2" || !credential.CanRefresh() {
		t.Fatalf("saved credential = %+v", credential)
	}

	expired := credential
	expired.ExpiresAt = time.Now().Add(-time.Hour).Format(time.RFC3339Nano)
	payload, _ := expired.Encode()
	store.payload = payload
	rotated, err := client.credential(context.Background(), "acct-1")
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if !refreshed || rotated.SecurityToken != "STS2" || rotated.RefreshToken != "refresh-2" {
		t.Fatalf("rotated = %+v refreshed=%v", rotated, refreshed)
	}
}

func TestProbeAndCheckin(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case currentUserPath:
			_, _ = io.WriteString(w, `{"user_id":"probe-user","user_name":"probe","domain_id":"probe-domain"}`)
		case creditDeliveryPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{"items":[{"campaignId":1,"title":"Daily","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT","benefitAmount":100,"pendingTotalAmount":100,"extra":{"startTime":"2026-01-01T00:00:00Z","endTime":"2027-01-01T00:00:00Z"}}]}}`)
		case creditClaimPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{"id":"benefit-1","benefitAmount":100}}`)
		case creditConfirmPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)

	health, err := client.Probe(context.Background(), "acct-1")
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !health.Ready || health.UID != "probe-user" {
		t.Fatalf("health = %+v", health)
	}
	result, err := client.Checkin(context.Background(), "acct-1")
	if err != nil {
		t.Fatalf("Checkin: %v", err)
	}
	if result.Status != "success" || result.RewardCredits != 100 {
		t.Fatalf("checkin = %+v", result)
	}
}

func TestCheckinStatusDoesNotTreatNewUserCampaignAsDaily(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != creditDeliveryPath {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"code":0,"data":{"items":[
			{"campaignId":4,"title":"New user","status":"CONFIRMED","claimable":false,"benefitUnit":"CREDIT","extra":{"startTime":"2026-01-01T00:00:00Z","endTime":"2027-01-01T00:00:00Z"}}
		]}}`)
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	client.nowFn = func() time.Time { return time.Date(2026, 11, 24, 4, 0, 0, 0, time.UTC) }

	result, err := client.CheckinStatus(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "skipped" {
		t.Fatalf("a used-up new-user reward must not mean today's daily check-in is done: %+v", result)
	}
}

func TestCheckinStatusDailyClaimIsProvisionalAtDayRollover(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != creditDeliveryPath {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"code":0,"data":{"items":[
			{"campaignId":1,"title":"Daily","status":"CONFIRMED","claimable":false,"benefitUnit":"CREDIT","extra":{"startTime":"2026-01-01T00:00:00Z","endTime":"2027-01-01T00:00:00Z"}}
		]}}`)
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)

	client.nowFn = func() time.Time { return time.Date(2026, 11, 23, 17, 0, 0, 0, time.UTC) } // 01:00 Beijing
	result, err := client.CheckinStatus(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "unknown" {
		t.Fatalf("01:00 answer must be provisional: %+v", result)
	}

	client.nowFn = func() time.Time { return time.Date(2026, 11, 23, 18, 0, 0, 0, time.UTC) } // 02:00 Beijing
	result, err = client.CheckinStatus(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "already" {
		t.Fatalf("02:00 answer must be settled: %+v", result)
	}
}

func TestCheckinReclaimsDailyCampaignAtDayRollover(t *testing.T) {
	claims := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case creditDeliveryPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{"items":[
				{"campaignId":1,"title":"Daily","status":"CONFIRMED","claimable":false,"benefitUnit":"CREDIT","benefitAmount":100,"extra":{"startTime":"2026-01-01T00:00:00Z","endTime":"2027-01-01T00:00:00Z"}}
			]}}`)
		case creditClaimPath:
			claims++
			_, _ = io.WriteString(w, `{"code":0,"data":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	client.nowFn = func() time.Time { return time.Date(2026, 11, 23, 17, 0, 0, 0, time.UTC) } // 01:00 Beijing

	result, err := client.Checkin(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if claims != 1 {
		t.Fatalf("01:00 CONFIRMED daily campaign must be re-claimed once, got %d", claims)
	}
	if result.Status != "unknown" || result.RewardCredits != 0 {
		t.Fatalf("rollover replay must stay unconfirmed and must not be reported as new credits: %+v", result)
	}
}

func TestCheckinClaimsOnlyAutomaticCampaigns(t *testing.T) {
	var claimed []string
	var claimBodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case creditDeliveryPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{"items":[
				{"campaignId":1,"type":"USER_LOGIN","title":"Daily","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT","benefitAmount":100,"pendingTotalAmount":100,"extra":{"startTime":"2026-01-01T00:00:00Z","endTime":"2027-01-01T00:00:00Z"}},
				{"campaignId":2,"type":"STUDENT_CERTIFIED","title":"Student verification","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT","benefitAmount":500,"extra":{"startTime":"2026-01-01T00:00:00Z","endTime":"2027-01-01T00:00:00Z"}}
			]}}`)
		case creditClaimPath:
			claimed = append(claimed, r.URL.Path)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			claimBodies = append(claimBodies, body)
			_, _ = io.WriteString(w, `{"code":0,"data":{"id":"benefit-daily","benefitAmount":100}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	client.nowFn = func() time.Time { return time.Date(2026, 11, 24, 4, 0, 0, 0, time.UTC) }

	result, err := client.Checkin(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "success" || len(claimed) != 1 {
		t.Fatalf("result=%+v claims=%d; student campaign must not be auto-claimed", result, len(claimed))
	}
	if _, ok := claimBodies[0]["idempotentKey"]; ok {
		t.Fatalf("ops claim schema must not grow an idempotentKey: %v", claimBodies[0])
	}
	if got := claimBodies[0]["campaignId"]; got != float64(1) {
		t.Fatalf("campaignId=%v want 1", got)
	}
}

func TestClaimStudentCredit(t *testing.T) {
	var claims []map[string]any
	var confirmations []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case creditDeliveryPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{"items":[
				{"campaignId":1,"type":"USER_LOGIN","title":"Daily","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT","benefitAmount":100},
				{"campaignId":2,"type":"STUDENT_CERTIFIED","title":"Student verification","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT","benefitAmount":4000},
				{"campaignId":3,"type":"STUDENT_CERTIFIED","title":"2026年学生专属福利","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT","benefitAmount":5000}
			]}}`)
		case creditClaimPath:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			claims = append(claims, body)
			_, _ = io.WriteString(w, `{"code":0,"data":{"id":42,"benefitAmount":5000}}`)
		case creditConfirmPath:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			confirmations = append(confirmations, body)
			_, _ = io.WriteString(w, `{"code":0,"data":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	client.nowFn = func() time.Time { return time.Date(2026, 11, 24, 4, 0, 0, 0, time.UTC) }

	result, err := client.ClaimStudentCredit(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "success" || result.RewardCredits != 5000 {
		t.Fatalf("unexpected result: %+v", result)
	}
	if len(claims) != 1 || claims[0]["campaignId"] != float64(3) || claims[0]["channel"] != creditChannel {
		t.Fatalf("monthly student benefit must be the only claim: %+v", claims)
	}
	if len(confirmations) != 1 || confirmations[0]["campaignId"] != float64(3) {
		t.Fatalf("monthly student confirmation mismatch: %+v", confirmations)
	}
}

func TestClaimStudentCreditRejectsUnsafeOrUnavailableCampaigns(t *testing.T) {
	tests := []struct {
		name       string
		items      string
		wantStatus string
		wantError  bool
	}{
		{name: "one-time student verification", items: `{"campaignId":2,"type":"STUDENT_CERTIFIED","title":"Student verification","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT"}`, wantStatus: "skipped"},
		{name: "title without year", items: `{"campaignId":2,"type":"STUDENT_MONTHLY","title":"学生专属福利","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT"}`, wantStatus: "skipped"},
		{name: "wrong year", items: `{"campaignId":2,"type":"STUDENT_MONTHLY","title":"2025年学生专属福利","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT"}`, wantStatus: "skipped"},
		{name: "not claimable", items: `{"campaignId":2,"type":"STUDENT_MONTHLY","title":"2026年学生专属福利","status":"ELIGIBLE","claimable":false,"benefitUnit":"CREDIT"}`, wantStatus: "skipped"},
		{name: "already claimed", items: `{"campaignId":2,"type":"STUDENT_MONTHLY","title":"2026年学生专属福利","status":"CONFIRMED","claimable":false,"benefitUnit":"CREDIT"}`, wantStatus: "already"},
		{name: "not credits", items: `{"campaignId":2,"type":"STUDENT_MONTHLY","title":"2026年学生专属福利","status":"ELIGIBLE","claimable":true,"benefitUnit":"COFFEE"}`, wantStatus: "skipped"},
		{name: "expired", items: `{"campaignId":2,"type":"STUDENT_MONTHLY","title":"2026年学生专属福利","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT","extra":{"endTime":"2025-01-01T00:00:00Z"}}`, wantStatus: "error"},
		{name: "multiple candidates", items: `{"campaignId":2,"type":"STUDENT_MONTHLY","title":"2026年学生专属福利","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT"},{"campaignId":4,"type":"STUDENT_MONTHLY","title":"2026年学生专属福利","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT"}`, wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			claims := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case creditDeliveryPath:
					_, _ = io.WriteString(w, `{"code":0,"data":{"items":[`+test.items+`]}}`)
				case creditClaimPath:
					claims++
					_, _ = io.WriteString(w, `{"code":0,"data":{}}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			client, _ := newTestClient(t, server)
			client.nowFn = func() time.Time { return time.Date(2026, 11, 24, 4, 0, 0, 0, time.UTC) }

			result, err := client.ClaimStudentCredit(context.Background(), "acct-1")
			if (err != nil) != test.wantError {
				t.Fatalf("error=%v wantError=%v", err, test.wantError)
			}
			if !test.wantError && result.Status != test.wantStatus {
				t.Fatalf("status=%q want %q", result.Status, test.wantStatus)
			}
			if claims != 0 {
				t.Fatalf("unsafe campaign triggered %d claims", claims)
			}
		})
	}
}

func TestCheckinTreatsAlreadyClaimedBusinessCodeAsAlready(t *testing.T) {
	confirmations := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case creditDeliveryPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{"items":[
				{"campaignId":1,"type":"USER_LOGIN","title":"Daily","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT","benefitAmount":100,"extra":{"startTime":"2026-01-01T00:00:00Z","endTime":"2027-01-01T00:00:00Z"}}
			]}}`)
		case creditClaimPath:
			_, _ = io.WriteString(w, `{"code":40001,"message":"尚未到达权益刷新时间，暂时无法领取","data":null}`)
		case creditConfirmPath:
			confirmations++
			_, _ = io.WriteString(w, `{"code":0,"data":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	client.nowFn = func() time.Time { return time.Date(2026, 11, 24, 4, 0, 0, 0, time.UTC) }

	result, err := client.Checkin(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "already" || confirmations != 0 {
		t.Fatalf("40001 must be already, not a failure: result=%+v confirmations=%d", result, confirmations)
	}
}

func TestCheckinConfirmsBenefitWhenClaimReturnsID(t *testing.T) {
	confirmations := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case creditDeliveryPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{"items":[
				{"campaignId":1,"type":"USER_LOGIN","title":"Daily","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT","benefitAmount":100,"extra":{"startTime":"2026-01-01T00:00:00Z","endTime":"2027-01-01T00:00:00Z"}}
			]}}`)
		case creditClaimPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{"id":42,"benefitAmount":100}}`)
		case creditConfirmPath:
			confirmations++
			_, _ = io.WriteString(w, `{"code":0,"data":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	client.nowFn = func() time.Time { return time.Date(2026, 11, 24, 4, 0, 0, 0, time.UTC) }

	result, err := client.Checkin(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "success" || result.RewardCredits != 100 || confirmations != 1 {
		t.Fatalf("result=%+v confirmations=%d", result, confirmations)
	}
}

func TestCheckinNewUserOnlyIsNotDailySuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case creditDeliveryPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{"items":[
				{"campaignId":4,"type":"NEW_USER_REGISTER","title":"New user","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT","benefitAmount":100,"extra":{"startTime":"2026-01-01T00:00:00Z","endTime":"2027-01-01T00:00:00Z"}}
			]}}`)
		case creditClaimPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{"id":"new-user-benefit","benefitAmount":100}}`)
		case creditConfirmPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	client.nowFn = func() time.Time { return time.Date(2026, 11, 24, 4, 0, 0, 0, time.UTC) }
	result, err := client.Checkin(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "skipped" || result.RewardCredits != 100 {
		t.Fatalf("new-user reward must not be reported as daily success: %+v", result)
	}
}

func TestCheckinStatusClaimableNewUserDoesNotMakeDailyPending(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != creditDeliveryPath {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"code":0,"data":{"items":[
			{"campaignId":1,"type":"USER_LOGIN","title":"Daily","status":"CONFIRMED","claimable":false,"benefitUnit":"CREDIT","extra":{"startTime":"2026-01-01T00:00:00Z","endTime":"2027-01-01T00:00:00Z"}},
			{"campaignId":4,"type":"NEW_USER_REGISTER","title":"New user","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT","extra":{"startTime":"2026-01-01T00:00:00Z","endTime":"2027-01-01T00:00:00Z"}}
		]}}`)
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	client.nowFn = func() time.Time { return time.Date(2026, 11, 24, 4, 0, 0, 0, time.UTC) }
	result, err := client.CheckinStatus(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "already" {
		t.Fatalf("claimable new-user reward changed daily status: %+v", result)
	}
}

func TestCheckinConfirmFailureIsNotSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case creditDeliveryPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{"items":[
				{"campaignId":1,"type":"USER_LOGIN","title":"Daily","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT","benefitAmount":100,"extra":{"startTime":"2026-01-01T00:00:00Z","endTime":"2027-01-01T00:00:00Z"}}
			]}}`)
		case creditClaimPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{"id":42,"benefitAmount":100}}`)
		case creditConfirmPath:
			http.Error(w, "confirm unavailable", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	client.nowFn = func() time.Time { return time.Date(2026, 11, 24, 4, 0, 0, 0, time.UTC) }
	result, err := client.Checkin(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "error" || result.RewardCredits != 0 || !strings.Contains(result.Message, "confirmation failed") {
		t.Fatalf("confirm failure was reported as success: %+v", result)
	}
}

func TestCheckinConfirmBenefitNotFoundIsNotSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case creditDeliveryPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{"items":[
				{"campaignId":1,"type":"USER_LOGIN","title":"Daily","status":"ELIGIBLE","claimable":true,"benefitUnit":"CREDIT","benefitAmount":100,"extra":{"startTime":"2026-01-01T00:00:00Z","endTime":"2027-01-01T00:00:00Z"}}
			]}}`)
		case creditClaimPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{"id":42,"benefitAmount":100}}`)
		case creditConfirmPath:
			http.Error(w, "benefit not found", http.StatusNotFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	client.nowFn = func() time.Time { return time.Date(2026, 11, 24, 4, 0, 0, 0, time.UTC) }
	result, err := client.Checkin(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "error" || result.RewardCredits != 0 || !strings.Contains(result.Message, "confirmation failed") {
		t.Fatalf("missing benefit was reported as success: %+v", result)
	}
}
func TestCheckinClaimedEmptyResponseDoesNotInventReward(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case creditDeliveryPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{"items":[
				{"campaignId":1,"type":"USER_LOGIN","title":"Daily","status":"CLAIMED","claimable":false,"benefitUnit":"CREDIT","benefitAmount":100,"extra":{"startTime":"2026-01-01T00:00:00Z","endTime":"2027-01-01T00:00:00Z"}}
			]}}`)
		case creditClaimPath:
			_, _ = io.WriteString(w, `{"code":0,"data":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	client.nowFn = func() time.Time { return time.Date(2026, 11, 24, 4, 0, 0, 0, time.UTC) }
	result, err := client.Checkin(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "already" || result.RewardCredits != 0 {
		t.Fatalf("claimed row invented a new reward: %+v", result)
	}
}
func TestImporterAndClassifier(t *testing.T) {
	credential, _ := testCredential().Encode()
	imported, err := PrepareImport(credential)
	if err != nil || !imported.Ready {
		t.Fatalf("PrepareImport = %+v, %v", imported, err)
	}
	if _, err := PrepareImport([]byte(`{"access_key_id":"AK"}`)); err == nil {
		t.Fatal("incomplete import accepted")
	}
	if got := Classify(401, `{"error_msg":"x-auth-token not found"}`); got.Kind != accounts.KindAuth {
		t.Fatalf("401 kind = %q", got.Kind)
	}
	if got := Classify(400, `InferHub.002002009.404 model is not registered`); got.Kind != accounts.KindModelNotAvailable {
		t.Fatalf("model kind = %q", got.Kind)
	}
	if got := Classify(429, `InferHub.4001.429 TPM limit`); got.Kind != accounts.KindRateLimit {
		t.Fatalf("rate kind = %q", got.Kind)
	}
	if got := Classify(400, `InferHub.001001005 request param is invalid`); got.Kind != accounts.KindInvalidRequest {
		t.Fatalf("param kind = %q", got.Kind)
	}
}

func TestQuotaPlaceholderTokenMeterIsNotExceeded(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != statisticsPath {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"end_date":"2026-11-30","package":{"package_name_en":"Trial"},"metrics":[{"name":"usageTokenChatMessages","show":true,"usage_token_num":193,"package_token_amount":1,"value":0},{"name":"usageTotalPackageCredit","show":true,"package_credit_amount":4500,"package_credit_used":0.27,"package_credit_remain":4499.73,"value":0}]}`)
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	quota, err := client.Quota(context.Background(), "acct-1")
	if err != nil {
		t.Fatalf("Quota: %v", err)
	}
	if quota.Total != 4500 || quota.Remaining != 4499.73 {
		t.Fatalf("top-level quota = %+v", quota)
	}
	if quota.PeriodEndDate != "2026-11-30" || quota.ExpiringSoonCredits != nil || quota.ExpiresAt != 0 {
		t.Fatalf("unexpected expiry detail: %+v", quota)
	}
	for _, window := range quota.Windows {
		if window.ResetAt != "" {
			t.Fatalf("%s inherited the plan date as a reset: %q", window.ID, window.ResetAt)
		}
		if window.ID == "usageTokenChatMessages" {
			if window.Total != 0 || window.Exceeded {
				t.Fatalf("placeholder token meter = %+v", window)
			}
		}
	}
}

func TestStatisticsExpiringCredits(t *testing.T) {
	for _, tc := range []struct {
		amount string
		want   float64
		known  bool
	}{
		{"12.34", 12.34, true},
		{"0", 0, true},
		{"null", 0, false},
		{"-1", 0, false},
	} {
		t.Run(tc.amount, func(t *testing.T) {
			raw := `{"end_date":"invalid","metrics":[
				{"name":"usageTotalPackageCredit","show":true,"package_credit_amount":100,"package_credit_expiring_amount":` + tc.amount + `},
				{"name":"usageBonusPackageCredit","show":true,"package_credit_amount":100,"package_credit_expiring_amount":10}
			]}`
			stats, err := parseStatistics([]byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			got := stats.ExpiringSoonCredits
			if stats.PeriodEndDate != "" || (got != nil) != tc.known || (got != nil && *got != tc.want) {
				t.Fatalf("unexpected expiry detail: %+v", stats)
			}
		})
	}
}

func TestModelsFiltersLearnedUnavailable(t *testing.T) {
	credential, _ := testCredential().Encode()
	client := NewClient(&memoryStore{payload: credential})
	client.rememberCatalog("acct-1", []providers.ModelInfo{
		{NativeModel: "good", PublicModel: "good"},
		{NativeModel: "bad", PublicModel: "bad"},
	}, nil)
	client.markModelUnusable("acct-1", "bad")
	models, err := client.Models(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].NativeModel != "good" {
		t.Fatalf("filtered models = %+v", models)
	}
}

func TestCreditModelsRemainWhenBenefitUnavailable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case agentListPath:
			_, _ = io.WriteString(w, `{"agents":[{"agent_id":"agent-1","agent_name":"CodeAgent","is_primary_agent":true,"show_in_ide":true,"alias":{"alias_zh_cn":"智能体"}}]}`)
		case agentDetailPath:
			_, _ = io.WriteString(w, `{"gpts":{"models":[{"model_name":"Normal","model_id":"normal-id","model_parameters":{"model_id":"normal-id","context_window":1000,"max_tokens":100}},{"model_name":"Trial","model_id":"trial-id","model_parameters":{"model_id":"trial-id","context_window":1000,"max_tokens":100,"model_desc":"限时体验"}}]}}`)
		case modelBuiltinPath:
			_, _ = io.WriteString(w, `{"builtinModels":[]}`)
		case benefitClaim:
			_, _ = io.WriteString(w, `{"error_code":"4000","error_msg":"invalid channel, group not found"}`)
		case benefitConfig:
			_, _ = io.WriteString(w, `{"error_code":"4000","error_msg":"invalid channel"}`)
		case statisticsPath:
			_, _ = io.WriteString(w, `{"metrics":[],"model_metrics":[{"model_id":"Trial","model_name":"Trial","model_desc":"限时体验","enable":true}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	models, err := client.Models(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 {
		t.Fatalf("models = %+v", models)
	}
	for _, model := range models {
		if model.NativeModel == "trial-id" && model.DisplayName != "Trial" {
			t.Fatalf("trial display = %+v", model)
		}
	}
}

func TestAdapterSurface(t *testing.T) {
	credential, _ := testCredential().Encode()
	store := &memoryStore{payload: credential}
	client := NewClient(store)
	adapter := client.Adapter()
	for _, capability := range []string{"credential", "login", "chat", "models", "classifier", "import_export", "prober", "checkin"} {
		if !adapter.Supports(capability) {
			t.Fatalf("adapter missing %s", capability)
		}
	}
	var _ providers.CredentialImporter = credentialCodec{}
	var _ providers.ModelCatalogProvider = client
	var _ providers.ProviderChat = client
	var _ providers.AccountProber = client
}

// Issue #562: an embedded InferHub *.400 business error (image content
// rejected) is a request problem, not an outage. It must not fail over across
// every account and cool them down.
func TestClassifyEmbeddedBadRequestCodeIsInvalidRequest(t *testing.T) {
	body := `{"text":"[DONE]","error_code":"InferHub.ModelArts.81001.400","error_msg":"the content of image_url.url field is unsafe"}`
	if got := Classify(http.StatusBadGateway, body); got.Kind != accounts.KindInvalidRequest || got.Status != http.StatusBadRequest {
		t.Fatalf("embedded 400 = %+v", got)
	}
	wrapped := (&upstreamError{Code: "InferHub.ModelArts.81001.400", Msg: "the content of image_url.url field is unsafe"}).Error()
	if got := Classify(http.StatusBadGateway, wrapped); got.Kind != accounts.KindInvalidRequest {
		t.Fatalf("wrapped embedded 400 = %+v", got)
	}
	if got := Classify(http.StatusBadGateway, `{"error_code":"InferHub.002002009.404","error_msg":"model is not registered"}`); got.Kind != accounts.KindModelNotAvailable {
		t.Fatalf("embedded 404 = %+v", got)
	}
}

// TM.00001050 is Huawei's credit-exhausted business error ("您的积分已耗尽").
// It arrives as an HTTP 400 body or as the first SSE data frame. Either form
// must be quota, so the account cools down and the route fails over.
func TestClassifyCreditsExhaustedIsQuota(t *testing.T) {
	body := `{"text":"[DONE]","error_code":"TM.00001050","error_msg":"您的积分已耗尽，请关注活动积分领取活动或者升级套餐。"}`
	for _, status := range []int{http.StatusBadRequest, http.StatusBadGateway, http.StatusOK} {
		got := Classify(status, body)
		if got.Kind != accounts.KindQuota || got.Status != http.StatusPaymentRequired {
			t.Fatalf("status %d = %+v", status, got)
		}
	}
	wrapped := (&upstreamError{Code: "TM.00001050", Msg: "您的积分已耗尽"}).Error()
	if got := Classify(http.StatusBadGateway, wrapped); got.Kind != accounts.KindQuota {
		t.Fatalf("wrapped = %+v", got)
	}
	codeOnly := `{"error_code":"TM.00001050","error_msg":"request failed"}`
	if got := Classify(http.StatusBadRequest, codeOnly); got.Kind != accounts.KindQuota {
		t.Fatalf("code only = %+v", got)
	}
}

func TestPreflightSSECreditsExhaustedIsQuota(t *testing.T) {
	frame := "data:{\"text\":\"[DONE]\",\"error_code\":\"TM.00001050\",\"error_msg\":\"您的积分已耗尽\"}\n"
	_, err := preflightSSE(io.NopCloser(strings.NewReader(frame)))
	var providerErr *providers.Error
	if !errors.As(err, &providerErr) || providerErr.Kind != accounts.KindQuota || providerErr.Status != http.StatusPaymentRequired {
		t.Fatalf("preflight err = %#v", err)
	}
}

func TestPreflightSSEEmbeddedImageRejectionIsInvalidRequest(t *testing.T) {
	frame := "data:{\"text\":\"[DONE]\",\"error_code\":\"InferHub.ModelArts.81001.400\",\"error_msg\":\"the content of image_url.url field is unsafe\"}\n"
	_, err := preflightSSE(io.NopCloser(strings.NewReader(frame)))
	var providerErr *providers.Error
	if !errors.As(err, &providerErr) || providerErr.Kind != accounts.KindInvalidRequest || providerErr.Status != http.StatusBadRequest {
		t.Fatalf("preflight err = %#v", err)
	}
}

func TestForceRefreshReusesPeerRotatedSecurityToken(t *testing.T) {
	rotated := Credential{
		Format: CredentialFormat, AccessKeyID: "AK2", SecretAccessKey: "SK2",
		SecurityToken: "STS2", RefreshToken: "refresh-2",
		ExpiresAt:    time.Now().Add(time.Hour).Format(time.RFC3339Nano),
		CodeVerifier: "verifier", ClientID: "client",
	}
	payload, err := rotated.Encode()
	if err != nil {
		t.Fatal(err)
	}
	store := &memoryStore{payload: payload}
	client := NewClient(store)
	client.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("refresh must not run when peer already rotated the security token")
		return nil, fmt.Errorf("unreachable")
	})}
	got, err := client.forceRefresh(context.Background(), "acc", "STS-old")
	if err != nil {
		t.Fatal(err)
	}
	if got.SecurityToken != "STS2" || got.RefreshToken != "refresh-2" {
		t.Fatalf("got %+v", got)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
