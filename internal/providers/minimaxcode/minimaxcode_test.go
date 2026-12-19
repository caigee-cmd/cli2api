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
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func init() {
	providers.CloudDialGuardExempt.Store(true)
}

func TestValidateEndpointsRejectsMetadataHosts(t *testing.T) {
	prev := acceptTestEndpoint
	acceptTestEndpoint = false
	t.Cleanup(func() { acceptTestEndpoint = prev })

	for _, pair := range [][2]string{
		{"https://169.254.169.254/", ""},
		{"", "https://169.254.169.254/"},
		{"https://metadata.google.internal/", ""},
		{"", "https://metadata.google.internal/"},
	} {
		if err := ValidateEndpoints(pair[0], pair[1]); err == nil {
			t.Fatalf("expected reject for account=%q agent=%q", pair[0], pair[1])
		}
	}
	if err := ValidateEndpoints(sites["cn"].Account, sites["cn"].Agent); err != nil {
		t.Fatalf("official endpoints rejected: %v", err)
	}
	poisoned := Credential{
		AccessToken: "tok", Site: "cn",
		AccountBase: "https://169.254.169.254/", AgentBase: "https://metadata.google.internal/",
	}
	if got := poisoned.accountBase(); got != sites["cn"].Account {
		t.Fatalf("accountBase must fall back, got %q", got)
	}
	if got := poisoned.agentBase(); got != sites["cn"].Agent {
		t.Fatalf("agentBase must fall back, got %q", got)
	}
}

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

func TestChatStreamOmitsInventedFinishReason(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case modelsPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"id":"MiniMax-M3","name":"MiniMax M3"}]}`)
		case messagesPath:
			w.Header().Set("Content-Type", "text/event-stream")
			// Content + message_stop only — no stop_reason on message_delta.
			_, _ = io.WriteString(w, strings.Join([]string{
				"event: message_start",
				`data: {"type":"message_start","message":{"usage":{"input_tokens":1}}}`,
				"",
				"event: content_block_delta",
				`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}`,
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
	text := string(raw)
	if !strings.Contains(text, `"content":"hi"`) {
		t.Fatalf("missing content: %s", text)
	}
	// Pass-through: upstream omit must not invent finish_reason "stop".
	if strings.Contains(text, `"finish_reason"`) {
		t.Fatalf("must not invent finish_reason: %s", text)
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

func TestBuildChatBodyDropsEmptyToolUseName(t *testing.T) {
	req := translate.ChatRequest{
		Model: "MiniMax-M3",
		Messages: []translate.ChatMessage{
			{Role: "user", Content: "run"},
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"call_1","function":{"name":"","arguments":"{}"}},{"id":"call_2","function":{"name":"lookup","arguments":"{}"}}]`)},
		},
	}
	body, err := buildChatBody(req, "MiniMax-M3")
	if err != nil {
		t.Fatal(err)
	}
	messages, _ := body["messages"].([]any)
	var assistant map[string]any
	for _, raw := range messages {
		msg, _ := raw.(map[string]any)
		if msg["role"] == "assistant" {
			assistant = msg
			break
		}
	}
	if assistant == nil {
		t.Fatalf("assistant missing: %#v", body["messages"])
	}
	blocks, _ := assistant["content"].([]any)
	if len(blocks) != 1 {
		t.Fatalf("want one named tool_use, got %#v", blocks)
	}
	block, _ := blocks[0].(map[string]any)
	if block["type"] != "tool_use" || block["name"] != "lookup" {
		t.Fatalf("empty name must be dropped, not invented: %#v", block)
	}
}

func TestAnthropicDecoderTextDeltaGateAndNamelessToolUse(t *testing.T) {
	dec := newAnthropicDecoder()
	deltas, done, err := dec.frame("content_block_delta", `{"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}`)
	if err != nil || done || len(deltas) != 1 || deltas[0].Content != "hi" {
		t.Fatalf("text delta gate: deltas=%+v done=%v err=%v", deltas, done, err)
	}
	deltas, done, err = dec.frame("content_block_delta", `{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"plan"}}`)
	if err != nil || done || len(deltas) != 1 || deltas[0].Reasoning != "plan" {
		t.Fatalf("thinking delta gate: deltas=%+v done=%v err=%v", deltas, done, err)
	}
	// Pass-through: nameless tool_use is dropped (no invented name/id).
	deltas, done, err = dec.frame("content_block_start", `{"type":"content_block_start","content_block":{"type":"tool_use","id":"call_x","name":""}}`)
	if err != nil || done || len(deltas) != 0 {
		t.Fatalf("nameless tool_use must drop: deltas=%+v done=%v err=%v", deltas, done, err)
	}
}

func TestBuildChatBodyDropsEmptyToolResultID(t *testing.T) {
	req := translate.ChatRequest{
		Model: "MiniMax-M3",
		Messages: []translate.ChatMessage{
			{Role: "user", Content: "run"},
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"call_2","function":{"name":"lookup","arguments":"{}"}}]`)},
			{Role: "tool", Content: "orphan-no-id"},
			{Role: "tool", ToolCallID: "call_2", Content: "done"},
		},
	}
	body, err := buildChatBody(req, "MiniMax-M3")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(body)
	if strings.Contains(string(raw), `"tool_use_id":"tool"`) || strings.Contains(string(raw), "orphan-no-id") {
		t.Fatalf("must drop id-less tool_result, not invent id tool: %s", raw)
	}
	if !strings.Contains(string(raw), `"tool_use_id":"call_2"`) {
		t.Fatalf("named tool_result must survive: %s", raw)
	}
}

func TestAnthropicToolChoiceOmitInventsNothing(t *testing.T) {
	req := translate.ChatRequest{
		Model:             "MiniMax-M3",
		Messages:          []translate.ChatMessage{{Role: "user", Content: "hi"}},
		Tools:             json.RawMessage(`[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]`),
		ParallelToolCalls: boolPtr(false),
	}
	body, err := buildChatBody(req, "MiniMax-M3")
	if err != nil {
		t.Fatal(err)
	}
	// Pass-through: omit tool_choice invents neither type:"auto" nor
	// disable_parallel_tool_use when the client only set parallel=false.
	if _, ok := body["tool_choice"]; ok {
		t.Fatalf("omit must not invent tool_choice: %#v", body["tool_choice"])
	}
	if _, ok := body["tools"]; !ok {
		t.Fatal("tools must still be forwarded")
	}
	req.ToolChoice = json.RawMessage(`"auto"`)
	body, err = buildChatBody(req, "MiniMax-M3")
	if err != nil {
		t.Fatal(err)
	}
	choice, _ := body["tool_choice"].(map[string]any)
	if choice["type"] != "auto" || choice["disable_parallel_tool_use"] != true {
		t.Fatalf("explicit auto+parallel=false = %#v", choice)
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
	if outcome.UsageSource != "upstream" || outcome.PromptTokens != 3 || outcome.CompletionTokens != 2 {
		t.Fatalf("usage = %+v", outcome)
	}
	if outcome.CacheReadTokens == nil || *outcome.CacheReadTokens != 7 || outcome.CacheWriteTokens == nil || *outcome.CacheWriteTokens != 4 {
		t.Fatalf("cache usage = %+v", outcome)
	}
}

func TestParseNonStreamOmitsInventedUsageSource(t *testing.T) {
	outcome, err := parseNonStream([]byte(`{"id":"msg-1","model":"MiniMax-M3","stop_reason":"end_turn","content":[{"type":"text","text":"hi"}]}`), "MiniMax-M3")
	if err != nil {
		t.Fatal(err)
	}
	// Pass-through: omit invented usage.source when upstream sent no usage.
	if outcome.UsageSource != "" || outcome.PromptTokens != 0 || outcome.CompletionTokens != 0 {
		t.Fatalf("must not invent usage: source=%q tokens=%d/%d", outcome.UsageSource, outcome.PromptTokens, outcome.CompletionTokens)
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
			"MiniMax-M3":{"name":"M3","attachment":true,"reasoning":true,"tool_call":true,"limit":{"context":512000,"output":128000},"modalities":{"input":["text","image","video"],"output":["text"]},"thinking_config":{"mode":"switchable","default_value":"true"},"variants":{"none-thinking":{"thinking":{"type":"disabled"}},"thinking":{"thinking":{"type":"adaptive"}}}},
			"MiniMax-M3.1-Flash":{"name":"M3.1 Flash","attachment":true,"reasoning":true,"tool_call":true,"limit":{"context":512000,"output":128000},"modalities":{"input":["text","image"],"output":["text"]},"thinking_config":{"mode":"forced_on"},"variants":{"none-thinking":{"thinking":{"type":"disabled"}},"thinking":{"thinking":{"type":"adaptive"}}}}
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
	m3 := models[0].Capabilities
	if !m3.Reasoning || !m3.CanDisableThinking || m3.ReasoningDefault != "none" || strings.Join(m3.ReasoningOptions, ",") != "none,medium" || m3.ReasoningType != "toggle" {
		t.Fatalf("M3 reasoning caps = %+v", m3)
	}
	flash := models[1].Capabilities
	if !flash.Reasoning || flash.CanDisableThinking || flash.ReasoningDefault != "max" || strings.Join(flash.ReasoningOptions, ",") != "low,medium,high,xhigh,max" || flash.ReasoningType != "effort" {
		t.Fatalf("M3.1 reasoning caps = %+v", flash)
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

func TestApplyReasoning(t *testing.T) {
	cases := []struct {
		name       string
		model      string
		req        translate.ChatRequest
		wantLevel  string
		wantThink  string
		wantEffort string
	}{
		{name: "M3 omit invents nothing", model: "MiniMax-M3", wantLevel: "", wantThink: ""},
		{name: "M3 depth request becomes adaptive", model: "MiniMax-M3", req: translate.ChatRequest{ReasoningEffort: json.RawMessage(`"high"`)}, wantLevel: "medium", wantThink: "adaptive"},
		{name: "M3 explicit off", model: "MiniMax-M3", req: translate.ChatRequest{ReasoningEffort: json.RawMessage(`"none"`)}, wantLevel: "none", wantThink: "disabled"},
		{name: "Flash onlyReasoning locks max", model: "MiniMax-M3.1-Flash", wantLevel: "max", wantThink: "adaptive", wantEffort: "max"},
		{name: "Flash low", model: "MiniMax-M3.1-Flash", req: translate.ChatRequest{ReasoningEffort: json.RawMessage(`"low"`)}, wantLevel: "low", wantThink: "adaptive", wantEffort: "low"},
		{name: "Flash none clamps to low", model: "MiniMax-M3.1-Flash", req: translate.ChatRequest{ReasoningEffort: json.RawMessage(`"none"`)}, wantLevel: "low", wantThink: "adaptive", wantEffort: "low"},
		{name: "Flash thinking budget", model: "MiniMax-M3.1-Flash", req: translate.ChatRequest{Thinking: json.RawMessage(`{"type":"enabled","budget_tokens":16384}`)}, wantLevel: "high", wantThink: "adaptive", wantEffort: "high"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := tc.req
			req.Model = tc.model
			req.Messages = []translate.ChatMessage{{Role: "user", Content: "hi"}}
			body, err := buildChatBody(req, tc.model)
			if err != nil {
				t.Fatal(err)
			}
			level := applyReasoning(body, req, staticModelCapabilities(tc.model))
			if level != tc.wantLevel {
				t.Fatalf("level = %q want %q body=%#v", level, tc.wantLevel, body)
			}
			thinking, _ := body["thinking"].(map[string]any)
			if tc.wantThink == "" {
				if _, ok := body["thinking"]; ok {
					t.Fatalf("pass-through must omit thinking, got %#v", body["thinking"])
				}
			} else if thinking["type"] != tc.wantThink {
				t.Fatalf("thinking = %#v", body["thinking"])
			}
			if tc.wantEffort != "" {
				output, _ := body["output_config"].(map[string]any)
				if output["effort"] != tc.wantEffort {
					t.Fatalf("output_config = %#v", body["output_config"])
				}
			} else if _, ok := body["output_config"]; ok {
				t.Fatalf("unexpected output_config = %#v", body["output_config"])
			}
		})
	}
}

func TestChatNonStreamThinking(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case modelsPath:
			_, _ = io.WriteString(w, `{"models":[{"id":"MiniMax-M3","reasoning":true,"thinking_config":{"mode":"switchable"}}]}`)
		case messagesPath:
			body, _ := io.ReadAll(r.Body)
			var payload map[string]any
			_ = json.Unmarshal(body, &payload)
			thinking, _ := payload["thinking"].(map[string]any)
			if thinking["type"] != "adaptive" {
				t.Errorf("thinking body = %#v", payload["thinking"])
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"model":"MiniMax-M3","stop_reason":"end_turn","content":[{"type":"thinking","thinking":"plan"},{"type":"text","text":"answer"}],"usage":{"input_tokens":3,"output_tokens":2,"output_tokens_details":{"thinking_tokens":1}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server.URL, server.URL)
	outcome, err := client.ChatNonStream(context.Background(), "acct-1", translate.ChatRequest{
		Model: "MiniMax-M3", ReasoningEffort: json.RawMessage(`"medium"`),
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Reasoning != "plan" || outcome.Content != "answer" || outcome.ReasoningLevel != "medium" {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestChatStreamReasoning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case modelsPath:
			_, _ = io.WriteString(w, `{"models":[{"id":"MiniMax-M3","reasoning":true,"thinking_config":{"mode":"switchable"}}]}`)
		case messagesPath:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, strings.Join([]string{
				"event: message_start",
				`data: {"type":"message_start","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":4}}}`,
				"",
				"event: content_block_delta",
				`data: {"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"think"}}`,
				"",
				"event: content_block_delta",
				`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}`,
				"",
				"event: message_delta",
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2,"output_tokens_details":{"thinking_tokens":3}}}`,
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
	resp, resolved, err := client.ChatStream(context.Background(), "acct-1", translate.ChatRequest{
		Model: "minimaxcode/MiniMax-M3", ReasoningEffort: json.RawMessage(`"medium"`),
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	if resolved.ReasoningLevel != "medium" {
		t.Fatalf("resolved = %+v", resolved)
	}
	if !strings.Contains(body, `"reasoning_content":"think"`) || !strings.Contains(body, `"content":"hello"`) {
		t.Fatalf("stream reasoning/content missing: %s", body)
	}
	if !strings.Contains(body, `"reasoning_tokens":3`) || !strings.Contains(body, `"finish_reason":"stop"`) {
		t.Fatalf("stream reasoning usage missing: %s", body)
	}
	if strings.Contains(body, "minimaxcode/MiniMax-M3") || !strings.Contains(body, `"model":"MiniMax-M3"`) {
		t.Fatalf("stream model = %s", body)
	}
}

func TestQuotaReadsCredits(t *testing.T) {
	membershipCalled := false
	detailsCalled := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case membershipPath:
			membershipCalled = true
			if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer tok" {
				t.Errorf("membership request method/auth = %s/%q", r.Method, r.Header.Get("Authorization"))
			}
			_, _ = io.WriteString(w, `{"plan_type":1,"plan_name":"Free","subscription_type":"none","expires_at":0,"has_token_plan":false,"op_credit_summary":{"total_remaining_amount":"2599.694","purchased_remaining_amount":"0","free_remaining_amount":"2599.694"},"base_resp":{"status_code":0,"status_msg":"success"}}`)
		case creditDetailsPath:
			detailsCalled = true
			if r.Method != http.MethodGet {
				t.Errorf("credit details method = %s", r.Method)
			}
			_, _ = io.WriteString(w, `{"details":[{"credit_type":2,"granted_amount":"400.00","remaining_amount":"400.00","consumed_amount":"0.00","granted_at_ms":1795914040140,"expire_at_ms":1798473600000},{"credit_type":2,"granted_amount":"2200.00","remaining_amount":"2199.69","consumed_amount":"0.31","granted_at_ms":1795914040140,"expire_at_ms":1798387200000}],"total_count":2,"base_resp":{"status_code":0,"status_msg":"ok"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server.URL, server.URL)
	quota, err := client.Quota(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if !membershipCalled || !detailsCalled {
		t.Fatalf("endpoints called membership=%v details=%v", membershipCalled, detailsCalled)
	}
	if quota.ProviderID != ProviderID || quota.Plan != "Free" || quota.Unit != "积分" {
		t.Fatalf("quota identity = %+v", quota)
	}
	if quota.Remaining != 2599.694 || quota.Total != 2600 || quota.Used != 0.31 {
		t.Fatalf("quota values = %+v", quota)
	}
	if len(quota.Packages) != 2 || quota.ExpiresAt != 1798387200 || quota.ExpiringRemain != 2199.69 {
		t.Fatalf("quota packages = %+v expires=%d expiring=%v", quota.Packages, quota.ExpiresAt, quota.ExpiringRemain)
	}
	if len(quota.Windows) != 1 || quota.Windows[0].Label != "积分余额" || quota.Windows[0].Remaining != 2599.694 {
		t.Fatalf("quota windows = %+v", quota.Windows)
	}
}

func TestQuotaGlobalFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != membershipPath {
			t.Fatalf("unexpected path = %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	client, _ := newTestClient(t, server.URL, server.URL)
	quota, err := client.Quota(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if quota.Plan != "MiniMax Code" || len(quota.Windows) != 1 || quota.Remaining != 0 {
		t.Fatalf("global fallback = %+v", quota)
	}
}

func TestQuotaRefreshesUnauthorizedToken(t *testing.T) {
	membershipCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case membershipPath:
			membershipCalls++
			if membershipCalls == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Header.Get("Authorization") != "Bearer new-token" {
				t.Errorf("retry authorization = %q", r.Header.Get("Authorization"))
			}
			_, _ = io.WriteString(w, `{"plan_name":"Free","op_credit_summary":{"total_remaining_amount":"10"},"base_resp":{"status_code":0}}`)
		case creditDetailsPath:
			_, _ = io.WriteString(w, `{"details":[],"base_resp":{"status_code":0}}`)
		case tokenPath:
			_, _ = io.WriteString(w, `{"access_token":"new-token","refresh_token":"new-refresh","expires_in":3600}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, _ := newTestClient(t, server.URL, server.URL)
	quota, err := client.Quota(context.Background(), "acct-1")
	if err != nil {
		t.Fatal(err)
	}
	if membershipCalls != 2 || quota.Remaining != 10 || quota.Total != 10 {
		t.Fatalf("quota = %+v membershipCalls=%d", quota, membershipCalls)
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

func TestSessionIDForStableAcrossTurns(t *testing.T) {
	first := sessionIDFor("acct-1", "claude-session")
	second := sessionIDFor("acct-1", "claude-session")
	if first == "" || first != second {
		t.Fatalf("stable session = %q / %q", first, second)
	}
	if sessionIDFor("acct-2", "claude-session") == first {
		t.Fatal("different accounts must not share session ids")
	}
	if sessionIDFor("acct-1", "other") == first {
		t.Fatal("different conversations must not share session ids")
	}
	if sessionIDFor("acct-1", "") != "" || sessionIDFor("acct-1", "  ") != "" {
		t.Fatal("empty conversation must not invent a session id")
	}
}

func TestChatStreamReusesStableMavisSession(t *testing.T) {
	var sessions []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case modelsPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"id":"MiniMax-M3","name":"MiniMax M3","tool_call":true}]}`)
		case messagesPath:
			sessions = append(sessions, r.Header.Get("X-Mavis-Session-Id"))
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, _ := newTestClient(t, server.URL, server.URL)
	ctx := providers.WithConversation(context.Background(), "cc-turn-1")
	req := translate.ChatRequest{Model: "MiniMax-M3", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}}
	for i := 0; i < 2; i++ {
		resp, _, err := client.ChatStream(ctx, "acct-1", req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if len(sessions) != 2 || sessions[0] == "" || sessions[0] != sessions[1] {
		t.Fatalf("session headers = %#v", sessions)
	}
	want := sessionIDFor("acct-1", "cc-turn-1")
	if sessions[0] != want {
		t.Fatalf("session = %q want %q", sessions[0], want)
	}

	raw := json.RawMessage(`{"model":"MiniMax-M3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	resp, _, err := client.MessagesStreamRaw(ctx, "acct-1", raw, req, providers.RequestOptions{Model: "MiniMax-M3"})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(sessions) != 3 || sessions[2] != want {
		t.Fatalf("native session headers = %#v want %q", sessions, want)
	}
}

func TestForceRefreshReusesPeerRotatedAccessToken(t *testing.T) {
	store := &memoryStore{account: accounts.Account{Enabled: true}}
	rotated := Credential{
		Format: CredentialFormat, AccessToken: "access-2", RefreshToken: "refresh-2",
		Site: "cn", Region: "cn", ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}
	payload, _ := rotated.Encode()
	store.payload = payload
	client := NewClient(store)
	client.http = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("refresh must not run when peer already rotated the access token")
		return nil, fmt.Errorf("unreachable")
	})}
	got, err := client.forceRefresh(context.Background(), "acc", "access-old")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "access-2" || got.RefreshToken != "refresh-2" {
		t.Fatalf("got %+v", got)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
