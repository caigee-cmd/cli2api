package deveco

import (
	"bytes"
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
)

type memoryStore struct {
	accounts    map[string]accounts.Account
	credentials map[string][]byte
	secrets     map[string]string
	observed    string
}

func (s *memoryStore) Get(_ context.Context, id string) (accounts.Account, error) {
	account, ok := s.accounts[id]
	if !ok {
		return accounts.Account{}, context.Canceled
	}
	return account, nil
}

func (s *memoryStore) LoadCredentialPayload(_ context.Context, accountID string) (string, []byte, error) {
	payload, ok := s.credentials[accountID]
	if !ok {
		return "", nil, context.Canceled
	}
	return CredentialFormat, payload, nil
}

func (s *memoryStore) SaveCredentialPayload(_ context.Context, accountID, format string, payload []byte) error {
	if format != CredentialFormat {
		return context.Canceled
	}
	s.credentials[accountID] = append([]byte(nil), payload...)
	return nil
}

func (s *memoryStore) Observe(_ context.Context, id, remoteUID, status, _, _ string) error {
	s.observed = id + ":" + remoteUID + ":" + status
	return nil
}

func (s *memoryStore) GetSecret(_ context.Context, key string) (string, bool, error) {
	value, ok := s.secrets[key]
	return value, ok, nil
}

func testCredential() Credential {
	return Credential{
		Format:       CredentialFormat,
		JWTToken:     "aaa.bbb.ccc",
		AccessToken:  "access-1",
		RefreshToken: "refresh-1",
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		UserID:       "uid-1",
		UserName:     "tester",
		CountryCode:  "CN",
		IsRealName:   true,
	}
}

func newTestClient(t *testing.T, server *httptest.Server) (*Client, *memoryStore) {
	t.Helper()
	cred, _ := testCredential().Encode()
	store := &memoryStore{
		accounts:    map[string]accounts.Account{"acct": {ID: "acct", Provider: "deveco", ProviderRegion: "cn"}},
		credentials: map[string][]byte{"acct": cred},
		secrets:     map[string]string{},
	}
	client := NewClient(store)
	client.http = server.Client()
	client.baseURL = server.URL
	return client, store
}

func TestCredentialRoundTrip(t *testing.T) {
	credential := testCredential()
	payload, err := credential.Encode()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeCredential(payload)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.AccessToken != "access-1" || decoded.JWTToken != "aaa.bbb.ccc" || decoded.UserID != "uid-1" {
		t.Fatalf("decoded = %+v", decoded)
	}
	if err := ValidateCredential(payload); err != nil {
		t.Fatal(err)
	}
	if err := ValidateCredential([]byte(`{"format":"deveco-oauth-v1"}`)); err == nil {
		t.Fatal("empty credential must be rejected")
	}
	if err := ValidateCredential([]byte(`{"jwt_token":"not-a-jwt"}`)); err == nil {
		t.Fatal("a non three-part jwt must be rejected")
	}
	if !credential.Ready() {
		t.Fatal("credential must be ready")
	}
}

func TestCredentialCamelAliases(t *testing.T) {
	payload := []byte(`{"jwtToken":"aaa.bbb.ccc","accessToken":"a2","refreshToken":"r2","expiresAt":1234,"userId":"u2","userName":"n2"}`)
	credential, err := DecodeCredential(payload)
	if err != nil {
		t.Fatal(err)
	}
	if credential.AccessToken != "a2" || credential.UserID != "u2" || credential.ExpiresAt != 1234 {
		t.Fatalf("camel decode = %+v", credential)
	}
}

func TestNeedsRefresh(t *testing.T) {
	now := time.Now()
	credential := testCredential()
	credential.ExpiresAt = now.Add(time.Minute).Unix()
	if !credential.NeedsRefresh(now) {
		t.Fatal("within the skew must need a refresh")
	}
	credential.ExpiresAt = now.Add(time.Hour).Unix()
	if credential.NeedsRefresh(now) {
		t.Fatal("fresh must not need refresh")
	}
	credential.ExpiresAt = 0
	if credential.NeedsRefresh(now) {
		t.Fatal("no expiry must be used as-is")
	}
}

func TestSessionIdentitySaltsByUID(t *testing.T) {
	s1, c1 := sessionIdentityFor("uid-1", "conv-1")
	s2, c2 := sessionIdentityFor("uid-2", "conv-1")
	if s1 != s2 || c1 == c2 {
		// session must differ across accounts because of the salt
	}
	if s1 == s2 {
		t.Fatalf("session ids must differ across accounts: %q", s1)
	}
	if !strings.HasPrefix(s1, "ses_") || len(s1) > 32 {
		t.Fatalf("session id shape: %q", s1)
	}
	if len(c1) != 32 {
		t.Fatalf("chat id must be 32 hex: %q", c1)
	}
	if again, _ := sessionIdentityFor("uid-1", "conv-1"); again != s1 {
		t.Fatal("same uid + session must be deterministic")
	}
}

func TestSessionIdentityEmptySessionIsRandom(t *testing.T) {
	s1, _ := sessionIdentityFor("uid-1", "")
	s2, _ := sessionIdentityFor("uid-1", "")
	if s1 == s2 {
		t.Fatal("an empty session key must produce a fresh random id")
	}
}

func TestNewTaskIDShape(t *testing.T) {
	id := newTaskID()
	if !strings.HasPrefix(id, "msg_") || len(id) != len("msg_")+26 {
		t.Fatalf("task id shape: %q (len %d)", id, len(id))
	}
}

func TestApplyDevecoHeaders(t *testing.T) {
	h := http.Header{}
	id := turnIdentity{sessionID: "ses_abc", chatID: strings.Repeat("a", 32), taskID: "msg_x"}
	applyDevecoHeaders(h, "tok", id, "uid-1", "acct")
	for _, name := range []string{"Authorization", "Chat-Id", "Session-Id", "x-deveco-session", "x-deveco-task", "x-deveco-client", "x-deveco-project", "x-deveco-agent", "lang", "User-Agent", "X-DevEco-Improvement-Enabled"} {
		if h.Get(name) == "" {
			t.Errorf("missing header %s", name)
		}
	}
	if h.Get("Authorization") != "Bearer tok" {
		t.Errorf("auth = %q", h.Get("Authorization"))
	}
	if got := h.Get("x-deveco-client"); got != "deveco-code@"+clientVersion {
		t.Errorf("x-deveco-client = %q", got)
	}
	if got := h.Get("User-Agent"); got != "deveco/"+clientVersion {
		t.Errorf("User-Agent = %q", got)
	}
	if len(h.Get("x-deveco-project")) != 40 {
		t.Errorf("x-deveco-project length = %d", len(h.Get("x-deveco-project")))
	}
}

func TestNormalizeAffinityID(t *testing.T) {
	if got := normalizeAffinityID("12345678-1234-1234-1234-123456789012"); got != strings.Repeat("12345678123412341234123456789012", 1) {
		t.Fatalf("uuid strip = %q", got)
	}
	if got := normalizeAffinityID("short"); got != "short" {
		t.Fatalf("short = %q", got)
	}
	if got := normalizeAffinityID(strings.Repeat("x", 100)); len(got) != 32 {
		t.Fatalf("long hashed len = %d", len(got))
	}
}

func TestNormalizeClientLanguage(t *testing.T) {
	if normalizeClientLanguage("zh-CN") != "cn" || normalizeClientLanguage("") != "en" || normalizeClientLanguage("fr") != "en" {
		t.Fatal("language map wrong")
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   string
	}{
		{400, `{"error":{"type":"InvalidModel","message":"unknown model"}}`, accounts.KindModelNotAvailable},
		{429, `{"error":{"type":"QueueCapacityExceeded","message":"queue"}}`, accounts.KindRateLimit},
		{400, `{"error":{"type":"CreditExhausted","message":"credits exhausted"}}`, accounts.KindQuota},
		{401, `{"error":{"message":"unauthorized"}}`, accounts.KindAuth},
		{400, `{"error":{"message":"bad request"}}`, accounts.KindInvalidRequest},
		{500, `{"error":{"message":"boom"}}`, accounts.KindUnavailable},
	}
	for _, tc := range cases {
		got := Classify(tc.status, tc.body)
		if got.Kind != tc.want {
			t.Errorf("Classify(%d, %s).Kind = %q, want %q", tc.status, tc.body, got.Kind, tc.want)
		}
	}
}

func TestClassifyQueueCarriesUpstreamQueuedCode(t *testing.T) {
	c := classifyDetailed(429, `{"error":{"type":"QueueCapacityExceeded","message":"queue"}}`)
	if c.Code != providers.CodeUpstreamQueued {
		t.Fatalf("queue code = %q, want %q", c.Code, providers.CodeUpstreamQueued)
	}
	perr := providerErrorFromClassified(c)
	if perr == nil || perr.Code != providers.CodeUpstreamQueued {
		t.Fatalf("provider error = %+v", perr)
	}
}

func TestContextOverflowSSELine(t *testing.T) {
	line := `data: {"error":{"type":"OverLimitRequestBody","code":"400","message":"当前对话达到上下文容量上限"}}`
	got := rewriteContextOverflowSseLine(line)
	if !strings.Contains(got, "context_length_exceeded") {
		t.Fatalf("rewritten line = %s", got)
	}
	if !strings.Contains(got, "invalid_request_error") {
		t.Fatalf("rewritten line missing invalid_request_error: %s", got)
	}
	// Cheap gate: ordinary content deltas stay verbatim (no unmarshal/rewrite).
	clean := `data: {"choices":[{"delta":{"content":"hi"}}]}`
	if rewriteContextOverflowSseLine(clean) != clean {
		t.Fatalf("clean delta must pass through verbatim: %s", rewriteContextOverflowSseLine(clean))
	}
}

func TestWrapOverflowSSERewritesStream(t *testing.T) {
	raw := "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n" +
		"data: {\"error\":{\"type\":\"OverLimitRequestBody\",\"code\":\"400\",\"message\":\"too long\"}}\n" +
		"data: [DONE]\n"
	body := wrapOverflowSSE(io.NopCloser(strings.NewReader(raw)))
	defer body.Close()
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	text := string(got)
	if !strings.Contains(text, `"content":"hi"`) {
		t.Fatalf("clean delta lost: %s", text)
	}
	if !strings.Contains(text, "context_length_exceeded") {
		t.Fatalf("overflow frame not rewritten: %s", text)
	}
}

func TestCollectChatOutcomeOverflow(t *testing.T) {
	raw := "data: {\"error\":{\"type\":\"OverLimitRequestBody\",\"code\":\"400\",\"message\":\"too long\"}}\n"
	_, err := collectChatOutcome(strings.NewReader(raw), "m")
	var perr *providers.Error
	if !errors.As(err, &perr) || perr.Code != "context_length_exceeded" {
		t.Fatalf("err=%v", err)
	}
}

func TestContextOverflowBody(t *testing.T) {
	body := `{"error":{"type":"OverLimitRequestBody","code":"400","message":"too long"}}`
	got := rewriteContextOverflowBody(body)
	if got == "" || !strings.Contains(got, "context_length_exceeded") {
		t.Fatalf("rewritten body = %q", got)
	}
	if m := contextOverflowMessageFromBody(body); m == "" {
		t.Fatal("contextOverflowMessageFromBody empty")
	}
	if got := rewriteContextOverflowBody(`{"error":{"message":"other"}}`); got != "" {
		t.Fatalf("unrelated body must not be rewritten: %q", got)
	}
	if !overflowPayloadMaybe(body) {
		t.Fatal("overflow body must pass the cheap gate")
	}
	if overflowPayloadMaybe(`{"choices":[{"delta":{"content":"hi"}}]}`) {
		t.Fatal("clean chat body must fail the cheap overflow gate")
	}
}

func TestGateSerializesAndQueues(t *testing.T) {
	gate := newAccountGate(gateConfig{concurrency: 1, maxQueue: 1, cooldown: 0})
	out, rel := gate.acquire(context.Background(), "a")
	if out != gateAdmitted {
		t.Fatalf("first acquire = %v", out)
	}
	// Second waits; release the first then it admits.
	done := make(chan gateOutcome, 1)
	go func() {
		o, r := gate.acquire(context.Background(), "a")
		done <- o
		_ = r
	}()
	time.Sleep(10 * time.Millisecond)
	if o, _ := gate.acquire(context.Background(), "a"); o != gateQueueFull {
		t.Fatalf("queue full acquire = %v", o)
	}
	rel()
	select {
	case o := <-done:
		if o != gateAdmitted {
			t.Fatalf("queued acquire = %v", o)
		}
	case <-time.After(time.Second):
		t.Fatal("queued acquire did not resume")
	}
}

func TestGateCooldownDelaysAdmission(t *testing.T) {
	gate := newAccountGate(gateConfig{concurrency: 1, maxQueue: 1, cooldown: 50 * time.Millisecond})
	_, rel := gate.acquire(context.Background(), "a")
	start := time.Now()
	go func() {
		time.Sleep(5 * time.Millisecond)
		rel()
	}()
	o, _ := gate.acquire(context.Background(), "a")
	if o != gateAdmitted {
		t.Fatalf("second acquire = %v", o)
	}
	if time.Since(start) < 50*time.Millisecond {
		t.Fatalf("cooldown was not honored: %v", time.Since(start))
	}
}

func TestGateConfigFromEnv(t *testing.T) {
	t.Setenv("DEVECO_MAX_CONCURRENCY", "2")
	t.Setenv("DEVECO_MAX_QUEUE", "5")
	t.Setenv("DEVECO_QUEUE_COOLDOWN_SEC", "0.5")
	cfg := gateConfigFromEnv()
	if cfg.concurrency != 2 || cfg.maxQueue != 5 || cfg.cooldown != 500*time.Millisecond {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestParseReasoningEfforts(t *testing.T) {
	levels, def := parseReasoningEfforts(json.RawMessage(`"{\"level\":[\"low\",\"high\",\"max\"],\"default\":\"high\"}"`))
	if len(levels) != 3 || def != "high" {
		t.Fatalf("levels=%v def=%q", levels, def)
	}
	levels, def = parseReasoningEfforts(json.RawMessage(`"[\"low\",\"high\"]"`))
	if len(levels) != 2 || def != "" {
		t.Fatalf("array form levels=%v def=%q", levels, def)
	}
}

func TestModelInfoFromConfig(t *testing.T) {
	raw := modelConfigRaw{
		ModelID: "GLM-5.3", ThinkingMode: "on", InputModal: []string{"text"},
		ContextWindow: 170000, Output: json.RawMessage(`"32000"`), ToolCallMode: "tool_calls",
		Reasoning: json.RawMessage(`"{\"level\":[\"low\",\"high\",\"max\"],\"default\":\"high\"}"`),
	}
	info := modelInfoFromConfig(raw)
	if info.NativeModel != "GLM-5.3" || info.Capabilities.ContextWindow != 170000 || info.Capabilities.MaxOutput != 32000 {
		t.Fatalf("info = %+v", info)
	}
	if !info.Capabilities.Reasoning || len(info.Capabilities.ReasoningOptions) != 3 || info.Capabilities.ReasoningDefault != "high" {
		t.Fatalf("reasoning caps = %+v", info.Capabilities)
	}
	if info.Capabilities.Images {
		t.Fatal("GLM-5.3 must not advertise images")
	}
}

func TestStaticFallback(t *testing.T) {
	client := NewClient(&memoryStore{})
	models := client.staticFallback()
	if len(models) != 2 {
		t.Fatalf("static models = %d", len(models))
	}
	if models[0].NativeModel != "GLM-5.3" || models[0].Capabilities.MaxOutput != 32000 {
		t.Fatalf("glm seed = %+v", models[0])
	}
}

func TestCatalogFetchAndBlacklist(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "modelConfig") {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer access-1" {
			t.Errorf("catalog auth = %q", r.Header.Get("Authorization"))
		}
		_, _ = io.WriteString(w, `{"code":200,"body":{"inner_models":[{"task_default_model_map":{"blacklist":"Qwen3_5_397B_A17B_w8a8_single"},"model_configs":[
			{"model_id":"GLM-5.3","thinking_mode":"on","input_modalities":["text"],"context_window":170000,"output":"32000","tool_call_mode":"tool_calls","reasoning_effort":"{\"level\":[\"low\",\"high\",\"max\"],\"default\":\"high\"}"},
			{"model_id":"Qwen3_5_397B_A17B_w8a8_single","thinking_mode":"off","input_modalities":["text","image"],"context_window":32768,"output":8192,"tool_call_mode":"none"}
		]}]}}`)
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	client.http = server.Client()
	models, err := client.Models(context.Background(), "acct")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].NativeModel != "GLM-5.3" {
		t.Fatalf("models = %+v", models)
	}
}

func TestBuildChatBodyNormalizations(t *testing.T) {
	req := translate.ChatRequest{
		Model: "GLM-5.3",
		Messages: []translate.ChatMessage{
			{Role: "developer", Content: "be nice"},
			{Role: "assistant", Content: "think</think>final answer"},
		},
		MaxCompletionTokens: json.RawMessage(`100000`),
		ToolChoice:          json.RawMessage(`{"type":"function","function":{"name":"foo"}}`),
		Tools:               json.RawMessage(`[{"type":"function","function":{"name":"foo"}},{"type":"function","function":{"name":"bar"}}]`),
		ReasoningEffort:     json.RawMessage(`"medium"`),
	}
	caps := providers.ModelCapabilities{MaxOutput: 32000, Reasoning: true, ReasoningOptions: []string{"low", "high", "max"}, ReasoningDefault: "high"}
	obj, level, err := buildChatBody(req, "GLM-5.3", caps)
	if err != nil {
		t.Fatal(err)
	}
	if obj["model"] != "GLM-5.3" || obj["stream"] != true {
		t.Fatalf("model/stream = %v %v", obj["model"], obj["stream"])
	}
	messages := obj["messages"].([]any)
	if messages[0].(map[string]any)["role"] != "system" {
		t.Fatalf("developer role not downgraded: %v", messages[0])
	}
	if messages[1].(map[string]any)["content"] != "final answer" {
		t.Fatalf("think strip failed: %q", messages[1].(map[string]any)["content"])
	}
	if _, ok := obj["max_completion_tokens"]; ok {
		t.Fatal("max_completion_tokens must be gone")
	}
	if n, _ := numberFrom(obj["max_tokens"]); n != 32000 {
		t.Fatalf("max_tokens clamp = %v", obj["max_tokens"])
	}
	if obj["tool_choice"] != "required" {
		t.Fatalf("tool_choice = %v", obj["tool_choice"])
	}
	if len(obj["tools"].([]any)) != 1 {
		t.Fatalf("tools not narrowed: %v", obj["tools"])
	}
	if level != "low" {
		t.Fatalf("level = %q (medium must degrade to the nearest lower declared tier low)", level)
	}
	if obj["reasoning_effort"] != "low" {
		t.Fatalf("reasoning_effort = %v", obj["reasoning_effort"])
	}
	kwargs, _ := obj["chat_template_kwargs"].(map[string]any)
	if kwargs["enable_thinking"] != true {
		t.Fatalf("enable_thinking missing: %v", kwargs)
	}
}

func TestBuildChatBodyUsesCatalogMaximumWhenOutputLimitIsOmitted(t *testing.T) {
	obj, _, err := buildChatBody(translate.ChatRequest{
		Model: "GLM-5.3", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "GLM-5.3", providers.ModelCapabilities{MaxOutput: 32000})
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := numberFrom(obj["max_tokens"]); n != 32000 {
		t.Fatalf("max_tokens=%v, want 32000", obj["max_tokens"])
	}
}

func TestBuildChatBodyOmitsGatewayToolResultFields(t *testing.T) {
	obj, _, err := buildChatBody(translate.ChatRequest{
		Model: "GLM-5.3",
		Messages: []translate.ChatMessage{{
			Role:       "tool",
			ToolCallID: "t1",
			Content:    "caption",
			ToolResultImages: []any{
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}},
			},
			ToolResultIsError: true,
		}},
	}, "GLM-5.3", providers.ModelCapabilities{Tools: true})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "tool_result_images") || strings.Contains(string(raw), "tool_result_is_error") {
		t.Fatalf("gateway-only fields leaked: %s", raw)
	}
	messages := obj["messages"].([]any)
	message := messages[0].(map[string]any)
	parts, ok := message["content"].([]any)
	if !ok || len(parts) < 2 {
		t.Fatalf("vision tool image must fold into content parts: %#v", message["content"])
	}
}

func TestBuildChatBodyLevelNeverUpgrades(t *testing.T) {
	caps := providers.ModelCapabilities{Reasoning: true, ReasoningOptions: []string{"low", "high", "max"}, ReasoningDefault: "high"}
	obj := map[string]any{"reasoning_effort": "xhigh"}
	level := normalizeReasoningEffort(obj, caps)
	if level == "max" || level == "xhigh" {
		t.Fatalf("xhigh must degrade down to high, got %q", level)
	}
	if level != "high" {
		t.Fatalf("degrade result = %q", level)
	}
	obj = map[string]any{"reasoning_effort": "none"}
	level = normalizeReasoningEffort(obj, caps)
	if level != "low" {
		t.Fatalf("below-floor must land on lowest declared, got %q", level)
	}
}

func TestNormalizeToolChoiceUnknownToolOmits(t *testing.T) {
	// Pass-through: unknown forced tool must not invent string "auto"; leave
	// the tools list un-narrowed.
	tools := []any{
		map[string]any{"type": "function", "function": map[string]any{"name": "get_time"}},
	}
	obj := map[string]any{
		"tool_choice": map[string]any{"type": "function", "function": map[string]any{"name": "nope"}},
		"tools":       tools,
	}
	normalizeToolChoice(obj)
	if _, ok := obj["tool_choice"]; ok {
		t.Fatalf("unknown forced tool must omit tool_choice, got %#v", obj["tool_choice"])
	}
	if got, _ := obj["tools"].([]any); len(got) != 1 {
		t.Fatalf("tools must stay un-narrowed: %#v", obj["tools"])
	}
}

func TestNormalizeToolChoiceEmptyFunctionOmits(t *testing.T) {
	// Pass-through: nameless forced choice must not invent string "auto".
	obj := map[string]any{
		"tool_choice": map[string]any{"type": "function", "function": map[string]any{"name": ""}},
		"tools": []any{
			map[string]any{"type": "function", "function": map[string]any{"name": "get_time"}},
		},
	}
	normalizeToolChoice(obj)
	if _, ok := obj["tool_choice"]; ok {
		t.Fatalf("nameless forced choice must omit tool_choice, got %#v", obj["tool_choice"])
	}
}

func TestCollectChatOutcome(t *testing.T) {
	input := strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"hello "}}]}`,
		`data: {"choices":[{"delta":{"reasoning_content":"think"}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call1","function":{"name":"foo","arguments":"{}"}}]}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":4}}`,
		`data: [DONE]`,
	}, "\n")
	outcome, err := collectChatOutcome(strings.NewReader(input), "GLM-5.3")
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Content != "hello " || outcome.Reasoning != "think" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if outcome.PromptTokens != 3 || outcome.CompletionTokens != 4 {
		t.Fatalf("usage = %+v", outcome)
	}
	if len(outcome.ToolCalls) == 0 || !bytes.Contains(outcome.ToolCalls, []byte("foo")) {
		t.Fatalf("tool calls = %s", outcome.ToolCalls)
	}
}
