package meta

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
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
			return rejectOverrideHost(parsed.Hostname()) == nil
		}
		return parsed.Scheme == "http" && (parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "localhost")
	}
}

type fakeStore struct {
	mu       sync.Mutex
	accounts map[string]accounts.Account
	creds    map[string][]byte
	secrets  map[string]string
	settings map[string]accounts.ProviderModelSetting
	observed []string
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		accounts: map[string]accounts.Account{},
		creds:    map[string][]byte{},
		secrets:  map[string]string{},
		settings: map[string]accounts.ProviderModelSetting{},
	}
}

func (s *fakeStore) addAccount(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accounts[id] = accounts.Account{ID: id, Provider: ProviderID, ProviderRegion: "global", Enabled: true}
}

func (s *fakeStore) setCredential(id string, credential Credential) {
	payload, err := credential.Encode()
	if err != nil {
		panic(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.creds[id] = payload
}

func (s *fakeStore) Get(_ context.Context, id string) (accounts.Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	account, ok := s.accounts[id]
	if !ok {
		return accounts.Account{}, accounts.ErrAccountNotFound
	}
	return account, nil
}

func (s *fakeStore) LoadCredentialPayload(_ context.Context, id string) (string, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	payload, ok := s.creds[id]
	if !ok {
		return "", nil, accounts.ErrAccountNotFound
	}
	out := make([]byte, len(payload))
	copy(out, payload)
	var format string
	var peek struct {
		Format string `json:"format"`
	}
	_ = json.Unmarshal(payload, &peek)
	format = peek.Format
	return format, out, nil
}

func (s *fakeStore) SaveCredentialPayload(_ context.Context, id, format string, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]byte, len(payload))
	copy(out, payload)
	s.creds[id] = out
	_ = format
	return nil
}

func (s *fakeStore) Observe(_ context.Context, accountID, uid, status, lastError, lastKind string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observed = append(s.observed, accountID+":"+status+":"+uid)
	_ = lastError
	_ = lastKind
	return nil
}

func (s *fakeStore) GetSecret(_ context.Context, key string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.secrets[key]
	return value, ok, nil
}

func (s *fakeStore) GetProviderModelSetting(_ context.Context, provider, model string) (accounts.ProviderModelSetting, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	setting, ok := s.settings[provider+"/"+model]
	if !ok {
		return accounts.ProviderModelSetting{}, errors.New("missing")
	}
	return setting, nil
}

func TestDecodeCredentialCPAShape(t *testing.T) {
	raw := []byte(`{
		"type":"meta",
		"api_key":"mk-test",
		"dca_token":"dca:abc",
		"email":"user@example.com",
		"base_url":"https://api.meta.ai/v1"
	}`)
	cred, err := DecodeCredential(raw)
	if err != nil {
		t.Fatal(err)
	}
	if cred.APIKey != "mk-test" || cred.DCAToken != "dca:abc" || cred.Email != "user@example.com" {
		t.Fatalf("decoded=%+v", cred)
	}
	if !cred.Ready() {
		t.Fatal("expected ready")
	}
	if err := ValidateCredential(raw); err != nil {
		t.Fatal(err)
	}
}

func TestValidateCredentialRejectsMetadataBaseURL(t *testing.T) {
	prev := acceptChatBase
	acceptChatBase = func(parsed *url.URL) bool {
		if parsed == nil || parsed.Host == "" || !strings.EqualFold(parsed.Scheme, "https") {
			return false
		}
		return rejectOverrideHost(parsed.Hostname()) == nil
	}
	t.Cleanup(func() { acceptChatBase = prev })

	for _, raw := range []string{
		`{"format":"key","api_key":"mk-test","base_url":"http://169.254.169.254/"}`,
		`{"format":"key","api_key":"mk-test","base_url":"https://169.254.169.254/"}`,
		`{"format":"key","api_key":"mk-test","base_url":"https://metadata.google.internal/"}`,
	} {
		if err := ValidateCredential([]byte(raw)); err == nil {
			t.Fatalf("expected reject for %s", raw)
		}
	}
	poisoned := Credential{Format: CredentialFormatKey, APIKey: "mk", BaseURL: "https://169.254.169.254/"}
	if got := poisoned.ChatBaseURL(); got != ChatBase {
		t.Fatalf("ChatBaseURL must ignore poisoned override, got %q", got)
	}
}

func TestApplyMintedIgnoresBadBaseURL(t *testing.T) {
	prev := acceptChatBase
	acceptChatBase = func(parsed *url.URL) bool {
		if parsed == nil || parsed.Host == "" || !strings.EqualFold(parsed.Scheme, "https") {
			return false
		}
		return rejectOverrideHost(parsed.Hostname()) == nil
	}
	t.Cleanup(func() { acceptChatBase = prev })

	cred := Credential{Format: CredentialFormatOAuth, APIKey: "old", DCAToken: "dca:x", BaseURL: ChatBase}
	got := applyMinted(cred, mintedKeyResponse{APIKey: "new", BaseURL: "https://169.254.169.254/"}, time.Now())
	if got.APIKey != "new" {
		t.Fatalf("api key = %q", got.APIKey)
	}
	if got.BaseURL != ChatBase {
		t.Fatalf("bad mint base must not persist, got %q", got.BaseURL)
	}
}

func TestClassifyQuotaVsRateLimit(t *testing.T) {
	quotaBody := `{"error":{"code":"rate_limit_exceeded","message":"subscription quota","resets_at":"2026-10-28T12:00:00Z"}}`
	got := Classify(429, quotaBody)
	if got.Kind != accounts.KindQuota {
		t.Fatalf("quota kind=%s", got.Kind)
	}
	plain := Classify(429, `{"error":{"message":"too many requests"}}`)
	if plain.Kind != accounts.KindRateLimit {
		t.Fatalf("rate limit kind=%s", plain.Kind)
	}
}

func validEncryptedContent(payloadLen int) string {
	decoded := make([]byte, metaReasoningSignatureOverheadLen+payloadLen)
	copy(decoded, metaReasoningSignatureHeader)
	for i := len(metaReasoningSignatureHeader); i < len(decoded); i++ {
		decoded[i] = byte('x')
	}
	return base64.RawURLEncoding.EncodeToString(decoded)
}

func TestSanitizeEncryptedContentPassthrough(t *testing.T) {
	enc := validEncryptedContent(1024) // k=0 bucket
	if !IsValidMetaReasoningSignature(enc) {
		t.Fatalf("fixture invalid: %s", enc[:32])
	}
	body, _ := json.Marshal(map[string]any{
		"model": "muse-spark-1.3",
		"input": []any{
			map[string]any{
				"type":              "reasoning",
				"encrypted_content": enc,
			},
		},
	})
	out := sanitizeEncryptedContent(body)
	if !strings.Contains(string(out), enc) {
		t.Fatalf("expected passthrough, got %s", out)
	}
	badBody, _ := json.Marshal(map[string]any{
		"input": []any{map[string]any{"type": "reasoning", "encrypted_content": "not-valid"}},
	})
	cleaned := sanitizeEncryptedContent(badBody)
	if strings.Contains(string(cleaned), "not-valid") {
		t.Fatalf("expected strip, got %s", cleaned)
	}
}

func TestCatalogHasCPAModels(t *testing.T) {
	models := catalogModelInfos()
	if len(models) != 9 {
		t.Fatalf("len=%d", len(models))
	}
	want := map[string]bool{
		"muse-wonder-1.0": true, "muse-spark-1.3": true, "muse-spark-1.1": true,
	}
	for _, m := range models {
		delete(want, m.NativeModel)
	}
	if len(want) != 0 {
		t.Fatalf("missing %#v", want)
	}
}

func TestBuildBodyToolChoiceOmitInventsNothing(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","function":{"name":"get_time","parameters":{"type":"object"}}}]`)
	caps := capsFor("muse-wonder-1.0")
	omitCases := []struct {
		name   string
		choice json.RawMessage
	}{
		{name: "absent", choice: nil},
		{name: "json null", choice: json.RawMessage(`null`)},
		{name: "empty string", choice: json.RawMessage(`""`)},
		{name: "nameless function", choice: json.RawMessage(`{"type":"function","function":{"name":""}}`)},
	}
	for _, tc := range omitCases {
		t.Run(tc.name, func(t *testing.T) {
			body, _, err := buildBody(context.Background(), "acct", translate.ChatRequest{
				Model:      "muse-wonder-1.0",
				Messages:   []translate.ChatMessage{{Role: "user", Content: "hi"}},
				Tools:      tools,
				ToolChoice: tc.choice,
			}, caps)
			if err != nil {
				t.Fatalf("build: %v", err)
			}
			var obj map[string]any
			if err := json.Unmarshal(body, &obj); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if _, ok := obj["tool_choice"]; ok {
				t.Fatalf("omit must not invent tool_choice: %#v", obj["tool_choice"])
			}
		})
	}

	objectAuto, _, err := buildBody(context.Background(), "acct", translate.ChatRequest{
		Model:      "muse-wonder-1.0",
		Messages:   []translate.ChatMessage{{Role: "user", Content: "hi"}},
		Tools:      tools,
		ToolChoice: json.RawMessage(`{"type":"auto"}`),
	}, caps)
	if err != nil {
		t.Fatalf("object auto build: %v", err)
	}
	var autoObj map[string]any
	if err := json.Unmarshal(objectAuto, &autoObj); err != nil {
		t.Fatalf("object auto unmarshal: %v", err)
	}
	if autoObj["tool_choice"] != "auto" {
		t.Fatalf("object auto must pass through as string, got %#v", autoObj["tool_choice"])
	}

	named, _, err := buildBody(context.Background(), "acct", translate.ChatRequest{
		Model:      "muse-wonder-1.0",
		Messages:   []translate.ChatMessage{{Role: "user", Content: "hi"}},
		Tools:      tools,
		ToolChoice: json.RawMessage(`{"type":"function","function":{"name":"get_time"}}`),
	}, caps)
	if err != nil {
		t.Fatalf("named build: %v", err)
	}
	var namedObj map[string]any
	if err := json.Unmarshal(named, &namedObj); err != nil {
		t.Fatalf("named unmarshal: %v", err)
	}
	choice, ok := namedObj["tool_choice"].(map[string]any)
	if !ok || choice["type"] != "function" || choice["name"] != "get_time" {
		t.Fatalf("named tool_choice = %#v", namedObj["tool_choice"])
	}
}

func TestUnknownModelOmitDoesNotInventReasoning(t *testing.T) {
	caps := capsFor("muse-future-9.9")
	if !caps.CanDisableThinking {
		t.Fatal("unknown Muse fallback must allow disable so omit stays omit")
	}
	if locked := providers.LockedReasoningDefault(caps); locked != "" {
		t.Fatalf("LockedReasoningDefault invents %q on unknown omit", locked)
	}
	body, resolved, err := buildBody(context.Background(), "acct", translate.ChatRequest{
		Model:    "muse-future-9.9",
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, caps)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.ReasoningLevel != "" {
		t.Fatalf("resolved invents reasoning %q", resolved.ReasoningLevel)
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatal(err)
	}
	if _, ok := obj["reasoning"]; ok {
		t.Fatalf("omit must not invent reasoning: %#v", obj["reasoning"])
	}
}

func TestPromptCacheKeyConversationScoped(t *testing.T) {
	accountOnly := sessionIDFor(context.Background(), "acct-1")
	if accountOnly == "" {
		t.Fatal("account-scoped prompt_cache_key required")
	}
	ctx := providers.WithConversation(context.Background(), "muse-thread")
	withConv := sessionIDFor(ctx, "acct-1")
	if withConv == "" || withConv == accountOnly {
		t.Fatalf("conversation-scoped = %q account-only = %q", withConv, accountOnly)
	}

	req, err := translate.ParseNativeResponses([]byte(`{"model":"muse-wonder-1.0","input":"hi","stream":false}`))
	if err != nil {
		t.Fatal(err)
	}
	body, _, err := buildNativeBody(ctx, "acct-1", req, providers.RequestOptions{}, capsFor("muse-wonder-1.0"))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got["prompt_cache_key"] != withConv {
		t.Fatalf("prompt_cache_key = %#v want %q", got["prompt_cache_key"], withConv)
	}

	reqKeep, err := translate.ParseNativeResponses([]byte(`{"model":"muse-wonder-1.0","input":"hi","prompt_cache_key":"caller-key","stream":false}`))
	if err != nil {
		t.Fatal(err)
	}
	kept, _, err := buildNativeBody(ctx, "acct-1", reqKeep, providers.RequestOptions{}, capsFor("muse-wonder-1.0"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(kept, &got); err != nil {
		t.Fatal(err)
	}
	if got["prompt_cache_key"] != "caller-key" {
		t.Fatalf("caller prompt_cache_key overwritten: %#v", got["prompt_cache_key"])
	}

	chatBody, _, err := buildBody(ctx, "acct-1", translate.ChatRequest{
		Model: "muse-wonder-1.0", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, capsFor("muse-wonder-1.0"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(chatBody, &got); err != nil {
		t.Fatal(err)
	}
	if got["prompt_cache_key"] != withConv {
		t.Fatalf("chat rebuild prompt_cache_key = %#v want %q", got["prompt_cache_key"], withConv)
	}
}

func TestBuildNativeBodyKeepsCallerSystem(t *testing.T) {
	req, err := translate.ParseNativeResponses([]byte(`{
		"model":"muse-wonder-1.0",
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
	body, _, err := buildNativeBody(context.Background(), "acct", req, providers.RequestOptions{Model: "muse-wonder-1.0"}, capsFor("muse-wonder-1.0"))
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["instructions"] != "keep?" {
		t.Fatalf("caller instructions must pass through: %#v", got["instructions"])
	}
	input, _ := got["input"].([]any)
	if len(input) != 2 {
		t.Fatalf("system input must pass through: %#v", input)
	}
}

func TestChatStreamHeadersAndPath(t *testing.T) {
	var gotUA, gotClient, gotAuth, gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotClient = r.Header.Get("X-Client-Id")
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"hi\"}]}]}}\n\n"))
	}))
	defer server.Close()

	store := newFakeStore()
	store.addAccount("a1")
	store.setCredential("a1", Credential{
		Format:  CredentialFormatKey,
		APIKey:  "mk-secret",
		BaseURL: server.URL,
	})
	client := NewClient(store)

	resp, _, err := client.ChatStream(context.Background(), "a1", translate.ChatRequest{
		Model:    "muse-spark-1.3",
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if gotPath != "/responses" {
		t.Fatalf("path=%s", gotPath)
	}
	if gotUA != ChatUserAgent || gotClient != ClientIDHeader || gotAuth != "Bearer mk-secret" {
		t.Fatalf("ua=%q client=%q auth=%q", gotUA, gotClient, gotAuth)
	}
}

func TestDeviceLoginMintFlow(t *testing.T) {
	var mu sync.Mutex
	step := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/oidc/device/authorization/"):
			_ = r.ParseForm()
			if r.Form.Get("client_id") != ClientID {
				t.Errorf("client_id=%s", r.Form.Get("client_id"))
			}
			if r.Header.Get("User-Agent") != AuthUserAgent {
				t.Errorf("auth ua=%s", r.Header.Get("User-Agent"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"user_code":"ABCD","device_code":"dev","verification_uri":"https://auth.meta.com/device","verification_uri_complete":"https://auth.meta.com/device?user_code=ABCD","expires_in":600,"interval":1}`))
		case strings.HasSuffix(r.URL.Path, "/oidc/device/token/"):
			step++
			w.Header().Set("Content-Type", "application/json")
			if step < 2 {
				_, _ = w.Write([]byte(`{"error":"authorization_pending"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"dca:token","token_type":"bearer","expires_in":3600}`))
		case strings.HasSuffix(r.URL.Path, "/muse-code/key"):
			if r.Header.Get("Authorization") != "Bearer dca:token" {
				t.Errorf("mint auth=%s", r.Header.Get("Authorization"))
			}
			if r.Header.Get("User-Agent") != AuthUserAgent {
				t.Errorf("mint ua=%s", r.Header.Get("User-Agent"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"api_key":"mk-minted","base_url":"https://api.meta.ai/v1","user_email":"u@x.com","user_full_name":"U","subs_tier_name":"pro","is_subs_active":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	store := newFakeStore()
	store.addAccount("a1")
	client := NewClient(store)
	client.authHost = server.URL
	client.mintURL = server.URL + "/muse-code/key"

	now := time.Date(2026, 10, 28, 0, 0, 0, 0, time.UTC)
	client.nowFn = func() time.Time { return now }

	session, err := client.StartLogin(context.Background(), "a1")
	if err != nil {
		t.Fatal(err)
	}
	if session.State != "ABCD" || session.AuthURL == "" {
		t.Fatalf("session=%+v", session)
	}
	// First poll: pending
	done, msg, err := client.PollLogin(context.Background(), "a1")
	if err != nil || done {
		t.Fatalf("pending: done=%v err=%v msg=%s", done, err, msg)
	}
	// Advance past pollFloor so the second poll hits the token endpoint.
	now = now.Add(6 * time.Second)
	done, _, err = client.PollLogin(context.Background(), "a1")
	if err != nil || !done {
		t.Fatalf("success: done=%v err=%v", done, err)
	}
	cred, err := client.loadCredential(context.Background(), "a1")
	if err != nil {
		t.Fatal(err)
	}
	if cred.APIKey != "mk-minted" || cred.DCAToken != "dca:token" || cred.Email != "u@x.com" {
		t.Fatalf("cred=%+v", cred)
	}
}

func TestAdapterSurface(t *testing.T) {
	client := NewClient(newFakeStore())
	adapter := client.Adapter()
	if adapter.ID != ProviderID {
		t.Fatalf("id=%s", adapter.ID)
	}
	if adapter.StreamFormat != providers.StreamFormatResponses {
		t.Fatalf("stream format=%v", adapter.StreamFormat)
	}
	if adapter.NativeResponses == nil || adapter.Login == nil || adapter.Chat == nil {
		t.Fatal("missing capabilities")
	}
}

func TestMuseAliasResolves(t *testing.T) {
	if got := accounts.NormalizeProviderFamily("muse"); got != "meta" {
		t.Fatalf("normalize=%s", got)
	}
	d, ok := providers.Get("muse")
	if !ok || d.ID != "meta" {
		t.Fatalf("get muse=%v ok=%v", d.ID, ok)
	}
}

func TestAccountProxyOverridesGlobal(t *testing.T) {
	store := newFakeStore()
	store.addAccount("a1")
	store.mu.Lock()
	account := store.accounts["a1"]
	account.ProxyURL = "http://account-proxy.example:8080"
	store.accounts["a1"] = account
	store.secrets["proxy_url"] = "http://global-proxy.example:8080"
	store.mu.Unlock()

	client := NewClient(store)
	got, err := client.effectiveProxy(context.Background(), "a1")
	if err != nil {
		t.Fatal(err)
	}
	if got != "http://account-proxy.example:8080" {
		t.Fatalf("effectiveProxy=%q", got)
	}

	httpClient, err := client.httpClient(context.Background(), "a1")
	if err != nil {
		t.Fatal(err)
	}
	transport, ok := providers.UnwrapTransport(httpClient.Transport).(*http.Transport)
	if !ok || transport.Proxy == nil {
		t.Fatalf("transport=%#v", httpClient.Transport)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://api.meta.ai/", nil)
	proxyURL, err := transport.Proxy(req)
	if err != nil || proxyURL == nil || proxyURL.String() != "http://account-proxy.example:8080" {
		t.Fatalf("proxy=%v err=%v", proxyURL, err)
	}
}

func TestEffectiveProxyGetFailureNotSwallowed(t *testing.T) {
	store := newFakeStore()
	client := NewClient(store)
	if _, err := client.effectiveProxy(context.Background(), "missing"); err == nil {
		t.Fatal("expected account lookup error")
	}
}

func TestAggregateOmitsInventedFinishReason(t *testing.T) {
	sse := strings.Join([]string{
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"hi"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":1,"output_tokens":1},"output":[]}}`,
		``,
	}, "\n")
	outcome, err := aggregate(strings.NewReader(sse), "llama-4")
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Content != "hi" {
		t.Fatalf("content=%q", outcome.Content)
	}
	// Pass-through: Responses completed must not invent finish_reason "stop".
	if outcome.FinishReason != "" {
		t.Fatalf("must not invent finish_reason: %q", outcome.FinishReason)
	}
	if outcome.UsageSource != "upstream" || outcome.PromptTokens != 1 || outcome.CompletionTokens != 1 {
		t.Fatalf("present usage must pass through: source=%q tokens=%d/%d", outcome.UsageSource, outcome.PromptTokens, outcome.CompletionTokens)
	}
}

func TestAggregateOmitsInventedUsageSource(t *testing.T) {
	sse := strings.Join([]string{
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"hi"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[]}}`,
		``,
	}, "\n")
	outcome, err := aggregate(strings.NewReader(sse), "llama-4")
	if err != nil {
		t.Fatal(err)
	}
	// Pass-through: omit invented usage.source when Responses sent no usage.
	if outcome.UsageSource != "" || outcome.PromptTokens != 0 || outcome.CompletionTokens != 0 {
		t.Fatalf("must not invent usage: source=%q tokens=%d/%d", outcome.UsageSource, outcome.PromptTokens, outcome.CompletionTokens)
	}
}

func TestRewriteStreamOmitsInventedFinishReason(t *testing.T) {
	sse := strings.Join([]string{
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"hi"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":1,"output_tokens":1},"output":[]}}`,
		``,
	}, "\n")
	stream, err := rewriteStream(strings.NewReader(sse), "llama-4")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(stream.Reader)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.Contains(text, `"content":"hi"`) {
		t.Fatalf("missing content: %s", text)
	}
	if strings.Contains(text, `"finish_reason":"stop"`) {
		t.Fatalf("must not invent finish_reason stop: %s", text)
	}
}

func TestResponsesTextDeltaPayloadGate(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		text    bool
		reason  bool
	}{
		{"text tight", `{"type":"response.output_text.delta","delta":"hi"}`, true, false},
		{"text spaced", `{"type": "response.output_text.delta","delta":"hi"}`, true, false},
		{"reasoning summary", `{"type":"response.reasoning_summary_text.delta","delta":"think"}`, false, true},
		{"reasoning text", `{"type":"response.reasoning_text.delta","delta":"think"}`, false, true},
		{"completed", `{"type":"response.completed","response":{}}`, false, false},
		{"tool args", `{"type":"response.function_call_arguments.delta","delta":"{"}`, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := responsesTextDeltaPayload(tc.payload); got != tc.text {
				t.Fatalf("responsesTextDeltaPayload=%v want %v", got, tc.text)
			}
			if got := responsesReasoningDeltaPayload(tc.payload); got != tc.reason {
				t.Fatalf("responsesReasoningDeltaPayload=%v want %v", got, tc.reason)
			}
		})
	}
	if d, ok := responsesPlainDelta(`{"type":"response.output_text.delta","delta":"hi"}`); !ok || d != "hi" {
		t.Fatalf("responsesPlainDelta=%q ok=%v", d, ok)
	}
}
