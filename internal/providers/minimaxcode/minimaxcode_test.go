package minimaxcode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type memoryStore struct {
	mu         sync.Mutex
	payload    []byte
	account    accounts.Account
	observedID string
}

func (s *memoryStore) Get(context.Context, string) (accounts.Account, error) { return s.account, nil }
func (s *memoryStore) LoadCredentialPayload(context.Context, string) (string, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return CredentialFormat, append([]byte(nil), s.payload...), nil
}
func (s *memoryStore) SaveCredentialPayload(_ context.Context, _, _ string, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.payload = append([]byte(nil), payload...)
	return nil
}
func (s *memoryStore) Observe(_ context.Context, _ string, remoteID, _, _, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observedID = remoteID
	return nil
}

func newTestClient(t *testing.T, accountBase, agentBase string) (*Client, *memoryStore) {
	t.Helper()
	store := &memoryStore{account: accounts.Account{Enabled: true}}
	cred := Credential{Format: CredentialFormat, AccessToken: "tok", RefreshToken: "refresh", Site: "cn", AccountBase: accountBase, AgentBase: agentBase, Region: "cn", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	payload, _ := cred.Encode()
	store.payload = payload
	client := NewClient(store)
	client.http = &http.Client{}
	acceptTestEndpoint = true
	return client, store
}

func TestCredentialRoundTrip(t *testing.T) {
	cred := Credential{AccessToken: "access", RefreshToken: "refresh", Site: "global", ExpiresIn: 3600}
	payload, err := cred.Encode()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeCredential(payload)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.AccessToken != "access" || decoded.Site != "global" {
		t.Fatalf("decoded = %+v", decoded)
	}
}

func TestDeviceLoginFlow(t *testing.T) {
	deviceCodeIssued := false
	tokenApproved := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case deviceCodePath:
			deviceCodeIssued = true
			_, _ = io.WriteString(w, `{"device_code":"dev-1","user_code":"ABCD-1234","verification_uri_complete":"https://example.com/device","expires_in":600,"interval":1}`)
		case tokenPath:
			if !tokenApproved {
				_, _ = io.WriteString(w, `{"status":"pending"}`)
				return
			}
			_, _ = io.WriteString(w, `{"access_token":"new-access","refresh_token":"new-refresh","expires_in":3600}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server.URL, server.URL)
	// Login starts against the credential's account base.
	session, err := client.StartLogin(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if session.AuthURL != "https://example.com/device" || session.State != "ABCD-1234" {
		t.Fatalf("session = %+v", session)
	}
	if !deviceCodeIssued {
		t.Fatal("device code endpoint not called")
	}
	done, msg, err := client.PollLogin(context.Background(), "acct-1")
	if err != nil || done {
		t.Fatalf("pending poll: done=%v msg=%q err=%v", done, msg, err)
	}
	if !strings.Contains(msg, "ABCD-1234") {
		t.Fatalf("user code not surfaced: %q", msg)
	}
	tokenApproved = true
	// Force the next poll past the interval gate.
	client.mu.Lock()
	client.logins["acct-1"].lastPolled = time.Time{}
	client.mu.Unlock()
	done, _, err = client.PollLogin(context.Background(), "acct-1")
	if err != nil || !done {
		t.Fatalf("approval poll: done=%v err=%v", done, err)
	}
}

func TestStartLoginUsesAccountRegion(t *testing.T) {
	devicePath := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != deviceCodePath {
			http.NotFound(w, r)
			return
		}
		devicePath = r.URL.Path
		_, _ = io.WriteString(w, `{"device_code":"dev-global","user_code":"GLOB-1234","verification_uri_complete":"https://example.com/global","expires_in":600,"interval":1}`)
	}))
	defer server.Close()

	original := sites["global"]
	sites["global"] = siteConfig{Account: server.URL, Agent: server.URL, Region: "global"}
	defer func() { sites["global"] = original }()

	store := &memoryStore{account: accounts.Account{Enabled: true, ProviderRegion: "global"}}
	client := NewClient(store)
	client.http = &http.Client{}
	acceptTestEndpoint = true
	session, err := client.StartLogin(context.Background(), "acct-global")
	if err != nil {
		t.Fatal(err)
	}
	if devicePath != deviceCodePath || session.State != "GLOB-1234" {
		t.Fatalf("path=%q session=%+v", devicePath, session)
	}
	if state := client.logins["acct-global"]; state == nil || state.site != "global" {
		t.Fatalf("login state = %+v", state)
	}
}

func TestCatalogRefreshesUnauthorizedToken(t *testing.T) {
	catalogCalls := 0
	refreshCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case modelsPath:
			catalogCalls++
			if catalogCalls == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error":{"message":"unauthorized"}}`)
				return
			}
			if r.Header.Get("Authorization") != "Bearer new-token" {
				t.Errorf("retry authorization = %q", r.Header.Get("Authorization"))
			}
			_, _ = io.WriteString(w, `{"models":[{"id":"MiniMax-M3","name":"MiniMax M3"}]}`)
		case tokenPath:
			refreshCalls++
			_, _ = io.WriteString(w, `{"access_token":"new-token","refresh_token":"new-refresh","expires_in":3600}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, _ := newTestClient(t, server.URL, server.URL)
	models, err := client.fetchCatalogModels(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].NativeModel != "MiniMax-M3" || catalogCalls != 2 || refreshCalls != 1 {
		t.Fatalf("models=%+v catalogCalls=%d refreshCalls=%d", models, catalogCalls, refreshCalls)
	}
}

func TestChatStreamNativeModelAndUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case modelsPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"id":"MiniMax-M3","name":"MiniMax M3"}]}`)
		case messagesPath:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, strings.Join([]string{
				"event: message_start",
				`data: {"type":"message_start","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":4}}}`,
				"",
				"event: content_block_delta",
				`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}`,
				"",
				"event: message_delta",
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
				"",
				"event: message_stop",
				`data: {"type":"message_stop"}`,
				"",
			}, "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, _ := newTestClient(t, server.URL, server.URL)
	req := translate.ChatRequest{Model: "minimaxcode/MiniMax-M3", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}}
	resp, _, err := client.ChatStream(context.Background(), "acct-1", req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	if !strings.Contains(body, `"model":"MiniMax-M3"`) || strings.Contains(body, `minimaxcode/MiniMax-M3`) {
		t.Fatalf("stream model leaked or missing: %s", body)
	}
	if !strings.Contains(body, `"content":"hello"`) || !strings.Contains(body, `"finish_reason":"stop"`) {
		t.Fatalf("stream content/finish missing: %s", body)
	}
	if !strings.Contains(body, `"prompt_tokens":10`) || !strings.Contains(body, `"completion_tokens":2`) || !strings.Contains(body, `"total_tokens":12`) || !strings.Contains(body, `"cached_tokens":4`) {
		t.Fatalf("stream usage missing: %s", body)
	}
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("stream missing DONE: %s", body)
	}
}

func TestChatStreamPropagatesErrorEvent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case modelsPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"id":"MiniMax-M3"}]}`)
		case messagesPath:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, strings.Join([]string{
				"event: message_start",
				`data: {"type":"message_start"}`,
				"",
				"event: error",
				`data: {"type":"error","error":{"type":"overloaded_error","message":"upstream busy"}}`,
				"",
			}, "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, _ := newTestClient(t, server.URL, server.URL)
	resp, _, err := client.ChatStream(context.Background(), "acct-1", translate.ChatRequest{Model: "MiniMax-M3", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	if err == nil || !strings.Contains(err.Error(), "overloaded_error: upstream busy") {
		t.Fatalf("stream error = %v", err)
	}
}

func TestChatStreamToolCalls(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case modelsPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"id":"MiniMax-M3"}]}`)
		case messagesPath:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, strings.Join([]string{
				"event: message_start",
				`data: {"type":"message_start"}`,
				"",
				"event: content_block_start",
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"call_1","name":"echo"}}`,
				"",
				"event: content_block_delta",
				`data: {"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{\"value\":\"OK\"}"}}`,
				"",
				"event: content_block_stop",
				`data: {"type":"content_block_stop"}`,
				"",
				"event: message_delta",
				`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":4}}`,
				"",
				"event: message_stop",
				`data: {"type":"message_stop"}`,
				"",
			}, "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, _ := newTestClient(t, server.URL, server.URL)
	resp, _, err := client.ChatStream(context.Background(), "acct-1", translate.ChatRequest{Model: "MiniMax-M3", Messages: []translate.ChatMessage{{Role: "user", Content: "echo"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	if !strings.Contains(body, `"id":"call_1"`) || !strings.Contains(body, `"name":"echo"`) || !strings.Contains(body, `"arguments":"{\"value\":\"OK\"}"`) || !strings.Contains(body, `"finish_reason":"tool_calls"`) {
		t.Fatalf("tool stream = %s", body)
	}
}

func TestBuildChatBodyCarriesSamplingAndToolChoice(t *testing.T) {
	req := translate.ChatRequest{
		Model:               "MiniMax-M3",
		MaxCompletionTokens: json.RawMessage(`1000`),
		Temperature:         json.RawMessage(`0.3`),
		TopP:                json.RawMessage(`0.9`),
		Stop:                json.RawMessage(`["STOP"]`),
		ParallelToolCalls:   boolPtr(false),
		ToolChoice:          json.RawMessage(`{"type":"function","function":{"name":"lookup"}}`),
		Tools:               json.RawMessage(`[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]`),
		Messages: []translate.ChatMessage{
			{Role: "user", Content: "hi"},
			{Role: "tool", ToolCallID: "call-1", ToolResultIsError: true, Content: "boom"},
		},
	}
	body, err := buildChatBody(req, "MiniMax-M3")
	if err != nil {
		t.Fatal(err)
	}
	if body["max_tokens"] != 1000 || body["temperature"] != 0.3 || body["top_p"] != 0.9 {
		t.Fatalf("body = %#v", body)
	}
	stops, ok := body["stop_sequences"].([]string)
	if !ok || len(stops) != 1 || stops[0] != "STOP" {
		t.Fatalf("stop_sequences = %#v", body["stop_sequences"])
	}
	choice, ok := body["tool_choice"].(map[string]any)
	if !ok || choice["type"] != "tool" || choice["name"] != "lookup" || choice["disable_parallel_tool_use"] != true {
		t.Fatalf("tool_choice = %#v", body["tool_choice"])
	}
	messages := body["messages"].([]any)
	toolResult := messages[len(messages)-1].(map[string]any)["content"].([]any)[0].(map[string]any)
	if toolResult["is_error"] != true {
		t.Fatalf("tool result = %#v", toolResult)
	}
}

func TestPollDeviceTokenHandlesRFCErrorCodes(t *testing.T) {
	cases := map[string]pollKind{
		"authorization_pending": pollPending,
		"slow_down":             pollSlowDown,
		"access_denied":         pollDenied,
		"expired_token":         pollExpired,
	}
	for code, want := range cases {
		t.Run(code, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"error":%q}`, code)
			}))
			defer server.Close()
			client := NewClient(&memoryStore{})
			client.http = &http.Client{}
			result, err := client.pollDeviceToken(context.Background(), "acct-1", server.URL, "dev", "verifier", false)
			if err != nil {
				t.Fatal(err)
			}
			if result.Kind != want {
				t.Fatalf("kind = %v want %v", result.Kind, want)
			}
		})
	}
}

func boolPtr(value bool) *bool { return &value }

func TestChatNonStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == modelsPath {
			_, _ = io.WriteString(w, `{"models":[{"id":"MiniMax-M3","name":"MiniMax M3"}]}`)
			return
		}
		if r.URL.Path == messagesPath {
			if r.Header.Get("Authorization") != "Bearer tok" {
				t.Error("missing bearer")
			}
			if r.Header.Get("X-Mavis-Agent-Id") != AgentID {
				t.Error("missing mavis agent header")
			}
			body, _ := io.ReadAll(r.Body)
			var anthropic map[string]any
			if json.Unmarshal(body, &anthropic) != nil {
				t.Error("invalid anthropic body")
			}
			if anthropic["model"] != "MiniMax-M3" {
				t.Errorf("model = %v", anthropic["model"])
			}
			if anthropic["system"] != "be brief" {
				t.Errorf("system = %v", anthropic["system"])
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"msg-1","model":"MiniMax-M3","stop_reason":"end_turn","content":[{"type":"text","text":"hello"}],"usage":{"input_tokens":3,"output_tokens":2,"cache_read_input_tokens":7,"cache_creation_input_tokens":4}}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	client, _ := newTestClient(t, server.URL, server.URL)
	req := translate.ChatRequest{
		Model: "minimaxcode/MiniMax-M3",
		Messages: []translate.ChatMessage{
			{Role: "system", Content: "be brief"},
			{Role: "user", Content: "hi"},
		},
	}
	outcome, err := client.ChatNonStream(context.Background(), "acct-1", req)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Content != "hello" {
		t.Fatalf("content = %q", outcome.Content)
	}
	if outcome.PromptTokens != 3 || outcome.CompletionTokens != 2 {
		t.Fatalf("usage = %+v", outcome)
	}
	if outcome.CacheReadTokens == nil || *outcome.CacheReadTokens != 7 || outcome.CacheWriteTokens == nil || *outcome.CacheWriteTokens != 4 {
		t.Fatalf("cache usage = %+v", outcome)
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		status int
		body   string
		kind   string
	}{
		{401, `{"type":"error","error":{"message":"unauthorized"}}`, accounts.KindAuth},
		{402, `{"error":{"message":"insufficient balance"}}`, accounts.KindQuota},
		{429, `{"error":{"message":"rate limit"}}`, accounts.KindRateLimit},
		{400, `{"type":"error","error":{"message":"invalid params, unknown model 'MiniMax-Nope' (2013)"}}`, accounts.KindModelNotAvailable},
		{500, `boom`, accounts.KindUnavailable},
	}
	for _, tc := range cases {
		got := Classify(tc.status, tc.body)
		if got.Kind != tc.kind {
			t.Errorf("status %d: kind = %q want %q", tc.status, got.Kind, tc.kind)
		}
	}
}

func TestModelsFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"unauthorized"}}`)
	}))
	defer server.Close()
	client, _ := newTestClient(t, server.URL, server.URL)
	models, err := client.Models(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != len(knownModels) {
		t.Fatalf("fallback models = %d", len(models))
	}
}

func TestParseModelsReadsMapCatalog(t *testing.T) {
	raw := []byte(`{
		"version":"1.0",
		"ttlSeconds":300,
		"providers":[{"providerId":"minimax","config":{"models":{
			"MiniMax-M3":{"name":"M3","attachment":true,"reasoning":true,"tool_call":true,"limit":{"context":512000,"output":128000},"modalities":{"input":["text","image","video"],"output":["text"]}},
			"MiniMax-M3.1-Flash":{"name":"M3.1 Flash","attachment":true,"reasoning":true,"tool_call":true,"limit":{"context":512000,"output":128000},"modalities":{"input":["text","image"],"output":["text"]}}
		}}}]
	}`)
	models, err := parseModels(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 {
		t.Fatalf("models = %+v", models)
	}
	// parseModels sorts map keys for a stable catalog order.
	if models[0].NativeModel != "MiniMax-M3" || models[1].NativeModel != "MiniMax-M3.1-Flash" {
		t.Fatalf("model order = %+v", models)
	}
	for _, model := range models {
		if !model.Capabilities.Tools || !model.Capabilities.Images {
			t.Fatalf("capabilities = %+v", model.Capabilities)
		}
		if model.Capabilities.ContextWindow != 512000 || model.Capabilities.MaxOutput != 128000 {
			t.Fatalf("limits = %+v", model.Capabilities)
		}
	}
}

var _ = fmt.Sprintf

func newCheckinTestClient(t *testing.T, agentBase, userID string) (*Client, *memoryStore) {
	t.Helper()
	store := &memoryStore{account: accounts.Account{Enabled: true, RemoteUID: userID}}
	credential := Credential{
		Format:       CredentialFormat,
		AccessToken:  "tok",
		RefreshToken: "refresh",
		Site:         "cn",
		AccountBase:  agentBase,
		AgentBase:    agentBase,
		Region:       "cn",
		UserID:       userID,
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
	}
	payload, err := credential.Encode()
	if err != nil {
		t.Fatal(err)
	}
	store.payload = payload
	client := NewClient(store)
	client.http = &http.Client{}
	acceptTestEndpoint = true
	return client, store
}

func TestCheckinAlreadyToday(t *testing.T) {
	claimCalled := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == signinClaimPath {
			claimCalled = true
			http.Error(w, "claim must not run when today is already signed", http.StatusTeapot)
			return
		}
		if r.URL.Path != signinStatusPath {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Error("missing bearer token")
		}
		if r.Header.Get("yy") == "" || len(r.Header.Get("x-signature")) != 32 || r.Header.Get("x-timestamp") == "" {
			t.Error("missing gateway signature headers")
		}
		if r.URL.Query().Get("user_id") != "u-1" || r.URL.Query().Get("device_platform") != "web" || r.URL.Query().Get("is_desktop") != "1" {
			t.Errorf("unexpected query: %s", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"base_resp":{"status_code":0},"data":{"scene":2,"days":[
			{"day_no":1,"points":100,"status":3,"is_today":false},
			{"day_no":2,"points":200,"status":3,"is_today":false},
			{"day_no":3,"points":400,"status":3,"is_today":true},
			{"day_no":4,"points":500,"status":1,"is_today":false},
			{"day_no":5,"points":500,"status":1,"is_today":false},
			{"day_no":6,"points":500,"status":1,"is_today":false},
			{"day_no":7,"points":500,"status":1,"is_today":false}]}}`)
	}))
	defer server.Close()
	client, _ := newCheckinTestClient(t, server.URL, "u-1")
	result, err := client.Checkin(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "already" || result.RewardCredits != 400 {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(result.Message, "连签 3 天") {
		t.Fatalf("message = %q", result.Message)
	}
	if claimCalled {
		t.Fatal("claim endpoint must not run for an already signed day")
	}
}

func TestCheckinClaimsToday(t *testing.T) {
	claimBody := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case signinStatusPath:
			_, _ = io.WriteString(w, `{"base_resp":{"status_code":0},"data":{"scene":2,"days":[
				{"day_no":1,"points":100,"status":3,"is_today":false},
				{"day_no":2,"points":200,"status":3,"is_today":false},
				{"day_no":3,"points":400,"status":2,"is_today":true},
				{"day_no":4,"points":500,"status":1,"is_today":false},
				{"day_no":5,"points":500,"status":1,"is_today":false},
				{"day_no":6,"points":500,"status":1,"is_today":false},
				{"day_no":7,"points":500,"status":1,"is_today":false}]}}`)
		case signinClaimPath:
			if r.Method != http.MethodPost {
				t.Errorf("claim method = %s", r.Method)
			}
			raw, _ := io.ReadAll(r.Body)
			claimBody = string(raw)
			if len(r.Header.Get("x-signature")) != 32 {
				t.Error("claim missing signature")
			}
			_, _ = io.WriteString(w, `{"base_resp":{"status_code":0},"data":{"claim_id":"c-1","claim_result":1,"day_no":3,"points":400,"expire_at_ms":1795858082691}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newCheckinTestClient(t, server.URL, "u-1")
	result, err := client.Checkin(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "success" || result.RewardCredits != 400 {
		t.Fatalf("result = %+v", result)
	}
	if claimBody != "{}" {
		t.Fatalf("claim body = %q", claimBody)
	}
}

func TestCheckinSkipsWhenDisabled(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != signinStatusPath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"base_resp":{"status_code":0},"data":{"scene":2,"days":[
			{"day_no":1,"points":100,"status":3,"is_today":false},
			{"day_no":2,"points":200,"status":3,"is_today":false},
			{"day_no":3,"points":400,"status":4,"is_today":true},
			{"day_no":4,"points":500,"status":1,"is_today":false},
			{"day_no":5,"points":500,"status":1,"is_today":false},
			{"day_no":6,"points":500,"status":1,"is_today":false},
			{"day_no":7,"points":500,"status":1,"is_today":false}]}}`)
	}))
	defer server.Close()
	client, _ := newCheckinTestClient(t, server.URL, "u-1")
	result, err := client.Checkin(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "skipped" || !strings.Contains(result.Message, "未开放") {
		t.Fatalf("result = %+v", result)
	}
}

func TestCheckinResolvesUserIDFromIdentity(t *testing.T) {
	statusUserID := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case userInfoPath:
			if r.URL.Query().Get("user_id") != "0" {
				t.Errorf("identity user_id = %q", r.URL.Query().Get("user_id"))
			}
			_, _ = io.WriteString(w, `{"base_resp":{"status_code":0},"data":{"userInfo":{"realUserID":"u-9"}}}`)
		case signinStatusPath:
			statusUserID = r.URL.Query().Get("user_id")
			_, _ = io.WriteString(w, `{"base_resp":{"status_code":0},"data":{"scene":2,"days":[
				{"day_no":3,"points":400,"status":3,"is_today":true}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, store := newCheckinTestClient(t, server.URL, "")
	result, err := client.Checkin(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "already" {
		t.Fatalf("result = %+v", result)
	}
	if statusUserID != "u-9" {
		t.Fatalf("status user_id = %q", statusUserID)
	}
	if store.observedID != "u-9" {
		t.Fatalf("observed id = %q", store.observedID)
	}
}

func TestCheckinRefreshesUnauthorizedToken(t *testing.T) {
	statusCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case signinStatusPath:
			statusCalls++
			if statusCalls == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Header.Get("Authorization") != "Bearer new-token" {
				t.Errorf("retry authorization = %q", r.Header.Get("Authorization"))
			}
			_, _ = io.WriteString(w, `{"base_resp":{"status_code":0},"data":{"scene":2,"days":[
				{"day_no":3,"points":400,"status":3,"is_today":true}]}}`)
		case tokenPath:
			_, _ = io.WriteString(w, `{"access_token":"new-token","refresh_token":"new-refresh","expires_in":3600}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newCheckinTestClient(t, server.URL, "u-1")
	result, err := client.Checkin(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "already" || statusCalls != 2 {
		t.Fatalf("result = %+v, status calls = %d", result, statusCalls)
	}
}

func TestEncodeURIComponentMatchesJavaScript(t *testing.T) {
	cases := map[string]string{
		"/minimax-cloud/api/v1/signin/status?device_platform=web&user_id=u-1&lang=zh": "%2Fminimax-cloud%2Fapi%2Fv1%2Fsignin%2Fstatus%3Fdevice_platform%3Dweb%26user_id%3Du-1%26lang%3Dzh",
		"a b!~*'()":   "a%20b!~*'()",
		"timezone=+8": "timezone%3D%2B8",
	}
	for input, want := range cases {
		if got := encodeURIComponent(input); got != want {
			t.Errorf("encodeURIComponent(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestAdapterExposesCheckin(t *testing.T) {
	client, _ := newCheckinTestClient(t, "https://agent.minimax.cn", "u-1")
	if client.Adapter().Checkin == nil {
		t.Fatal("minimaxcode adapter must expose Checkin")
	}
}
