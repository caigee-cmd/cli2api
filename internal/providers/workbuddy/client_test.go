package workbuddy

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/policy"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type memStore struct {
	mu         sync.Mutex
	items      map[string][]byte
	region     string
	observed   []string
	lastKind   string
	lastStatus string
	settings   map[string]accounts.ProviderModelSetting

	accountProxyURL string
	secretValue     string
	secretFound     bool
	secretErr       error
	secretCalls     int
}

func (s *memStore) Get(ctx context.Context, id string) (accounts.Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	region := s.region
	if region == "" {
		region = "cn"
	}
	return accounts.Account{ID: id, Provider: "workbuddy", ProviderRegion: region, ProxyURL: s.accountProxyURL}, nil
}
func (s *memStore) GetSecret(ctx context.Context, key string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.secretCalls++
	if s.secretErr != nil {
		return "", false, s.secretErr
	}
	return s.secretValue, s.secretFound, nil
}
func (s *memStore) LoadCredentialPayload(ctx context.Context, accountID string) (string, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	payload, ok := s.items[accountID]
	if !ok {
		return "", nil, accounts.ErrAccountNotFound
	}
	return CredentialFormat, append([]byte(nil), payload...), nil
}
func (s *memStore) SaveCredentialPayload(ctx context.Context, accountID, format string, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.items == nil {
		s.items = map[string][]byte{}
	}
	s.items[accountID] = append([]byte(nil), payload...)
	return nil
}
func (s *memStore) Observe(ctx context.Context, id, remoteUID, status, lastError, lastKind string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observed = append(s.observed, id)
	s.lastStatus = status
	s.lastKind = lastKind
	return nil
}
func (s *memStore) GetProviderModelSetting(ctx context.Context, provider, modelID string) (accounts.ProviderModelSetting, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settings == nil {
		return accounts.ProviderModelSetting{}, nil
	}
	return s.settings[modelID], nil
}

func newTestClient(t *testing.T, handler http.Handler) (*Client, *memStore) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	store := &memStore{}
	client := NewClient(store)
	client.http = server.Client()
	// Point every base at the test server by overriding constants per request:
	// the client derives bases from credential domain, so use a transport rewriter.
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}
	return client, store
}

type rewriteTransport struct {
	server string
	round  http.RoundTripper
}

func (t rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.URL.Scheme = "http"
	req.URL.Host = strings.TrimPrefix(t.server, "http://")
	if t.round == nil {
		return http.DefaultTransport.RoundTrip(req)
	}
	return t.round.RoundTrip(req)
}

const (
	chatSSE = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"O\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"K\",\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"get_time\",\"arguments\":\"{}\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n" +
		"data: [DONE]\n\n"
)

func TestLoginStatePollAndStore(t *testing.T) {
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case pathAuthState:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"state": "s1", "authUrl": "https://auth.example"}})
		case pathAuthToken:
			if r.URL.Query().Get("state") != "s1" {
				t.Fatalf("state=%s", r.URL.Query().Get("state"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"accessToken": "at", "refreshToken": "rt", "expiresIn": 3600, "domain": "codebuddy.cn",
			}})
		case pathAuthAccount:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"uid": "u1", "enterpriseId": "e1", "nickname": "Tester",
			}})
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	session, err := client.StartLogin(context.Background(), "acc1")
	if err != nil || session.State != "s1" || session.AuthURL == "" {
		t.Fatalf("session=%+v err=%v", session, err)
	}
	done, _, err := client.PollLogin(context.Background(), "acc1")
	if err != nil || !done {
		t.Fatalf("done=%v err=%v", done, err)
	}
	format, payload, err := store.LoadCredentialPayload(context.Background(), "acc1")
	if err != nil || format != CredentialFormat {
		t.Fatalf("format=%s err=%v", format, err)
	}
	credential, err := DecodeCredential(payload)
	if err != nil || credential.UID != "u1" || credential.EnterpriseID != "e1" || credential.AccessToken != "at" {
		t.Fatalf("credential=%+v err=%v", credential, err)
	}
	if !credential.Ready() {
		t.Fatal("credential with uid and token must be ready")
	}
}

// Regression: WorkBuddy rotates refresh tokens, so concurrent near-expiry
// callers must share one refresh round-trip. A second exchange with the
// consumed token reads as session-dead and disables the account.
func TestConcurrentCredentialRefreshSingleFlights(t *testing.T) {
	expiring := Credential{
		AccessToken: "at", RefreshToken: "rt", UID: "u1",
		Domain: DomainCN, ExpiresAt: time.Now().Unix(),
	}
	payload, _ := expiring.Encode()
	var refreshCalls int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathTokenRefresh {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		atomic.AddInt32(&refreshCalls, 1)
		time.Sleep(25 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"accessToken": "at2", "refreshToken": "rt2", "expiresIn": 7200, "domain": DomainCN,
			},
		})
	}))
	store.items = map[string][]byte{"acc1": payload}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			credential, err := client.credential(context.Background(), "acc1")
			if err != nil {
				t.Errorf("goroutine %d: %v", slot, err)
				return
			}
			if credential.AccessToken != "at2" || credential.RefreshToken != "rt2" {
				t.Errorf("goroutine %d got stale credential %+v", slot, credential)
			}
		}(i)
	}
	wg.Wait()
	if got := atomic.LoadInt32(&refreshCalls); got != 1 {
		t.Fatalf("refresh calls=%d, want 1: the rotated refresh token is single-use", got)
	}
}

func TestChatNonStreamAggregatesToolsAndReasoning(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathProductConfig {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"models": []map[string]any{{"id": "glm-5.2", "name": "GLM", "maxInputTokens": 128000}},
				"agents": []map[string]any{{"name": "cli", "models": []string{"glm-5.2"}}},
			}})
			return
		}
		if r.URL.Path != pathChat {
			t.Fatalf("path=%s", r.URL.Path)
		}
		if r.Header.Get("X-Product") != "SaaS" || r.Header.Get("Authorization") != "Bearer at" ||
			r.Header.Get("X-User-Id") != "u1" || r.Header.Get("User-Agent") != UserAgent {
			t.Fatalf("headers missing required identity: %+v", r.Header)
		}
		if r.Header.Get("X-Refresh-Token") != "" {
			t.Fatal("chat request must never carry the refresh token")
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["stream"] != true {
			t.Fatalf("stream=%v, upstream requires true", body["stream"])
		}
		messages, _ := body["messages"].([]any)
		if len(messages) < 2 {
			t.Fatalf("messages=%v", body["messages"])
		}
		first, _ := messages[0].(map[string]any)
		if first["role"] != "system" {
			t.Fatalf("global/CN chat requires a leading system slot, got %v", body["messages"])
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(chatSSE))
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}

	out, err := client.ChatNonStream(context.Background(), "acc1", translate.ChatRequest{
		Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Content != "OK" || out.FinishReason != "tool_calls" || out.PromptTokens != 3 {
		t.Fatalf("outcome=%+v", out)
	}
	if !strings.Contains(string(out.ToolCalls), "get_time") {
		t.Fatalf("tool calls=%s", out.ToolCalls)
	}
}

func TestChatNonStreamStalledCollectFailsStreamIdle(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathProductConfig {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"models": []map[string]any{{"id": "glm-5.2", "name": "GLM", "maxInputTokens": 128000}},
				"agents": []map[string]any{{"name": "cli", "models": []string{"glm-5.2"}}},
			}})
			return
		}
		if r.URL.Path != pathChat {
			t.Fatalf("path=%s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"partial"}}]}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}
	client.streamIdleTimeout = 60 * time.Millisecond

	started := time.Now()
	_, err := client.ChatNonStream(context.Background(), "acc1", translate.ChatRequest{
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

func TestChatNonStreamSendsSingleAndMultiTurnHistories(t *testing.T) {
	tests := []struct {
		name          string
		messages      []translate.ChatMessage
		wantRoles     string
		wantToolCalls int
		wantToolID    string
	}{
		{
			name:      "single turn",
			messages:  []translate.ChatMessage{{Role: "user", Content: "hello"}},
			wantRoles: "system,user",
		},
		{
			name: "complete multi turn with tools",
			messages: []translate.ChatMessage{
				{Role: "user", Content: "look this up"},
				{Role: "assistant", Content: "", ToolCalls: json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"search","arguments":"{}"}},{"id":"call_2","type":"function","function":{"name":"search","arguments":"{}"}}]`)},
				{Role: "tool", ToolCallID: "call_1", Content: "first result"},
				{Role: "tool", ToolCallID: "call_2", Content: "second result"},
				{Role: "user", Content: "continue"},
			},
			wantRoles:     "system,user,assistant,tool,tool,user",
			wantToolCalls: 2,
			wantToolID:    "call_2",
		},
		{
			name: "interrupted multi turn",
			messages: []translate.ChatMessage{
				{Role: "user", Content: "look this up"},
				{Role: "assistant", Content: "", ToolCalls: json.RawMessage(`[{"id":"call_interrupted","type":"function","function":{"name":"search","arguments":"{}"}}]`)},
				{Role: "user", Content: "stop and answer me"},
			},
			wantRoles:     "system,user,assistant,tool,user",
			wantToolCalls: 1,
			wantToolID:    "call_interrupted",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}.Encode()
			store := &memStore{items: map[string][]byte{"acc1": payload}}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != pathChat {
					t.Fatalf("path=%s", r.URL.Path)
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatalf("decode request: %v", err)
				}
				if body["stream"] != true {
					t.Fatalf("stream=%v", body["stream"])
				}
				if got := strings.Join(messageRoles(body), ","); got != test.wantRoles {
					t.Fatalf("roles=%s want=%s messages=%v", got, test.wantRoles, body["messages"])
				}
				messages, _ := body["messages"].([]any)
				for _, raw := range messages {
					message, _ := raw.(map[string]any)
					if message["role"] != "assistant" {
						continue
					}
					calls, _ := message["tool_calls"].([]any)
					if len(calls) != test.wantToolCalls {
						t.Fatalf("tool calls=%v want=%d", message["tool_calls"], test.wantToolCalls)
					}
				}
				if test.wantToolID != "" {
					found := false
					for _, raw := range messages {
						message, _ := raw.(map[string]any)
						if message["role"] == "tool" && message["tool_call_id"] == test.wantToolID {
							found = true
						}
					}
					if !found {
						t.Fatalf("tool result %q not found: %v", test.wantToolID, messages)
					}
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}

data: [DONE]

`)
			}))
			defer server.Close()
			client := NewClient(store)
			client.rememberCatalog("acc1", Credential{UID: "u1", Domain: "codebuddy.cn"}, time.Now(), []providers.ModelInfo{{NativeModel: "glm-5.2", Capabilities: providers.ModelCapabilities{ReasoningOptions: []string{"none", "medium"}}}})
			client.http = server.Client()
			client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}

			if _, err := client.ChatNonStream(context.Background(), "acc1", translate.ChatRequest{
				Model: "glm-5.2", Messages: test.messages,
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestChatNonStreamReadLifecycle(t *testing.T) {
	for _, test := range []struct {
		name     string
		cancel   bool
		truncate bool
	}{
		{name: "exceeds shared client timeout"},
		{name: "preserves context cancellation", cancel: true},
		{name: "preserves truncated body error", truncate: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if test.truncate {
					w.Header().Set("Content-Length", "100000")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {}\n\n")
				w.(http.Flusher).Flush()
				if test.cancel {
					cancel()
					<-r.Context().Done()
					return
				}
				if test.truncate {
					return
				}
				select {
				case <-time.After(60 * time.Millisecond):
					_, _ = io.WriteString(w, chatSSE)
				case <-r.Context().Done():
				}
			}))
			payload, _ := (Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}).Encode()
			store.items = map[string][]byte{"acc1": payload}
			client.rememberCatalog("acc1", Credential{UID: "u1", Domain: "codebuddy.cn"}, time.Now(), []providers.ModelInfo{{NativeModel: "glm-5.2", Capabilities: providers.ModelCapabilities{ReasoningOptions: []string{"low", "high"}}}})
			client.http.Timeout = 10 * time.Millisecond
			out, err := client.ChatNonStream(ctx, "acc1", translate.ChatRequest{
				Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
			})
			switch {
			case test.cancel:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected cancellation, got %v", err)
				}
			case test.truncate:
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("expected body read error, got %v", err)
				}
			default:
				if err != nil || out.Content != "OK" {
					t.Fatalf("outcome=%+v err=%v", out, err)
				}
			}
			if client.http.Timeout != 10*time.Millisecond {
				t.Fatal("shared client timeout was changed")
			}
		})
	}
}

func TestModelsUsesProductConfigCLIAllowlist(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathProductConfig {
			t.Fatalf("path=%s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
			"models": []map[string]any{
				{"id": "glm-5.2", "name": "GLM", "maxInputTokens": 128000, "maxOutputTokens": 16384},
				{"id": "secret-model", "disabled": true},
				{"id": "web-model"},
				{"id": "deepseek-v4.1-flash", "name": "Deepseek-V4.1-Flash"},
			},
			// IDE parity: intersect /v3/config models with CLI agent allowlist.
			"agents": []map[string]any{
				{"name": "web", "models": []string{"web-model"}},
				{"name": "cli", "models": []string{"glm-5.2", "secret-model", "deepseek-v4.1-flash"}},
			},
		}})
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}

	models, err := client.Models(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]providers.ModelInfo{}
	for _, model := range models {
		got[model.NativeModel] = model
	}
	if len(got) != 2 {
		t.Fatalf("models=%+v", models)
	}
	if got["glm-5.2"].Capabilities.PromptMaxTokens != 128000 || got["glm-5.2"].Capabilities.ContextWindowMax != 128000 {
		t.Fatalf("models=%+v", models)
	}
	if _, ok := got["deepseek-v4.1-flash"]; !ok {
		t.Fatalf("missing deepseek-v4.1-flash: %+v", models)
	}
	if _, ok := got["web-model"]; ok {
		t.Fatalf("non-cli model leaked: %+v", models)
	}
	if _, ok := got["secret-model"]; ok {
		t.Fatalf("disabled model leaked: %+v", models)
	}
}

func TestModelsParsesReasoningOptions(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}}
	disable := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
			"models": []map[string]any{
				{
					"id": "glm-5.3", "name": "GLM-5.3", "maxInputTokens": 1000000, "maxOutputTokens": 48000,
					"onlyReasoning": false, "supportsReasoning": true,
					"reasoning": map[string]any{
						"canDisableThinking": disable, "defaultEffort": "high", "supportedEfforts": []string{"low", "high", "xhigh"},
					},
				},
				{
					"id": "glm-5.2", "name": "GLM-5.2", "maxInputTokens": 1000000,
					"onlyReasoning": true, "supportsReasoning": true,
					"reasoning": map[string]any{"effort": "medium"},
				},
				{
					"id": "deepseek-v4.1-flash", "name": "Deepseek-V4.1-Flash",
					"maxInputTokens": 1000000, "maxOutputTokens": 128000,
					"onlyReasoning": true, "supportsReasoning": true,
					"contextWindow": map[string]any{"defaultLength": 300000, "supportedLengths": []int{300000, 1000000}},
					"reasoning":     map[string]any{"effort": "high", "summary": "auto"},
				},
			},
			"agents": []map[string]any{{"name": "cli", "models": []string{"glm-5.3", "glm-5.2", "deepseek-v4.1-flash"}}},
		}})
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}
	models, err := client.Models(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 3 {
		t.Fatalf("models=%+v", models)
	}
	glm53 := models[0]
	if !glm53.Capabilities.CanDisableThinking || glm53.Capabilities.ReasoningDefault != "high" {
		t.Fatalf("glm-5.3 caps=%+v", glm53.Capabilities)
	}
	if got := strings.Join(glm53.Capabilities.ReasoningOptions, ","); got != "none,low,high,xhigh" {
		t.Fatalf("glm-5.3 options=%q", got)
	}
	glm52 := models[1]
	if glm52.Capabilities.CanDisableThinking || glm52.Capabilities.ReasoningDefault != "medium" || strings.Join(glm52.Capabilities.ReasoningOptions, ",") != "medium" {
		t.Fatalf("glm-5.2 caps=%+v", glm52.Capabilities)
	}
	if glm52.Capabilities.ContextWindow != 0 || glm52.Capabilities.ContextWindowMax != 1000000 {
		t.Fatalf("glm-5.2 window=%+v", glm52.Capabilities)
	}
	ds := models[2]
	if ds.NativeModel != "deepseek-v4.1-flash" || ds.Capabilities.ContextWindow != 300000 || ds.Capabilities.ContextWindowMax != 1000000 || ds.Capabilities.MaxMode {
		t.Fatalf("deepseek window=%+v", ds.Capabilities)
	}
}

func TestModelsUsesMaxInputTokensWhenCatalogOmitsWindow(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
			"models": []map[string]any{{
				"id": "deepseek-v4.1-flash", "name": "Deepseek V4.1 Flash",
				"maxInputTokens": 1000000, "supportsReasoning": true, "onlyReasoning": true,
			}},
			"agents": []map[string]any{{"name": "cli", "models": []string{"deepseek-v4.1-flash"}}},
		}})
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}

	models, err := client.Models(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 {
		t.Fatalf("models=%+v", models)
	}
	if got := models[0].Capabilities.ContextWindow; got != 0 {
		t.Fatalf("default context=%d, want unknown", got)
	}
	if got := models[0].Capabilities.ContextWindowMax; got != 1000000 {
		t.Fatalf("max context=%d, want 1000000", got)
	}
}

func TestChatRequestSendsCatalogReasoningEffort(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}}
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathProductConfig {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"models": []map[string]any{{
					"id": "glm-5.3", "name": "GLM-5.3", "supportsReasoning": true,
					"reasoning": map[string]any{"defaultEffort": "high", "supportedEfforts": []string{"low", "high", "xhigh"}},
				}},
				"agents": []map[string]any{{"name": "cli", "models": []string{"glm-5.3"}}},
			}})
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(chatSSE))
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}
	if _, err := client.ChatNonStream(context.Background(), "acc1", translate.ChatRequest{
		Model: "glm-5.3", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
		ReasoningEffort: json.RawMessage(`"xhigh"`),
	}); err != nil {
		t.Fatal(err)
	}
	reasoning, _ := got["reasoning"].(map[string]any)
	if reasoning["effort"] != "xhigh" {
		t.Fatalf("reasoning=%v", got["reasoning"])
	}
}

func TestChatRequestSendsOfficialReasoningFieldsForDeepseekFlash(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}}
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathProductConfig {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"models": []map[string]any{{
					"id": "deepseek-v4.1-flash", "name": "Deepseek V4.1 Flash",
					"onlyReasoning": true, "supportsReasoning": true,
					"reasoning": map[string]any{"effort": "high", "summary": "auto"},
				}},
				"agents": []map[string]any{{"name": "cli", "models": []string{"deepseek-v4.1-flash"}}},
			}})
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(chatSSE))
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}
	if _, err := client.ChatNonStream(context.Background(), "acc1", translate.ChatRequest{
		Model: "deepseek-v4.1-flash", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got["model"] != "deepseek-v4.1-flash" {
		t.Fatalf("upstream model=%v body=%v", got["model"], got)
	}
	if _, ok := got["reasoning"]; ok {
		t.Fatalf("deepseek kept nested reasoning: %v", got["reasoning"])
	}
	if got["reasoning_effort"] != "high" {
		t.Fatalf("deepseek fields=%v", got)
	}
}

// Pass-through: console stored reasoning_effort is catalog/UI only and must
// not be invented into the outbound chat body.
func TestChatRequestFindsStoredReasoningByCanonicalKey(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}.Encode()
	store := &memStore{
		items: map[string][]byte{"acc1": payload},
		// Console saved the reasoning level under the canonical key.
		settings: map[string]accounts.ProviderModelSetting{
			"glm-5.3": {ReasoningEffort: "xhigh"},
		},
	}
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathProductConfig {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"models": []map[string]any{{
					"id": "glm-5.3", "name": "GLM-5.3", "supportsReasoning": true,
					"reasoning": map[string]any{"defaultEffort": "high", "supportedEfforts": []string{"low", "high", "xhigh"}},
				}},
				"agents": []map[string]any{{"name": "cli", "models": []string{"glm-5.3"}}},
			}})
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(chatSSE))
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}
	if _, err := client.ChatNonStream(context.Background(), "acc1", translate.ChatRequest{
		Model: "GLM_5.3", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["reasoning"]; ok {
		t.Fatalf("pass-through must not invent stored reasoning: %v", got["reasoning"])
	}
	if _, ok := got["reasoning_effort"]; ok {
		t.Fatalf("pass-through must not invent stored reasoning_effort: %v", got["reasoning_effort"])
	}
}

func TestModelsDoesNotInventDeepseekAlias(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathProductConfig {
			t.Fatalf("path=%s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
			"models": []map[string]any{{
				"id": "deep-model", "name": "Deep", "maxInputTokens": 1000000,
				"supportsReasoning": true, "reasoning": map[string]any{"defaultEffort": "high", "supportedEfforts": []string{"low", "high"}},
			}},
			"agents": []map[string]any{{"name": "cli", "models": []string{"deep-model"}}},
		}})
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}

	models, err := client.Models(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].NativeModel != "deep-model" || models[0].PublicModel != "deep-model" {
		t.Fatalf("models=%+v", models)
	}
}

func TestModelsExposesProductConfigDeepseekWithoutPersonalCatalog(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "www.workbuddy.ai", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}, region: "global"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathProductConfig:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"models": []map[string]any{
					{"id": "deep-model", "name": "Deep"},
					{"id": "deepseek-v4.1-flash", "name": "Deepseek-V4.1-Flash"},
					{"id": "glm-5.2", "name": "GLM"},
				},
				"agents": []map[string]any{{"name": "cli", "models": []string{"deep-model", "deepseek-v4.1-flash", "glm-5.2"}}},
			}})
		case pathModelsGlobal:
			// personal/models intentionally lacks deepseek-v4.1-flash.
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"models": []map[string]any{{"id": "deep-model"}, {"id": "glm-5.2"}},
				"agents": []map[string]any{{"name": "cli", "models": []string{"deep-model", "glm-5.2"}}},
			}})
		default:
			t.Fatalf("unexpected path=%s", r.URL.Path)
		}
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}

	models, err := client.Models(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]struct{}{}
	for _, model := range models {
		got[model.PublicModel] = struct{}{}
	}
	if _, ok := got["deepseek-v4.1-flash"]; !ok {
		t.Fatalf("product-config deepseek missing: %+v", models)
	}
	if _, ok := got["deep-model"]; !ok {
		t.Fatalf("missing deep-model: %+v", models)
	}
}

// Regression: once WorkBuddy publishes deepseek-v4.1-flash as a native
// model, chat must send that ID instead of rewriting it.
func TestChatRequestKeepsNativeDeepseekWhenCatalogHasIt(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}}
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathProductConfig {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"models": []map[string]any{{
					"id": "deepseek-v4.1-flash", "name": "Deepseek-V4.1-Flash", "maxInputTokens": 1000000,
					"supportsReasoning": true, "onlyReasoning": true,
					"reasoning": map[string]any{"defaultEffort": "high", "supportedEfforts": []string{"high"}},
				}},
				"agents": []map[string]any{{"name": "cli", "models": []string{"deepseek-v4.1-flash"}}},
			}})
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatalf("decode chat body: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(chatSSE))
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}

	if _, err := client.ChatNonStream(context.Background(), "acc1", translate.ChatRequest{
		Model: "deepseek-v4.1-flash", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got["model"] != "deepseek-v4.1-flash" {
		t.Fatalf("upstream model=%v body=%v", got["model"], got)
	}
	if got["reasoning_effort"] != "high" {
		t.Fatalf("reasoning fields=%v", got)
	}
}

func TestUpstreamModelIDUsesCatalogNativeWithoutHardcodedRewrite(t *testing.T) {
	client := NewClient(&memStore{items: map[string][]byte{}})
	model := func() string {
		return client.chatModel(context.Background(), "", Credential{}, "deepseek-v4.1-flash").NativeModel
	}
	if got := model(); got != "deepseek-v4.1-flash" {
		t.Fatalf("cold catalog rewrite = %q", got)
	}
	client.rememberCatalog("", Credential{}, time.Now(), []providers.ModelInfo{{
		NativeModel: "deepseek-v4.1-flash",
		PublicModel: "deepseek-v4.1-flash",
		DisplayName: "Deepseek-V4.1-Flash",
	}})
	if got := model(); got != "deepseek-v4.1-flash" {
		t.Fatalf("native catalog rewrite = %q", got)
	}
	// Without an invented public alias entry, requesting deepseek must stay deepseek.
	client.rememberCatalog("", Credential{}, time.Now(), []providers.ModelInfo{{
		NativeModel: "deep-model",
		PublicModel: "deep-model",
		DisplayName: "Deep",
	}})
	if got := model(); got != "deepseek-v4.1-flash" {
		t.Fatalf("unexpected rewrite = %q", got)
	}
}

func TestChatOutputLimitUsesSelectedAccountCatalog(t *testing.T) {
	ctx := context.Background()
	client := NewClient(nil)
	started := time.Now()
	credential := Credential{UID: "u1", Domain: "codebuddy.cn"}
	for _, account := range []struct {
		id      string
		native  string
		maximum int
	}{
		{id: "cn", native: "native-cn", maximum: 4096},
		{id: "global", native: "native-global", maximum: 8192},
	} {
		client.rememberCatalog(account.id, credential, started, []providers.ModelInfo{{
			NativeModel: account.native,
			PublicModel: "shared-model",
			Capabilities: providers.ModelCapabilities{
				MaxOutput: account.maximum,
			},
		}})
	}
	// An older fetch that finishes later must not replace the current CN catalog.
	client.rememberCatalog("cn", credential, started.Add(-time.Second), []providers.ModelInfo{{
		NativeModel: "stale", PublicModel: "shared-model", Capabilities: providers.ModelCapabilities{MaxOutput: 64},
	}})

	request := translate.ChatRequest{Model: "SHARED_MODEL", MaxTokens: json.RawMessage(`16384`)}
	upstream, resolved, err := client.chatRequest(ctx, "cn", credential, request)
	if err != nil {
		t.Fatal(err)
	}
	defer upstream.Body.Close()
	var body struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
	}
	if err := json.NewDecoder(upstream.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Model != "native-cn" || body.MaxTokens != 4096 {
		t.Fatalf("upstream request used wrong catalog: %+v", body)
	}
	if want := (providers.OutputTokenLimit{Requested: 16384, Catalog: 4096, Sent: 4096}); resolved.OutputTokenLimit == nil || *resolved.OutputTokenLimit != want {
		t.Fatalf("output token limit = %+v, want %+v", resolved.OutputTokenLimit, want)
	}
	if client.freshCatalog("cn", Credential{UID: "u2", Domain: credential.Domain}) != nil {
		t.Fatal("relinked account reused the previous user's catalog")
	}
}

func TestChatUnknownModelReusesFreshCatalog(t *testing.T) {
	var hits atomic.Int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "catalog unreachable", http.StatusServiceUnavailable)
	}))
	credential := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}
	payload, err := credential.Encode()
	if err != nil {
		t.Fatal(err)
	}
	store.items = map[string][]byte{"acc1": payload}
	client.rememberCatalog("acc1", credential, time.Now(), []providers.ModelInfo{{NativeModel: "known-model"}})

	for range 3 {
		model := client.chatModel(context.Background(), "acc1", credential, "unknown-model")
		if model.NativeModel != "unknown-model" || model.Capabilities.MaxOutput != 0 {
			t.Fatalf("unexpected fallback model: %+v", model)
		}
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("fresh catalog miss made %d upstream requests, want 0", got)
	}
}

type catalogWaitContext struct {
	context.Context
	waiting func()
}

func (ctx catalogWaitContext) Done() <-chan struct{} {
	ctx.waiting()
	return ctx.Context.Done()
}

func TestCatalogRefreshContinuesForWaiterAfterCallerCancels(t *testing.T) {
	var hits atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	releaseFetch := sync.OnceFunc(func() { close(release) })
	defer releaseFetch()
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			close(started)
		}
		select {
		case <-r.Context().Done():
			return
		case <-release:
			_, _ = io.WriteString(w, `{"data":{"models":[{"id":"test-model","maxOutputTokens":4096}]}}`)
		}
	}))
	credential := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}
	payload, err := credential.Encode()
	if err != nil {
		t.Fatal(err)
	}
	store.items = map[string][]byte{"acc1": payload}

	budget, cancelBudget := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelBudget()
	first, cancelFirst := context.WithCancel(budget)
	defer cancelFirst()
	firstErr := make(chan error, 1)
	go func() {
		_, err := client.Models(first, "acc1")
		firstErr <- err
	}()
	select {
	case <-started:
	case <-budget.Done():
		t.Fatal("catalog fetch did not start")
	}

	waiting := make(chan struct{})
	waiterCtx := catalogWaitContext{Context: budget, waiting: sync.OnceFunc(func() { close(waiting) })}
	result := make(chan providers.ModelInfo, 1)
	go func() {
		result <- client.chatModel(waiterCtx, "acc1", credential, "test-model")
	}()
	select {
	case <-waiting:
	case <-budget.Done():
		t.Fatal("chat did not wait for the catalog")
	}
	cancelFirst()
	select {
	case err := <-firstErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("first waiter error = %v, want context.Canceled", err)
		}
	case <-budget.Done():
		t.Fatal("first waiter did not return after cancellation")
	}
	releaseFetch()
	select {
	case model := <-result:
		if model.NativeModel != "test-model" || model.Capabilities.MaxOutput != 4096 {
			t.Fatalf("chat did not receive refreshed catalog: %+v", model)
		}
	case <-budget.Done():
		t.Fatal("chat did not receive a catalog result")
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("catalog requests = %d, want 1", got)
	}
}

func TestModelsUsesAccountRegionAndDesktopCatalogUA(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}, region: "global"}
	var origin, requestHost, ideType, userAgent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathProductConfig {
			t.Fatalf("path=%s", r.URL.Path)
		}
		origin = r.Header.Get("Origin")
		requestHost = r.Host
		ideType = r.Header.Get("X-IDE-Type")
		userAgent = r.Header.Get("User-Agent")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
			"models": []map[string]any{
				{"id": "glm-5.2", "name": "GLM", "maxInputTokens": 128000, "maxOutputTokens": 16384},
				{"id": "web-model"},
			},
			"agents": []map[string]any{
				{"name": "web", "models": []string{"web-model"}},
				{"name": "CLI", "models": []string{"glm-5.2"}},
			},
		}})
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}

	models, err := client.Models(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].NativeModel != "glm-5.2" {
		t.Fatalf("models=%+v", models)
	}
	if origin != "https://www.workbuddy.ai" {
		t.Fatalf("origin=%s", origin)
	}
	if ideType != "" {
		t.Fatalf("catalog must not send chat-only CLI headers, got X-IDE-Type=%q host=%s", ideType, requestHost)
	}
	if userAgent != DesktopUserAgent {
		t.Fatalf("catalog UA=%q want desktop %q", userAgent, DesktopUserAgent)
	}
}

func TestModelsWithoutAgentsReturnsEnabledModels(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "www.workbuddy.ai", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}, region: "global"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathProductConfig {
			t.Fatalf("path=%s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
			"models": []map[string]any{
				{"id": "glm-5.2", "name": "GLM"},
				{"id": "secret-model", "disabled": true},
			},
		}})
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}

	models, err := client.Models(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0].NativeModel != "glm-5.2" {
		t.Fatalf("models=%+v", models)
	}
}

func TestCatalogCreditsFreeParsing(t *testing.T) {
	cases := []struct {
		in   string
		free bool
	}{
		{"", false},
		{"x0.00", true},
		{"x0.00 credits", true},
		{"x0.79", false},
		{"x0.34 credits", false},
		{"credits", false},
	}
	for _, tc := range cases {
		if got := catalogCreditsFree(tc.in); got != tc.free {
			t.Fatalf("credits=%q free=%v want %v", tc.in, got, tc.free)
		}
	}
}

func TestModelsExposesOfficialCreditsAndFree(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "www.workbuddy.ai", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}, region: "global"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathProductConfig {
			t.Fatalf("path=%s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
			"models": []map[string]any{
				{"id": "deepseek-v4.1-flash", "name": "Deepseek", "credits": "x0.00"},
				{"id": "glm-5.3", "name": "GLM", "credits": "x0.79"},
				{"id": "default-model", "name": "Auto", "credits": ""},
			},
			"agents": []map[string]any{
				{"name": "cli", "models": []string{"deepseek-v4.1-flash", "glm-5.3", "default-model"}},
			},
		}})
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}

	models, err := client.Models(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]providers.ModelInfo{}
	for _, model := range models {
		byID[model.NativeModel] = model
	}
	if m := byID["deepseek-v4.1-flash"]; m.Credits != "x0.00" || !m.Free {
		t.Fatalf("free model=%+v", m)
	}
	if m := byID["glm-5.3"]; m.Credits != "x0.79" || m.Free {
		t.Fatalf("paid model=%+v", m)
	}
	if m := byID["default-model"]; m.Credits != "" || m.Free {
		t.Fatalf("blank credits must not invent free: %+v", m)
	}
}

func TestModelsExposesCNCreditsAndFree(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}, region: "cn"}
	var origin, userAgent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathProductConfig {
			t.Fatalf("path=%s", r.URL.Path)
		}
		origin = r.Header.Get("Origin")
		userAgent = r.Header.Get("User-Agent")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
			"models": []map[string]any{
				{"id": "hy3", "name": "Hunyuan", "credits": "x0.00 credits"},
				{"id": "glm-5.2", "name": "GLM", "credits": "x0.79 credits"},
				{"id": "glm-5.1", "name": "GLM 5.1", "credits": ""},
			},
			"agents": []map[string]any{
				{"name": "cli", "models": []string{"hy3", "glm-5.2", "glm-5.1"}},
			},
		}})
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}

	models, err := client.Models(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if origin != "https://www.codebuddy.cn" {
		t.Fatalf("CN origin=%s", origin)
	}
	if userAgent != UserAgent {
		t.Fatalf("CN catalog must keep CLI UA, got %q", userAgent)
	}
	byID := map[string]providers.ModelInfo{}
	for _, model := range models {
		byID[model.NativeModel] = model
	}
	if m := byID["hy3"]; m.Credits != "x0.00 credits" || !m.Free {
		t.Fatalf("CN free model=%+v", m)
	}
	if m := byID["glm-5.2"]; m.Credits != "x0.79 credits" || m.Free {
		t.Fatalf("CN paid model=%+v", m)
	}
	if m := byID["glm-5.1"]; m.Credits != "" || m.Free {
		t.Fatalf("CN blank credits must not invent free: %+v", m)
	}
}

func TestIsGlobalRecognizesWorkBuddyDomains(t *testing.T) {
	if (Credential{Domain: "www.workbuddy.ai"}).IsGlobal() != true {
		t.Fatal("workbuddy.ai should be global")
	}
	if (Credential{Domain: "workbuddy.com"}).IsGlobal() != true {
		t.Fatal("workbuddy.com should be global")
	}
	if (Credential{Domain: "codebuddy.cn"}).IsGlobal() {
		t.Fatal("codebuddy.cn should stay CN")
	}
	if (Credential{Domain: "www.workbuddy.cn"}).IsGlobal() {
		t.Fatal("www.workbuddy.cn should stay CN")
	}
	if (Credential{Domain: "workbuddy.cn"}).IsGlobal() {
		t.Fatal("workbuddy.cn should stay CN")
	}
	if (Credential{}).IsGlobal() {
		t.Fatal("empty domain should not be global")
	}
	if (Credential{Domain: "www.workbuddy.ai"}).productConfigPath() != pathProductConfig {
		t.Fatal("product config path must be /v3/config")
	}
	if (Credential{Domain: "codebuddy.cn"}).productConfigPath() != pathProductConfig {
		t.Fatal("product config path must stay /v3/config for CN")
	}
}

func TestModelsGlobalHTMLErrorDoesNotLeakPage(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "www.workbuddy.ai", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}, region: "global"}
	var sawConsolePath bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathModelsCN || r.URL.Path == pathModelsGlobal {
			sawConsolePath = true
		}
		if r.URL.Path != pathProductConfig {
			t.Fatalf("path=%s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`<!DOCTYPE html><html><head><title>500 Internal Server Error</title></head><body>openresty</body></html>`))
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}

	_, err := client.Models(context.Background(), "acc1")
	if err == nil {
		t.Fatal("expected models error")
	}
	if sawConsolePath {
		t.Fatal("models listing must not fall back to personal/models paths")
	}
	if !strings.Contains(err.Error(), "models status=500") {
		t.Fatalf("err=%v", err)
	}
	if strings.Contains(err.Error(), "<html") || strings.Contains(err.Error(), "openresty") {
		t.Fatalf("html leaked: %v", err)
	}
}

func TestErrorMapping(t *testing.T) {
	cases := []struct {
		status int
		body   string
		kind   string
	}{
		{402, `{"code":402}`, "quota"},
		{429, "too many requests", "rate_limit"},
		{401, `{"code":12153,"msg":"Offline user session not found"}`, "auth"},
		{404, "", "unavailable"},
		{500, "boom", "unavailable"},
		{400, `{"code":11101,"msg":"bad request"}`, "invalid_request"},
		{400, `{"code":11102,"msg":"model [DeepSeek-V4.1-Flash] service info not found","displayMsg":{"en":"Model unavailable. Please switch models"}}`, "model_not_available"},
		{200, `{"code":11128,"msg":"first message is not system prompt"}`, "invalid_request"},
		{200, `{"code":11148,"msg":"tool calls and tool results do not match, please start a new conversation and retry","extError":{"code":"tool_call_sequence_broken"}}`, "invalid_request"},
		{200, `{"code":12001,"msg":"内容包含敏感信息"}`, "invalid_request"},
		{200, `{"code":12002,"msg":"sensitive content detected"}`, "invalid_request"},
		{429, `{"code": "insufficient_quota", "msg": "token-limit"}`, "invalid_request"},
	}
	for _, c := range cases {
		got := Classify(c.status, c.body)
		if got.Kind != c.kind {
			t.Fatalf("Classify(%d,%s)=%+v want %s", c.status, c.body, got, c.kind)
		}
		if c.kind == "invalid_request" && got.Status != 400 && got.Status != c.status {
			t.Fatalf("Classify(%d,%s) status=%d want request-level 400", c.status, c.body, got.Status)
		}
	}
}

func TestSemanticErrorCodesWinBeforeHTTP400Fallback(t *testing.T) {
	cases := []struct {
		code     int
		wantKind string
		wantCode string
	}{
		{modelUnavailableCode, accounts.KindModelNotAvailable, "11102"},
		{sessionDeadCode, accounts.KindAuth, "12153"},
		{rateLimitCode, accounts.KindRateLimit, "6004"},
		{missingSystemPromptCode, accounts.KindInvalidRequest, "11128"},
		{toolCallSequenceCode, accounts.KindInvalidRequest, "11148"},
		{sensitiveContentCodeCN, accounts.KindInvalidRequest, "12001"},
		{sensitiveContentCodeEN, accounts.KindInvalidRequest, "12002"},
	}
	for _, tc := range cases {
		body := fmt.Sprintf(`{"code":%d,"msg":"semantic error"}`, tc.code)
		got := Classify(http.StatusBadRequest, body)
		if got.Kind != tc.wantKind {
			t.Fatalf("code %d => %+v, want kind=%s code=%s", tc.code, got, tc.wantKind, tc.wantCode)
		}
		out, ok := classifiedError(http.StatusBadRequest, []byte(body)).(*providers.Error)
		if !ok || out.Code != tc.wantCode || out.Kind != tc.wantKind {
			t.Fatalf("code %d provider error=%+v ok=%v", tc.code, out, ok)
		}
	}
}

func TestTemporaryModelOutageOverridesHTTP400(t *testing.T) {
	const body = `{"code":11134,"msg":"the model provider is temporarily unavailable","extError":{"code":"service_unavailable","type":"service_unavailable_error"}}`
	for _, payload := range []string{body, strings.Repeat(" ", 512) + body[:len(body)-1] + `,"detail":"` + strings.Repeat("x", 512) + `"}`} {
		got, ok := classifiedError(http.StatusBadRequest, []byte(payload)).(*providers.Error)
		if !ok || got.Kind != accounts.KindUnavailable || got.Status != http.StatusServiceUnavailable || got.Code != "11134" {
			t.Fatalf("provider error = %#v, want unavailable status 503 with upstream code 11134", got)
		}
	}
}

func TestCopySanitizedSSEDropsEmptyThinkingDeltas(t *testing.T) {
	input := strings.Join([]string{
		`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"","reasoning_content":"think","function_call":null,"refusal":"","tool_calls":[],"extra_fields":null},"logprobs":null,"finish_reason":""}]}`,
		`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"OK","reasoning_content":"","function_call":null,"refusal":"","tool_calls":[],"extra_fields":null},"logprobs":null,"finish_reason":""}]}`,
		`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"","reasoning_content":"","function_call":{"name":"","arguments":""},"refusal":"","tool_calls":[],"extra_fields":null},"logprobs":null,"finish_reason":"stop"}],"usage":{"prompt_tokens":16,"completion_tokens":2}}`,
		`data: [DONE]`,
		"",
	}, "\n\n")
	var out strings.Builder
	if err := copySanitizedSSE(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if strings.Contains(text, `"content":""`) || strings.Contains(text, `"reasoning_content":""`) || strings.Contains(text, `"function_call"`) {
		t.Fatalf("empty delta fields leaked: %s", text)
	}
	if !strings.Contains(text, `"reasoning_content":"think"`) || !strings.Contains(text, `"content":"OK"`) {
		t.Fatalf("real deltas dropped: %s", text)
	}
	if strings.Count(text, `"role":"assistant"`) != 1 {
		t.Fatalf("role should appear once, got %s", text)
	}
	if !strings.Contains(text, `"finish_reason":"stop"`) || !strings.Contains(text, `"prompt_tokens":16`) || !strings.Contains(text, "data: [DONE]") {
		t.Fatalf("terminal chunk missing: %s", text)
	}
}

func TestSSEPayloadNeedsSanitize(t *testing.T) {
	cases := []struct {
		name      string
		payload   string
		stripRole bool
		want      bool
	}{
		{"content only", `{"choices":[{"delta":{"content":"hi"}}]}`, false, false},
		{"reasoning only", `{"choices":[{"delta":{"reasoning_content":"think"}}]}`, false, false},
		{"empty content", `{"choices":[{"delta":{"content":""}}]}`, false, true},
		{"null finish", `{"choices":[{"delta":{"content":"hi"},"finish_reason":null}]}`, false, true},
		{"usage", `{"choices":[{"delta":{"content":"hi"}}],"usage":{"prompt_tokens":1}}`, false, true},
		{"role first", `{"choices":[{"delta":{"role":"assistant","content":"hi"}}]}`, false, false},
		{"role again", `{"choices":[{"delta":{"role":"assistant","content":"hi"}}]}`, true, true},
		{"tool_calls junk", `{"choices":[{"delta":{"tool_calls":[]}}]}`, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ssePayloadNeedsSanitize(tc.payload, tc.stripRole); got != tc.want {
				t.Fatalf("ssePayloadNeedsSanitize=%v want %v", got, tc.want)
			}
		})
	}
}

func TestSanitizeSSEPayloadKeepsCleanContentVerbatim(t *testing.T) {
	const clean = `{"id":"c1","choices":[{"index":0,"delta":{"content":"hello"}}]}`
	sentRole := true
	got, ok := sanitizeSSEPayload(clean, &sentRole)
	if !ok || got != clean {
		t.Fatalf("clean content must stay verbatim: ok=%v got=%q", ok, got)
	}
}

func TestChatStreamStripsEmptyWorkBuddyDeltas(t *testing.T) {
	payload, _ := Credential{AccessToken: "at", UID: "u1", Domain: "codebuddy.cn", ExpiresAt: 4102444800}.Encode()
	store := &memStore{items: map[string][]byte{"acc1": payload}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathProductConfig {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"models": []map[string]any{{"id": "glm-5.3-flash", "name": "GLM"}},
				"agents": []map[string]any{{"name": "cli", "models": []string{"glm-5.3-flash"}}},
			}})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(
			`data: {"choices":[{"delta":{"role":"assistant","content":"","reasoning_content":"think","function_call":null,"refusal":"","tool_calls":[]},"finish_reason":""}]}` + "\n\n" +
				`data: {"choices":[{"delta":{"role":"assistant","content":"OK","reasoning_content":"","function_call":null},"finish_reason":""}]}` + "\n\n" +
				`data: {"choices":[{"delta":{"content":"","reasoning_content":"","function_call":{"name":"","arguments":""}},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}` + "\n\n" +
				"data: [DONE]\n\n",
		))
	}))
	defer server.Close()
	client := NewClient(store)
	client.http = server.Client()
	client.http.Transport = rewriteTransport{server: server.URL, round: server.Client().Transport}
	resp, _, err := client.ChatStream(context.Background(), "acc1", translate.ChatRequest{
		Model: "glm-5.3-flash", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	text := string(body)
	if strings.Contains(text, `"content":""`) || strings.Contains(text, `"reasoning_content":""`) {
		t.Fatalf("empty thinking leaked: %s", text)
	}
	if !strings.Contains(text, `"reasoning_content":"think"`) || !strings.Contains(text, `"content":"OK"`) || !strings.Contains(text, "data: [DONE]") {
		t.Fatalf("stream=%s", text)
	}
}

func TestChatRequestWireMapPrepareBodyObjMatchesPrepareBody(t *testing.T) {
	req := translate.ChatRequest{
		Model:       "m",
		Messages:    []translate.ChatMessage{{Role: "user", Content: "hi"}},
		Tools:       json.RawMessage(`[{"type":"function","function":{"name":"get_time","parameters":{"type":"object"}}}]`),
		ToolChoice:  json.RawMessage(`{"type":"function","function":{"name":"get_time"}}`),
		Temperature: json.RawMessage(`0.2`),
		MaxTokens:   json.RawMessage(`128`),
	}
	req.Messages = translate.SanitizeChatMessages(req.Messages)
	obj, err := chatRequestWireMap(req)
	if err != nil {
		t.Fatal(err)
	}
	prepareBodyObj(context.Background(), obj)
	fromMap, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	// Byte PrepareBody path (adapters) must stay equivalent for the OpenAI subset.
	legacySrc, _ := json.Marshal(map[string]any{
		"model": "m", "messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"tools":       []any{map[string]any{"type": "function", "function": map[string]any{"name": "get_time", "parameters": map[string]any{"type": "object"}}}},
		"tool_choice": map[string]any{"type": "function", "function": map[string]any{"name": "get_time"}},
		"temperature": json.Number("0.2"), "max_tokens": json.Number("128"),
	})
	fromBytes := PrepareBody(legacySrc)
	var want, got map[string]any
	if err := json.Unmarshal(fromBytes, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(fromMap, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"stream", "model", "tool_choice"} {
		if got[key] != want[key] {
			t.Fatalf("%s: got %#v want %#v", key, got[key], want[key])
		}
	}
	if _, ok := got["messages"].([]any); !ok {
		t.Fatalf("messages missing from map path: %#v", got["messages"])
	}
	if _, ok := want["messages"].([]any); !ok {
		t.Fatalf("messages missing from byte path: %#v", want["messages"])
	}
}

func TestApplyMaxOutputLimitUsesAndClampsCatalogLimit(t *testing.T) {
	for _, test := range []struct {
		name    string
		request translate.ChatRequest
		maximum int
		client  int
		want    int
	}{
		{name: "omitted uses catalog maximum", maximum: 128000, want: 128000},
		{name: "lower client limit is preserved", request: translate.ChatRequest{MaxTokens: json.RawMessage(`32000`)}, maximum: 128000, client: 32000, want: 32000},
		{name: "higher client limit is clamped", request: translate.ChatRequest{MaxTokens: json.RawMessage(`256000`)}, maximum: 128000, client: 256000, want: 128000},
		{name: "completion spelling is forwarded", request: translate.ChatRequest{MaxCompletionTokens: json.RawMessage(`64000`)}, maximum: 128000, client: 64000, want: 64000},
		{name: "no declaration leaves upstream default"},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := map[string]any{}
			limit := applyMaxOutputLimit(body, test.request, test.maximum)
			if want := (providers.OutputTokenLimit{Requested: test.client, Catalog: test.maximum, Sent: test.want}); *limit != want {
				t.Fatalf("output limit = %+v, want %+v", limit, want)
			}
			got, present := body["max_tokens"]
			if present != (test.want > 0) || (present && got != test.want) {
				t.Fatalf("max_tokens=%v, want %d", body["max_tokens"], test.want)
			}
			if _, ok := body["max_completion_tokens"]; ok {
				t.Fatalf("max_completion_tokens was not normalized: %v", body)
			}
		})
	}
}

func TestPrepareBodyInvalidJSONReturnsSrc(t *testing.T) {
	src := []byte(`not-json`)
	if out := PrepareBody(src); string(out) != string(src) {
		t.Fatalf("invalid JSON must stay identity, got %q", out)
	}
}

func TestPrepareBodyForcesStreamAndStringToolChoice(t *testing.T) {
	out := PrepareBody([]byte(`{"model":"m","stream":false,"tool_choice":{"type":"function","function":{"name":"get_time"}}}`))
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	if body["stream"] != true || body["tool_choice"] != "get_time" {
		t.Fatalf("body=%v", body)
	}
	if _, ok := body["cache_retention"]; ok {
		t.Fatalf("cache_retention must stay absent by default: %v", body["cache_retention"])
	}
	t.Setenv("CLI2API_WORKBUDDY_CACHE_RETENTION", "long")
	withCompat := PrepareBody([]byte(`{"model":"m"}`))
	var compat map[string]any
	if err := json.Unmarshal(withCompat, &compat); err != nil {
		t.Fatal(err)
	}
	if compat["cache_retention"] != "long" {
		t.Fatalf("compat env cache_retention=%v", compat["cache_retention"])
	}
	kept := PrepareBody([]byte(`{"model":"m","cache_retention":"short"}`))
	var explicit map[string]any
	if err := json.Unmarshal(kept, &explicit); err != nil {
		t.Fatal(err)
	}
	if explicit["cache_retention"] != "short" {
		t.Fatalf("explicit cache_retention overwritten: %v", explicit["cache_retention"])
	}
}

func TestBridgeAnthropicCacheRetention(t *testing.T) {
	body := map[string]any{"model": "m"}
	if !bridgeAnthropicCacheRetention(body, translate.ChatRequest{Protocol: translate.ClientProtocolAnthropic}) {
		t.Fatal("anthropic bridge must fill cache_retention")
	}
	if body["cache_retention"] != "long" {
		t.Fatalf("cache_retention=%v", body["cache_retention"])
	}
	chatOnly := map[string]any{"model": "m"}
	if bridgeAnthropicCacheRetention(chatOnly, translate.ChatRequest{Protocol: translate.ClientProtocolChat}) {
		t.Fatal("openai chat must not invent cache_retention")
	}
	kept := map[string]any{"model": "m", "cache_retention": "short"}
	if bridgeAnthropicCacheRetention(kept, translate.ChatRequest{Protocol: translate.ClientProtocolAnthropic}) {
		t.Fatal("explicit cache_retention must win")
	}
	if kept["cache_retention"] != "short" {
		t.Fatalf("explicit overwritten: %v", kept["cache_retention"])
	}
}

func TestPrepareBodyEmptyFunctionToolChoiceOmits(t *testing.T) {
	// Pass-through: nameless forced choice must not invent string "auto".
	out := PrepareBody([]byte(`{"model":"m","tool_choice":{"type":"function","function":{"name":""}}}`))
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["tool_choice"]; ok {
		t.Fatalf("omit must not invent tool_choice: %#v", body["tool_choice"])
	}
	missingFn := PrepareBody([]byte(`{"model":"m","tool_choice":{"type":"function","function":{}}}`))
	var missing map[string]any
	if err := json.Unmarshal(missingFn, &missing); err != nil {
		t.Fatal(err)
	}
	if _, ok := missing["tool_choice"]; ok {
		t.Fatalf("missing name must not invent tool_choice: %#v", missing["tool_choice"])
	}
}

func TestPrepareBodyKeepsToolsWhenChoiceIsNone(t *testing.T) {
	raw := `{"model":"m","tools":[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}],"tool_choice":"none","functions":[{"name":"legacy"}]}`
	var body map[string]any
	if err := json.Unmarshal(PrepareBody([]byte(raw)), &body); err != nil {
		t.Fatal(err)
	}
	if body["tool_choice"] != "none" {
		t.Fatalf("tool_choice=%v want none", body["tool_choice"])
	}
	tools, _ := body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools dropped on tool_choice=none: %v", body["tools"])
	}
	functions, _ := body["functions"].([]any)
	if len(functions) != 1 {
		t.Fatalf("functions dropped on tool_choice=none: %v", body["functions"])
	}

	objectChoice := `{"model":"m","tools":[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}],"tool_choice":{"type":"none"}}`
	if err := json.Unmarshal(PrepareBody([]byte(objectChoice)), &body); err != nil {
		t.Fatal(err)
	}
	if body["tool_choice"] != "none" {
		t.Fatalf("object none collapsed to %v", body["tool_choice"])
	}
	if tools, _ := body["tools"].([]any); len(tools) != 1 {
		t.Fatalf("tools dropped for object none: %v", body["tools"])
	}
}

// Image parts must reach upstream unchanged. The catalog advertises
// supports_images from the upstream product config, so the request body has to
// keep the caller's image_url blocks on both user turns and tool results; any
// normalization here would make the advertisement a lie.
func TestPrepareBodyKeepsImageParts(t *testing.T) {
	raw := `{"model":"m","messages":[` +
		`{"role":"user","content":[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]},` +
		`{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_image","arguments":"{}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,BBBB"}}]}]}`
	out := PrepareBody([]byte(raw))
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	messages, _ := body["messages"].([]any)
	images := map[string]string{}
	for _, item := range messages {
		message, _ := item.(map[string]any)
		role, _ := message["role"].(string)
		parts, _ := message["content"].([]any)
		for _, rawPart := range parts {
			part, _ := rawPart.(map[string]any)
			if part["type"] != "image_url" {
				continue
			}
			nested, _ := part["image_url"].(map[string]any)
			url, _ := nested["url"].(string)
			images[role] = url
		}
	}
	if images["user"] != "data:image/png;base64,AAAA" {
		t.Fatalf("user image dropped: %v", messages)
	}
	if images["tool"] != "data:image/png;base64,BBBB" {
		t.Fatalf("tool-result image dropped: %v", messages)
	}
}

func TestPrepareBodyInsertsNonEmptyLeadingSystem(t *testing.T) {
	t.Setenv("CLI2API_SHADOW_INVENT", "1")
	policy.RefreshShadowInvent()
	policy.ResetInvent()
	defer func() {
		t.Setenv("CLI2API_SHADOW_INVENT", "")
		policy.RefreshShadowInvent()
	}()

	out := PrepareBody([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	messages, _ := body["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("messages=%v", body["messages"])
	}
	first, _ := messages[0].(map[string]any)
	second, _ := messages[1].(map[string]any)
	if first["role"] != "system" || first["content"] != "You are a helpful assistant." || second["role"] != "user" {
		t.Fatalf("messages=%v", body["messages"])
	}
	found := false
	for _, ev := range policy.RecentInvent() {
		if ev.Provider == "workbuddy" && ev.Field == "messages.system" && ev.Source == "protocol_required" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("protocol leading system must LogInvent, got %+v", policy.RecentInvent())
	}

	kept := PrepareBody([]byte(`{"model":"m","messages":[{"role":"system","content":"keep me"},{"role":"user","content":"hi"}]}`))
	var keptBody map[string]any
	if err := json.Unmarshal(kept, &keptBody); err != nil {
		t.Fatal(err)
	}
	keptMessages, _ := keptBody["messages"].([]any)
	if len(keptMessages) != 2 {
		t.Fatalf("existing system should not be duplicated: %v", keptBody["messages"])
	}
	firstKept, _ := keptMessages[0].(map[string]any)
	if firstKept["content"] != "keep me" {
		t.Fatalf("existing system rewritten: %v", keptBody["messages"])
	}
}

func TestPrepareBodyNormalizesEmptyMessageContent(t *testing.T) {
	out := PrepareBody([]byte(`{"model":"m","messages":[{"role":"user","content":""},{"role":"assistant","content":null},{"role":"user","content":[]}]}`))
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	messages, _ := body["messages"].([]any)
	if len(messages) != 1 {
		t.Fatalf("messages=%v", messages)
	}
	message, _ := messages[0].(map[string]any)
	if message["role"] != "system" || message["content"] != "You are a helpful assistant." {
		t.Fatalf("messages=%v", messages)
	}

	withToolCall := PrepareBody([]byte(`{"model":"m","messages":[{"role":"assistant","content":"","tool_calls":[{"id":"call_1"}]}]}`))
	var toolBody map[string]any
	if err := json.Unmarshal(withToolCall, &toolBody); err != nil {
		t.Fatal(err)
	}
	toolMessages, _ := toolBody["messages"].([]any)
	if strings.Join(messageRoles(toolBody), ",") != "system,assistant,tool" {
		t.Fatalf("unmatched tool_calls should keep calls and stub a tool result: %v", toolMessages)
	}
}

func TestPrepareBodyKeepsReasoningOnlyAssistant(t *testing.T) {
	out := PrepareBody([]byte(`{"model":"m","messages":[{"role":"assistant","content":"","reasoning_content":"think"},{"role":"user","content":"hi"}]}`))
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range body["messages"].([]any) {
		message, _ := item.(map[string]any)
		if messageRole(message) == "assistant" && stringField(message, "reasoning_content") == "think" {
			found = true
		}
	}
	if !found {
		t.Fatalf("reasoning-only assistant dropped: %v", body["messages"])
	}
}

func TestPrepareBodyRepairsInterruptedToolSequence(t *testing.T) {
	out := PrepareBody([]byte(`{"model":"m","messages":[
			{"role":"user","content":"look this up"},
			{"role":"assistant","content":"","tool_calls":[{"id":"call_abc","type":"function","function":{"name":"search","arguments":"{\"q\":\"par"}},{"id":"","function":{"name":"search","arguments":""}}]},
			{"role":"user","content":"continue"}
		]}`))
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	roles := messageRoles(body)
	if strings.Join(roles, ",") != "system,user,assistant,tool,user" {
		t.Fatalf("interrupted tool_calls should keep calls and stub results: %v", body["messages"])
	}

	paired := PrepareBody([]byte(`{"model":"m","messages":[
			{"role":"user","content":"look this up"},
			{"role":"assistant","content":"","tool_calls":[{"id":"call_abc","type":"function","function":{"name":"search","arguments":"{}"}},{"id":"call_def","type":"function","function":{"name":"search","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_abc","content":"partial"},
			{"role":"user","content":"go on"}
		]}`))
	if err := json.Unmarshal(paired, &body); err != nil {
		t.Fatal(err)
	}
	roles = messageRoles(body)
	if strings.Join(roles, ",") != "system,user,assistant,tool,tool,user" {
		t.Fatalf("partial tool round should stub missing results: %v", body["messages"])
	}
	toolContents := map[string]string{}
	for _, item := range body["messages"].([]any) {
		message, _ := item.(map[string]any)
		if messageRole(message) != "tool" {
			continue
		}
		toolContents[toolResultID(message)] = stringField(message, "content")
	}
	if toolContents["call_abc"] != "partial" {
		t.Fatalf("existing tool result lost: %v", toolContents)
	}
	if _, ok := toolContents["call_def"]; !ok {
		t.Fatalf("missing tool result was not stubbed: %v", toolContents)
	}

	complete := PrepareBody([]byte(`{"model":"m","messages":[
			{"role":"user","content":"look this up"},
			{"role":"assistant","content":"","tool_calls":[{"id":"call_abc","type":"function","function":{"name":"search","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_abc","content":"ok"},
			{"role":"user","content":"thanks"}
		]}`))
	if err := json.Unmarshal(complete, &body); err != nil {
		t.Fatal(err)
	}
	if strings.Join(messageRoles(body), ",") != "system,user,assistant,tool,user" {
		t.Fatalf("complete tool round-trip rewritten: %v", body["messages"])
	}

	orphan := PrepareBody([]byte(`{"model":"m","messages":[
			{"role":"user","content":"hi"},
			{"role":"tool","tool_call_id":"call_orphan","content":"leftover"},
			{"role":"user","content":"again"}
		]}`))
	if err := json.Unmarshal(orphan, &body); err != nil {
		t.Fatal(err)
	}
	if strings.Join(messageRoles(body), ",") != "system,user,user" {
		t.Fatalf("orphan tool result kept: %v", body["messages"])
	}
}

func TestPrepareBodyMergesAdjacentToolCallBatches(t *testing.T) {
	out := PrepareBody([]byte(`{"model":"m","messages":[
			{"role":"user","content":"look this up"},
			{"role":"assistant","content":"checking","reasoning_content":"plan","tool_calls":[{"id":"call_abc","type":"function","function":{"name":"search","arguments":"{}"}}]},
			{"role":"assistant","content":[{"type":"text","text":"and reading"}],"reasoning_content":"next","tool_calls":[{"id":"call_def","type":"function","function":{"name":"read","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_abc","content":"one"},
			{"role":"tool","tool_call_id":"call_def","content":"two"},
			{"role":"user","content":"thanks"}
		]}`))
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	if strings.Join(messageRoles(body), ",") != "system,user,assistant,tool,tool,user" {
		t.Fatalf("adjacent tool batches not merged: %v", body["messages"])
	}
	var assistant map[string]any
	for _, item := range body["messages"].([]any) {
		message, _ := item.(map[string]any)
		if messageRole(message) == "assistant" {
			assistant = message
		}
	}
	calls, _ := assistant["tool_calls"].([]any)
	if len(calls) != 2 {
		t.Fatalf("tool_calls=%v", assistant["tool_calls"])
	}
	parts, _ := assistant["content"].([]any)
	if len(parts) != 2 {
		t.Fatalf("content=%v", assistant["content"])
	}
	if stringField(assistant, "reasoning_content") != "plan\nnext" {
		t.Fatalf("reasoning=%v", assistant["reasoning_content"])
	}

	separated := PrepareBody([]byte(`{"model":"m","messages":[
			{"role":"user","content":"first"},
			{"role":"assistant","content":"","tool_calls":[{"id":"call_abc","type":"function","function":{"name":"search","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_abc","content":"one"},
			{"role":"assistant","content":"then","tool_calls":[{"id":"call_def","type":"function","function":{"name":"read","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_def","content":"two"}
		]}`))
	if err := json.Unmarshal(separated, &body); err != nil {
		t.Fatal(err)
	}
	if strings.Join(messageRoles(body), ",") != "system,user,assistant,tool,assistant,tool" {
		t.Fatalf("separate rounds should stay separate: %v", body["messages"])
	}
}

func messageRoles(body map[string]any) []string {
	messages, _ := body["messages"].([]any)
	roles := make([]string, 0, len(messages))
	for _, item := range messages {
		message, _ := item.(map[string]any)
		role, _ := message["role"].(string)
		roles = append(roles, role)
	}
	return roles
}

func TestPrepareBodyDropsNullAndEmptyTools(t *testing.T) {
	nullOut := PrepareBody([]byte(`{"model":"m","tools":null}`))
	var nullBody map[string]any
	if err := json.Unmarshal(nullOut, &nullBody); err != nil {
		t.Fatal(err)
	}
	if _, ok := nullBody["tools"]; ok {
		t.Fatalf("null tools should be dropped: %v", nullBody)
	}
	emptyOut := PrepareBody([]byte(`{"model":"m","tools":[],"tool_choice":"auto"}`))
	var emptyBody map[string]any
	if err := json.Unmarshal(emptyOut, &emptyBody); err != nil {
		t.Fatal(err)
	}
	if _, ok := emptyBody["tools"]; ok {
		t.Fatalf("empty tools should be dropped: %v", emptyBody)
	}
	if _, ok := emptyBody["tool_choice"]; ok {
		t.Fatalf("tool_choice without tools should be dropped: %v", emptyBody)
	}
}

func TestPrepareBodyExpandsNamespaceTools(t *testing.T) {
	out := PrepareBody([]byte(`{"model":"m","tools":[
		{"type":"namespace","name":"mcp__computer-use","tools":[
			{"type":"function","name":"left_click","parameters":{"type":"object"}}
		]},
		{"type":"web_search"},
		{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}
	]}`))
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	tools, _ := body["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("tools=%v", body["tools"])
	}
	names := make([]string, 0, len(tools))
	for _, item := range tools {
		tool, _ := item.(map[string]any)
		fn, _ := tool["function"].(map[string]any)
		name, _ := fn["name"].(string)
		names = append(names, name)
	}
	if names[0] != "mcp__computer-use__left_click" || names[1] != "lookup" {
		t.Fatalf("names=%v", names)
	}
}

func TestPrepareBodyKeepsEncodedCustomFunctionTools(t *testing.T) {
	const encodedName = "functions__codex_custom__apply_patch"
	out := PrepareBody([]byte(`{"model":"m","tools":[{"type":"function","function":{"name":"functions__codex_custom__apply_patch","parameters":{"type":"object","properties":{"input":{"type":"string"}},"required":["input"]}}}],"tool_choice":"functions__codex_custom__apply_patch"}`))
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	tools, _ := body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools=%v", body["tools"])
	}
	tool, _ := tools[0].(map[string]any)
	fn, _ := tool["function"].(map[string]any)
	if fn["name"] != encodedName {
		t.Fatalf("encoded custom function name changed: %v", fn["name"])
	}
	choice, _ := body["tool_choice"].(string)
	if choice != encodedName {
		t.Fatalf("encoded custom tool choice changed: %v", body["tool_choice"])
	}
}

func TestPrepareBodySanitizesWAFFingerprints(t *testing.T) {
	input := []byte(`{
			"model": "glm-5.2",
			"messages": [
				{
					"role": "system",
					"content": "Environment:\nMain branch (you will usually use this for PRs): main\nOther context."
				},
				{
					"role": "user",
					"content": "Check git: Main branch (you will usually use this for PRs)"
				},
				{
					"role": "assistant",
					"content": [
						{"type": "text", "text": "Result from Main branch (you will usually use this for PRs): test"}
					],
					"reasoning_content": "Thinking about Main branch (you will usually use this for PRs): main"
				},
				{
					"role": "user",
					"content": "Hello world untouched"
				}
			]
		}`)
	out := PrepareBody(input)
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	messages, _ := body["messages"].([]any)
	if len(messages) != 4 {
		t.Fatalf("expected 4 messages, got %d", len(messages))
	}

	msg0, _ := messages[0].(map[string]any)
	content0, _ := msg0["content"].(string)
	if strings.Contains(content0, "Main branch (you will usually use this for PRs)") {
		t.Fatalf("system message still contains fingerprint: %q", content0)
	}
	if !strings.Contains(content0, "Main branch (target for pull requests): main") {
		t.Fatalf("system message missing sanitized text: %q", content0)
	}

	msg1, _ := messages[1].(map[string]any)
	content1, _ := msg1["content"].(string)
	if strings.Contains(content1, "Main branch (you will usually use this for PRs)") {
		t.Fatalf("user message still contains fingerprint: %q", content1)
	}
	if !strings.Contains(content1, "Main branch (target for pull requests)") {
		t.Fatalf("user message missing sanitized text: %q", content1)
	}

	msg2, _ := messages[2].(map[string]any)
	parts, _ := msg2["content"].([]any)
	part0, _ := parts[0].(map[string]any)
	partText, _ := part0["text"].(string)
	if strings.Contains(partText, "Main branch (you will usually use this for PRs)") {
		t.Fatalf("part text still contains fingerprint: %q", partText)
	}
	if !strings.Contains(partText, "Main branch (target for pull requests): test") {
		t.Fatalf("part text missing sanitized text: %q", partText)
	}
	reasoning, _ := msg2["reasoning_content"].(string)
	if strings.Contains(reasoning, "Main branch (you will usually use this for PRs)") {
		t.Fatalf("reasoning still contains fingerprint: %q", reasoning)
	}
	if !strings.Contains(reasoning, "Main branch (target for pull requests): main") {
		t.Fatalf("reasoning missing sanitized text: %q", reasoning)
	}

	msg3, _ := messages[3].(map[string]any)
	content3, _ := msg3["content"].(string)
	if content3 != "Hello world untouched" {
		t.Fatalf("untouched message changed: %q", content3)
	}
}

func TestCatalogHeadersUseDesktopUAOnlyForGlobal(t *testing.T) {
	global := http.Header{}
	SetCatalogHeaders(global, Credential{AccessToken: "at", UID: "u1", Domain: "www.workbuddy.ai"})
	if global.Get("User-Agent") != DesktopUserAgent {
		t.Fatalf("global catalog UA=%q", global.Get("User-Agent"))
	}
	if global.Get("X-IDE-Type") != "" || global.Get("X-Agent-Intent") != "" || global.Get("X-Request-ID") != "" || global.Get("X-Stainless-Lang") != "" {
		t.Fatalf("catalog must not carry chat CLI channel headers: %+v", global)
	}
	if global.Get("X-Product") != "SaaS" || global.Get("Authorization") != "Bearer at" {
		t.Fatalf("catalog missing identity: %+v", global)
	}

	cn := http.Header{}
	SetCatalogHeaders(cn, Credential{AccessToken: "at", UID: "u2", Domain: "www.codebuddy.cn"})
	if cn.Get("User-Agent") != UserAgent {
		t.Fatalf("CN catalog UA=%q want CLI %q", cn.Get("User-Agent"), UserAgent)
	}
	if cn.Get("X-IDE-Type") != "" {
		t.Fatalf("CN catalog must not carry chat CLI channel headers: %+v", cn)
	}
}

func TestChatHeadersReuseConversationIDForOneSession(t *testing.T) {
	first := http.Header{}
	SetChatHeaders(first, Credential{UID: "u1", Domain: "www.codebuddy.cn"}, "session-a")
	second := http.Header{}
	SetChatHeaders(second, Credential{UID: "u1", Domain: "www.codebuddy.cn"}, "session-a")
	if first.Get("X-Conversation-ID") != second.Get("X-Conversation-ID") {
		t.Fatalf("one session must reuse its conversation id: %s vs %s",
			first.Get("X-Conversation-ID"), second.Get("X-Conversation-ID"))
	}
	if first.Get("X-Conversation-Request-ID") != first.Get("X-Conversation-ID") {
		t.Fatalf("turn id must follow the conversation id: %+v", first)
	}
	if first.Get("X-Root-Request-ID") != "" {
		t.Fatalf("official chat no longer sends X-Root-Request-ID: %+v", first)
	}
	if first.Get("X-Request-ID") == second.Get("X-Request-ID") {
		t.Fatal("message id must be fresh per request")
	}
	otherAccount := http.Header{}
	SetChatHeaders(otherAccount, Credential{UID: "u2", Domain: "www.codebuddy.cn"}, "session-a")
	if otherAccount.Get("X-Conversation-ID") == first.Get("X-Conversation-ID") {
		t.Fatal("two accounts must not share a conversation id")
	}
	otherSession := http.Header{}
	SetChatHeaders(otherSession, Credential{UID: "u1", Domain: "www.codebuddy.cn"}, "session-b")
	if otherSession.Get("X-Conversation-ID") == first.Get("X-Conversation-ID") {
		t.Fatal("two sessions must not share a conversation id")
	}
	fresh := http.Header{}
	again := http.Header{}
	SetChatHeaders(fresh, Credential{UID: "u1", Domain: "www.codebuddy.cn"}, "")
	SetChatHeaders(again, Credential{UID: "u1", Domain: "www.codebuddy.cn"}, "")
	if fresh.Get("X-Conversation-ID") == again.Get("X-Conversation-ID") {
		t.Fatal("a request without a session must get a new conversation id")
	}
}

func dashedUUID(value string) bool {
	if len(value) != 36 || strings.Count(value, "-") != 4 {
		return false
	}
	_, err := hex.DecodeString(strings.ReplaceAll(value, "-", ""))
	return err == nil
}

func TestChatHeadersStayRegionSpecificAndIncludeCLIChannel(t *testing.T) {
	cn := http.Header{}
	SetChatHeaders(cn, Credential{AccessToken: "at", UID: "u1", Domain: "www.codebuddy.cn"}, "")
	if cn.Get("Origin") != "" || cn.Get("Referer") != "" {
		t.Fatalf("official chat must not send origin/referer: %+v", cn)
	}
	if got := cn.Get("User-Agent"); got != UserAgent || !strings.Contains(got, CLIVersion) {
		t.Fatalf("CN UA=%q", got)
	}
	if cn.Get("X-Product") != "SaaS" || cn.Get("X-IDE-Type") != "CLI" || cn.Get("X-IDE-Version") != DesktopVersionCN ||
		cn.Get("X-Agent-Intent") != "craft" || cn.Get("X-Agent-Purpose") != "conversation" ||
		cn.Get("X-Agent-Runtime") != "local-agent" || cn.Get("X-Agent-Type") != "main" ||
		cn.Get("X-Client-Version") != DesktopVersionCN || cn.Get("X-Client-Product") != "WorkBuddy" ||
		cn.Get("X-Private-Data") != "false" || cn.Get("X-Request-ID") == "" {
		t.Fatalf("CN missing CLI channel headers: %+v", cn)
	}
	if cn.Get("X-Product-Version") != "" || cn.Get("X-Session-ID") != "" {
		t.Fatalf("CLI chat must not carry the old product/session headers: %+v", cn)
	}
	if cn.Get("X-Stainless-Lang") != "js" || cn.Get("X-Stainless-Package-Version") != CLIStainlessPackageVersion ||
		cn.Get("X-Stainless-Runtime") != "node" || cn.Get("X-Stainless-Runtime-Version") != CLIStainlessRuntimeVersion ||
		cn.Get("X-Stainless-Timeout") != "1200" {
		t.Fatalf("CN missing CLI SDK fingerprint: %+v", cn)
	}
	if cn.Get("X-Request-ID") == cn.Get("X-Conversation-ID") || cn.Get("X-Root-Request-ID") != "" {
		t.Fatalf("CLI request ids must split message and turn: %+v", cn)
	}
	if cn.Get("X-Request-ID") != cn.Get("X-Conversation-Message-ID") {
		t.Fatalf("message id must equal the request id: %+v", cn)
	}
	if !dashedUUID(cn.Get("X-Conversation-ID")) || dashedUUID(cn.Get("X-Request-ID")) {
		t.Fatalf("conversation id must be dashed and the message id bare hex: %+v", cn)
	}
	if cn.Get("X-Refresh-Token") != "" || cn.Get("X-API-Key") != "" {
		t.Fatal("chat must not carry refresh token or API key")
	}
	if strings.Contains(cn.Get("Origin"), "workbuddy.ai") {
		t.Fatal("CN chat must not use Global origin")
	}

	global := http.Header{}
	SetChatHeaders(global, Credential{AccessToken: "at", UID: "u2", Domain: "www.workbuddy.ai"}, "")
	if global.Get("Origin") != "" || global.Get("Referer") != "" {
		t.Fatalf("official Global chat must not send origin/referer: %+v", global)
	}
	if global.Get("User-Agent") != DesktopUserAgentGlobal ||
		global.Get("X-Client-Version") != DesktopVersionGlobal ||
		global.Get("X-Client-Product") != "workbuddy-ai" {
		t.Fatalf("Global chat identity=%+v", global)
	}
	if global.Get("X-IDE-Type") != "CLI" || global.Get("X-Product") != "SaaS" {
		t.Fatalf("Global missing CLI channel headers: %+v", global)
	}
	if strings.Contains(global.Get("Origin"), "codebuddy.cn") {
		t.Fatal("Global chat must not use CN origin")
	}
	globalCred := Credential{Domain: "www.workbuddy.ai"}
	if globalCred.ChatBase() != ChatBaseGlobal || globalCred.BillingBase() != ChatBaseGlobal {
		t.Fatal("Global billing host must equal chat host")
	}
	cnCred := Credential{Domain: "www.codebuddy.cn"}
	if cnCred.ChatBase() != ChatBaseCN || cnCred.BillingBase() != BillingBaseCN {
		t.Fatal("CN chat and billing hosts must stay split")
	}

	refresh := http.Header{}
	SetRefreshHeaders(refresh, Credential{RefreshToken: "rt", Domain: "www.codebuddy.cn"})
	if refresh.Get("X-Refresh-Token") != "rt" {
		t.Fatal("refresh must carry X-Refresh-Token")
	}
	if refresh.Get("X-IDE-Type") != "" || refresh.Get("X-Agent-Intent") != "" || refresh.Get("X-Request-ID") != "" {
		t.Fatalf("refresh must not carry CLI channel headers: %+v", refresh)
	}
}

func TestProbeMarksRevokedSessionNotReady(t *testing.T) {
	var sawResource bool
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "refresh") {
			t.Fatalf("probe must not rotate the refresh token: %s", r.URL.Path)
		}
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, pathUserResource) {
			t.Fatalf("probe must validate with the billing read, got %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer at" {
			t.Fatalf("authorization=%q", r.Header.Get("Authorization"))
		}
		sawResource = true
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("Authorization Required"))
	}))
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	health, err := client.Probe(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if !sawResource {
		t.Fatal("probe did not call get-user-resource")
	}
	if health.Ready || health.Hot {
		t.Fatalf("revoked session must not be ready: %+v", health)
	}
	if health.UID != "u1" {
		t.Fatalf("uid=%q", health.UID)
	}
	if health.LastError != "session dead; re-login required" {
		t.Fatalf("last error=%q", health.LastError)
	}
	if got := Classify(0, health.LastError); got.Kind != accounts.KindAuth {
		t.Fatalf("refresh must map the probe error to login_required, classify=%+v", got)
	}
}

func TestProbeReadyWithCredential(t *testing.T) {
	var sawResource bool
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, pathUserResource) {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		sawResource = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{"Response":{"Data":{"Accounts":[]}}}}`))
	}))
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	health, err := client.Probe(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if !sawResource {
		t.Fatal("probe did not call get-user-resource")
	}
	if !health.Ready || !health.Hot || health.UID != "u1" || health.LastError != "" {
		t.Fatalf("health=%+v", health)
	}
}

func TestUserResourceCacheDropsExpiredTokens(t *testing.T) {
	client := &Client{}
	client.rememberUserResource("a", "old", []byte("old"), http.StatusOK)
	oldKey := userResourceCacheKey("a", "old")
	client.mu.Lock()
	hit := client.resourceCache[oldKey]
	hit.at = time.Now().Add(-userResourceCacheTTL - time.Second)
	client.resourceCache[oldKey] = hit
	client.mu.Unlock()
	if _, _, ok := client.cachedUserResource("a", "old"); ok {
		t.Fatal("expired token was reused")
	}
	client.rememberUserResource("a", "new", []byte("new"), http.StatusOK)
	client.mu.Lock()
	defer client.mu.Unlock()
	if _, exists := client.resourceCache[oldKey]; exists {
		t.Fatal("expired token stayed in the cache")
	}
	if _, exists := client.resourceCache[userResourceCacheKey("a", "new")]; !exists {
		t.Fatal("new token was not cached")
	}
}

func TestProbeAndQuotaShareOneBillingRead(t *testing.T) {
	var calls atomic.Int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, pathUserResource) {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"Response": map[string]any{
					"Data": map[string]any{
						"Accounts": []map[string]any{
							{"CycleCapacitySize": 2000, "CycleCapacityRemain": 1200, "CycleCapacityUsed": 800},
						},
					},
				},
			},
		})
	}))
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	health, err := client.Probe(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if !health.Ready {
		t.Fatalf("health=%+v", health)
	}
	info, err := client.Quota(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if info.Remaining != 1200 {
		t.Fatalf("quota=%+v", info)
	}
	if calls.Load() != 1 {
		t.Fatalf("billing reads=%d, want 1 for probe plus the quota that follows it", calls.Load())
	}
	client.mu.Lock()
	for key, hit := range client.resourceCache {
		hit.at = time.Now().Add(-userResourceCacheTTL - time.Second)
		client.resourceCache[key] = hit
	}
	client.mu.Unlock()
	if _, err := client.Quota(context.Background(), "acc1"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expired billing read was reused, reads=%d", calls.Load())
	}
}

func TestProbeDoesNotTreatBalanceDigitsAsRevoked(t *testing.T) {
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{"Response":{"Data":{"TotalDosage":12153,"Accounts":[{"CycleCapacitySize":12153,"CycleCapacityRemain":12153,"CycleCapacityUsed":0}]}}}}`))
	}))
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	health, err := client.Probe(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if !health.Ready || !health.Hot || health.LastError != "" {
		t.Fatalf("a live balance must not look revoked: %+v", health)
	}
}

func TestProbeCapsHungBillingRead(t *testing.T) {
	previous := probeBillingTimeout
	probeBillingTimeout = 30 * time.Millisecond
	t.Cleanup(func() { probeBillingTimeout = previous })
	release := make(chan struct{})
	client, store := newTestClient(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-release
	}))
	t.Cleanup(func() { close(release) })
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	started := time.Now()
	health, err := client.Probe(context.Background(), "acc1")
	if time.Since(started) > time.Second {
		t.Fatalf("probe waited %s", time.Since(started))
	}
	if !errors.Is(err, providers.ErrProbeIncomplete) || health.Ready || health.Hot {
		t.Fatalf("err=%v health=%+v", err, health)
	}
}

func TestProbeCanceledBillingReadDoesNotReportReady(t *testing.T) {
	release := make(chan struct{})
	client, store := newTestClient(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-release
	}))
	t.Cleanup(func() { close(release) })
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	health, err := client.Probe(ctx, "acc1")
	if !errors.Is(err, providers.ErrProbeIncomplete) {
		t.Fatalf("err=%v health=%+v", err, health)
	}
	if health.Ready || health.Hot {
		t.Fatalf("an unfinished billing read must not report ready: %+v", health)
	}
}

func TestProbeBillingOutageStaysReady(t *testing.T) {
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("bad gateway"))
	}))
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	health, err := client.Probe(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if !health.Ready || !health.Hot || health.LastError != "" {
		t.Fatalf("billing outage must not demand re-login: %+v", health)
	}
}

func TestProbeSessionDeadEnvelopeNotReady(t *testing.T) {
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":12153,"msg":"invalid_grant: refresh token revoked"}`))
	}))
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	health, err := client.Probe(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if health.Ready || health.Hot || health.LastError != "session dead; re-login required" {
		t.Fatalf("health=%+v", health)
	}
}

func TestUserResourceAggregation(t *testing.T) {
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, pathUserResource) {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer at" || r.Header.Get("X-User-Id") != "u1" {
			t.Fatalf("billing headers missing: %+v", r.Header)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["ProductCode"] != "p_tcaca" {
			t.Fatalf("body=%v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"Response": map[string]any{
					"Data": map[string]any{
						"Accounts": []map[string]any{
							{"CycleCapacitySize": 2000, "CycleCapacityRemain": 1200, "CycleCapacityUsed": 800},
							{"CycleCapacitySize": 500, "CycleCapacityRemain": 300, "CycleCapacityUsed": 200},
						},
					},
				},
			},
		})
	}))
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	info, err := client.Quota(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if info.Remaining != 1500 || info.Total != 2500 || info.Used != 1000 || info.Unit != "credits" {
		t.Fatalf("quota=%+v", info)
	}
}

func TestAggregateUserResourceRaisesTotalFromDosage(t *testing.T) {
	remain, used, size := aggregateUserResource([]resourcePackage{{
		CapacitySize: 100, CapacityRemain: 40, CapacityUsed: 0,
	}}, 250)
	if remain != 40 || size != 250 || used != 210 {
		t.Fatalf("remain=%d used=%d size=%d", remain, used, size)
	}
	// Nothing behind an empty pack list: do not invent a total that would
	// mark the account exceeded.
	remain, used, size = aggregateUserResource(nil, 250)
	if remain != 0 || used != 0 || size != 0 {
		t.Fatalf("empty packs remain=%d used=%d size=%d", remain, used, size)
	}
}

func TestAggregateUserResourceNegativeClamped(t *testing.T) {
	remain, used, size := aggregateUserResource([]resourcePackage{{
		CycleCapacitySize: 100, CycleCapacityRemain: -50, CycleCapacityUsed: 0,
	}}, 0)
	if remain != 0 || size != 100 || used != 100 {
		t.Fatalf("remain=%d used=%d size=%d", remain, used, size)
	}
}

func TestUserResourcePackageExpiry(t *testing.T) {
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"Response": map[string]any{
					"Data": map[string]any{
						"Accounts": []map[string]any{
							{"CycleCapacitySize": 2000, "CycleCapacityRemain": 1200, "CycleCapacityUsed": 800, "CycleEndTime": "2027-12-31 23:59:59"},
							{"CycleCapacitySize": 500, "CycleCapacityRemain": 300, "CycleCapacityUsed": 200, "CycleEndTime": "2027-10-01 00:00:00"},
							{"CycleCapacitySize": 100, "CycleCapacityRemain": 100, "CycleCapacityUsed": 0},
						},
					},
				},
			},
		})
	}))
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	info, err := client.Quota(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Packages) != 3 {
		t.Fatalf("packages=%+v", info.Packages)
	}
	// UTC+8 2027-10-01 00:00:00 = UTC 2027-09-30 16:00:00
	want := time.Date(2027, 9, 30, 16, 0, 0, 0, time.UTC).Unix()
	if info.ExpiresAt != want {
		t.Fatalf("expires_at=%d want %d", info.ExpiresAt, want)
	}
	if info.ExpiringRemain != 300 {
		t.Fatalf("expiring_remain=%v want 300", info.ExpiringRemain)
	}
	if info.Packages[1].EndsAt != want || info.Packages[1].EndTime != "2027-10-01 00:00:00" {
		t.Fatalf("pkg=%+v", info.Packages[1])
	}
	if info.Packages[0].Scope != accounts.QuotaPackageScopeAccountFEFO {
		t.Fatalf("personal package scope = %q", info.Packages[0].Scope)
	}
	if info.Packages[2].EndsAt != 0 {
		t.Fatalf("unexpired pkg ends_at=%d want 0", info.Packages[2].EndsAt)
	}
}

func TestUserResourceQueryUsesBillingTimezone(t *testing.T) {
	// The API expects UTC+8 wall-clock bounds. A host in another zone must not
	// shift the query window and hide a package expiring today.
	previous := time.Local
	time.Local = time.FixedZone("fixture-UTC-7", -7*60*60)
	t.Cleanup(func() { time.Local = previous })
	before := time.Now()
	client, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Begin string `json:"PackageEndTimeRangeBegin"`
			End   string `json:"PackageEndTimeRangeEnd"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		begin, err := time.ParseInLocation("2006-01-02 15:04:05", payload.Begin, cycleEndTimeZone)
		if err != nil {
			t.Error(err)
		}
		end, err := time.ParseInLocation("2006-01-02 15:04:05", payload.End, cycleEndTimeZone)
		if err != nil {
			t.Error(err)
		}
		if begin.Before(before.Add(-time.Minute)) || begin.After(time.Now().Add(time.Minute)) {
			t.Errorf("query begin=%s outside current instant range; host timezone leaked", begin)
		}
		if end.Sub(begin) != 365*101*24*time.Hour {
			t.Errorf("query range=%s", end.Sub(begin))
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[]}}}}`))
	}))
	if _, _, _, _, err := client.UserResource(context.Background(), "fixture-account", Credential{UID: "fixture-user", AccessToken: "fixture-token"}); err != nil {
		t.Fatal(err)
	}
}

func TestSoonestExpirySkipsDepletedExpiredAndUndated(t *testing.T) {
	now := time.Now().Unix()
	expiresAt, remain := soonestExpiryAt([]providers.QuotaPackage{
		{Remain: 100, EndsAt: now + 200},
		{Remain: 50, EndsAt: now + 200},
		{Remain: 300, EndsAt: 0},
		{Remain: 0, EndsAt: now + 100},
		{Remain: 400, EndsAt: now - 100},
		{Remain: 400, EndsAt: now + 100},
	}, now)
	if expiresAt != now+100 || remain != 400 {
		t.Fatalf("expiresAt=%d remain=%v", expiresAt, remain)
	}
	if got, left := soonestExpiryAt([]providers.QuotaPackage{{Remain: 10, EndsAt: now - 1}}, now); got != 0 || left != 0 {
		t.Fatalf("expired-only summary = %d/%v", got, left)
	}
}

func TestUserResourcePackageScopeClearedForEnterpriseAndIncompletePage(t *testing.T) {
	pack := func() map[string]any {
		return map[string]any{
			"CycleCapacitySize": 100, "CycleCapacityRemain": 100,
			"CycleCapacityUsed": 0, "CycleEndTime": "2027-12-31 23:59:59",
		}
	}
	for _, test := range []struct {
		name       string
		credential Credential
		accounts   []map[string]any
	}{
		{
			name:       "enterprise identity",
			credential: Credential{AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1", EnterpriseID: "ent-1"},
			accounts:   []map[string]any{pack()},
		},
		{
			name:       "full page",
			credential: Credential{AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1"},
			accounts: func() []map[string]any {
				out := make([]map[string]any, 100)
				for i := range out {
					out[i] = pack()
				}
				return out
			}(),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{"Response": map[string]any{"Data": map[string]any{"Accounts": test.accounts}}},
				})
			}))
			payload, _ := json.Marshal(test.credential)
			_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
			info, err := client.Quota(context.Background(), "acc1")
			if err != nil {
				t.Fatal(err)
			}
			if len(info.Packages) != len(test.accounts) {
				t.Fatalf("packages=%d want %d", len(info.Packages), len(test.accounts))
			}
			for _, pkg := range info.Packages {
				if pkg.Scope != "" {
					t.Fatalf("incomplete/shared package kept FEFO scope: %+v", pkg)
				}
			}
		})
	}
}

func TestDailyCheckinSuccess(t *testing.T) {
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, pathDailyCheckin) {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer at" || r.Header.Get("X-User-Id") != "u1" {
			t.Fatalf("billing headers missing: %+v", r.Header)
		}
		raw, _ := io.ReadAll(r.Body)
		if strings.TrimSpace(string(raw)) != "{}" {
			t.Fatalf("body=%q", raw)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "签到成功"})
	}))
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	msg, err := client.DailyCheckin(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if msg != "签到成功" {
		t.Fatalf("msg=%q", msg)
	}
}

func TestDailyCheckinAlreadyCheckedIn(t *testing.T) {
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 40001, "msg": "今日已签到"})
	}))
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	msg, err := client.DailyCheckin(context.Background(), "acc1")
	var already AlreadyCheckedInError
	if !errors.As(err, &already) {
		t.Fatalf("err=%v", err)
	}
	if msg != "今日已签到" {
		t.Fatalf("msg=%q", msg)
	}
}

func TestDailyCheckinAlreadyCheckedInHTTP400(t *testing.T) {
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 10001, "msg": "今天已签到，请明天再来", "requestId": "2647945e-7f7e-44cc-9e34-737dd078119e"})
	}))
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	msg, err := client.DailyCheckin(context.Background(), "acc1")
	var already AlreadyCheckedInError
	if !errors.As(err, &already) {
		t.Fatalf("HTTP 400 already-checked-in must not be a generic failure, err=%v", err)
	}
	if msg != "今天已签到，请明天再来" {
		t.Fatalf("msg=%q", msg)
	}
}

func TestDailyCheckinRetriesTransientFailures(t *testing.T) {
	var calls atomic.Int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":10001,"msg":"select checkin records failed: context deadline exceeded"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "签到成功"})
	}))
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	msg, err := client.DailyCheckin(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if msg != "签到成功" || calls.Load() != 3 {
		t.Fatalf("msg=%q calls=%d", msg, calls.Load())
	}
}

func TestDailyCheckinRetriesRequestProcessing(t *testing.T) {
	originalDelays := dailyCheckinProcessingRetryDelays
	dailyCheckinProcessingRetryDelays = []time.Duration{0, 0}
	t.Cleanup(func() { dailyCheckinProcessingRetryDelays = originalDelays })

	var calls atomic.Int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":10001,"msg":"请求处理中，请勿重复操作"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "签到成功"})
	}))
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)

	message, err := client.DailyCheckin(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if message != "签到成功" || calls.Load() != 3 {
		t.Fatalf("message=%q calls=%d", message, calls.Load())
	}
}

func TestDailyCheckinUsesRequestedAccountCredential(t *testing.T) {
	expected := map[string]string{
		"token-account-one": "uid-account-one",
		"token-account-two": "uid-account-two",
	}
	seen := map[string]bool{}
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		uid, found := expected[token]
		if !found || r.Header.Get("X-User-Id") != uid {
			t.Fatalf("unexpected credential authorization=%q uid=%q", r.Header.Get("Authorization"), r.Header.Get("X-User-Id"))
		}
		seen[token] = true
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "签到成功"})
	}))
	for accountID, credential := range map[string]Credential{
		"acc-one": {AccessToken: "token-account-one", RefreshToken: "refresh-one", ExpiresAt: 4102444800, Domain: DomainCN, UID: "uid-account-one"},
		"acc-two": {AccessToken: "token-account-two", RefreshToken: "refresh-two", ExpiresAt: 4102444800, Domain: DomainCN, UID: "uid-account-two"},
	} {
		payload, err := credential.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveCredentialPayload(context.Background(), accountID, CredentialFormat, payload); err != nil {
			t.Fatal(err)
		}
		if _, err := client.DailyCheckin(context.Background(), accountID); err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != len(expected) {
		t.Fatalf("seen credentials=%v", seen)
	}
}

func TestDailyCheckinSessionDeadDoesNotObserve(t *testing.T) {
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":12153,"msg":"Offline user session not found"}`))
	}))
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1",
	})
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	_, err := client.DailyCheckin(context.Background(), "acc1")
	if err == nil || !strings.Contains(err.Error(), "session dead") {
		t.Fatalf("err=%v", err)
	}
	if len(store.observed) != 0 || store.lastKind == accounts.KindAuth {
		t.Fatalf("check-in must not Observe auth: observed=%v kind=%q status=%q", store.observed, store.lastKind, store.lastStatus)
	}
}

func TestAdapterWiresProber(t *testing.T) {
	client := NewClient(&memStore{})
	adapter := client.Adapter()
	if !adapter.Supports("prober") || adapter.Prober == nil {
		t.Fatalf("adapter missing prober: %+v", adapter)
	}
}

// WorkBuddy usage limits answer with the absolute reset time in the message.
// Cooling down for the generic rate-limit fallback would hammer the account
// again seconds later instead of waiting for the window to roll over.
func TestParseQuotaResetUsesUpstreamResetTime(t *testing.T) {
	body := `{"code":6004,"msg":"您的使用量已超出频率限制，将在 2026-09-01 13:56:47 UTC+8 重置，您也可以切换其他模型继续使用。","requestId":"rid"}`
	// 2026-09-01 13:56:47 UTC+8 is 2026-09-01 05:56:47 UTC.
	now := time.Date(2026, 9, 1, 5, 56, 47, 0, time.UTC)
	got := parseQuotaReset(body, now.Add(-time.Hour))
	if got != time.Hour {
		t.Fatalf("remaining=%v want 1h", got)
	}

	// A reset time already in the past must not produce a negative cooldown.
	if got := parseQuotaReset(body, now.Add(time.Hour)); got != 0 {
		t.Fatalf("expired reset=%v want 0", got)
	}
}

func TestParseQuotaResetIgnoresOtherBodies(t *testing.T) {
	now := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	cases := []string{
		`{"code":6004,"msg":"您的使用量已超出频率限制"}`,                 // no timestamp
		`{"code":11151,"msg":"a message has empty content"}`, // unrelated code
		`{"code":6004,"msg":"将在 2026-13-45 99:99:99 UTC+8 重置"}`,
		`not json`,
	}
	for _, body := range cases {
		if got := parseQuotaReset(body, now); got != 0 {
			// The impossible-date case has no valid instant; anything parsed
			// must still be a positive, finite wait.
			t.Fatalf("body=%s got=%v want 0", body, got)
		}
	}
}

func TestRateLimitErrorCarriesResetCooldown(t *testing.T) {
	// classifiedError compares against time.Now(), so anchor the reset time
	// relative to now at a whole second to stay free of sub-second drift.
	now := time.Now()
	resetAt := now.Add(30 * time.Minute).In(quotaResetLocation)
	body := []byte(fmt.Sprintf(
		`{"code":6004,"msg":"您的使用量已超出频率限制，将在 %s 重置"}`,
		resetAt.Format("2006-01-02 15:04:05")))
	classified := Classify(429, string(body))
	if classified.Kind != accounts.KindRateLimit {
		t.Fatalf("kind=%s", classified.Kind)
	}
	var out *providers.Error
	if !errors.As(classifiedError(429, body), &out) {
		t.Fatalf("expected classified error")
	}
	if out.RetryAfter <= 28*time.Minute || out.RetryAfter > 30*time.Minute {
		t.Fatalf("retry_after=%v want ~30m", out.RetryAfter)
	}
}

func TestHTTPClientFailsClosedOnSecretError(t *testing.T) {
	store := &memStore{secretErr: errors.New("db down")}
	client := NewClient(store)
	if _, err := client.httpClient(context.Background(), "acc1"); err == nil {
		t.Fatal("httpClient succeeded despite a global proxy read error")
	}
}

func TestHTTPClientAccountDirectSkipsGlobalRead(t *testing.T) {
	store := &memStore{accountProxyURL: "direct", secretErr: errors.New("db down")}
	client := NewClient(store)
	if _, err := client.httpClient(context.Background(), "acc1"); err != nil {
		t.Fatalf("account direct must not read the global proxy: %v", err)
	}
	if store.secretCalls != 0 {
		t.Fatalf("global proxy was read %d times for an account with a proxy override", store.secretCalls)
	}
}

func TestHTTPClientUsesGlobalProxyWhenAccountIsBlank(t *testing.T) {
	store := &memStore{secretValue: "http://global.example:8080", secretFound: true}
	client := NewClient(store)
	httpClient, err := client.httpClient(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	transport, ok := providers.UnwrapTransport(httpClient.Transport).(*http.Transport)
	if !ok || transport == nil {
		t.Fatalf("transport = %#v", httpClient.Transport)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://example.com", nil)
	proxyURL, err := transport.Proxy(req)
	if err != nil || proxyURL == nil || proxyURL.String() != "http://global.example:8080" {
		t.Fatalf("transport proxy = %v err=%v", proxyURL, err)
	}
}

func TestHTTPClientKeepsInjectedTransportWhenUnconfigured(t *testing.T) {
	store := &memStore{}
	client := NewClient(store)
	custom := rewriteTransport{}
	client.http.Transport = custom
	httpClient, err := client.httpClient(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if httpClient.Transport != custom {
		t.Fatalf("unconfigured client replaced the injected transport: %#v", httpClient.Transport)
	}
}

func TestHTTPClientReusesTransportByProxyURL(t *testing.T) {
	store := &memStore{secretValue: "http://global.example:8080", secretFound: true}
	client := NewClient(store)

	first, err := client.httpClient(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	second, err := client.httpClient(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if first.Transport == nil || first.Transport != second.Transport {
		t.Fatal("transport was not reused across requests")
	}

	// Different accounts sharing the same global proxy reuse the transport.
	third, err := client.httpClient(context.Background(), "acc2")
	if err != nil {
		t.Fatal(err)
	}
	if third.Transport != first.Transport {
		t.Fatal("same global proxy did not share a transport across accounts")
	}
}

func TestHTTPClientDifferentProxiesUseDifferentTransports(t *testing.T) {
	store := &memStore{secretValue: "http://global.example:8080", secretFound: true}
	client := NewClient(store)

	inherited, err := client.httpClient(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}

	store.accountProxyURL = "http://account.example:9090"
	overridden, err := client.httpClient(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if inherited.Transport == overridden.Transport {
		t.Fatal("different proxy URLs shared a transport")
	}

	store.accountProxyURL = "direct"
	direct, err := client.httpClient(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if direct.Transport == inherited.Transport || direct.Transport == overridden.Transport {
		t.Fatal("direct did not get its own transport")
	}
}

func TestOutcomeFromAggregateReadsConsumedCredit(t *testing.T) {
	aggregate, err := Aggregate(strings.NewReader(strings.Join([]string{
		`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":""}]}`,
		`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":16,"completion_tokens":2,"credit":0.75}}`,
		`data: [DONE]`,
		"",
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := outcomeFromAggregate(aggregate)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.PromptTokens != 16 || outcome.CompletionTokens != 2 {
		t.Fatalf("tokens = %d/%d", outcome.PromptTokens, outcome.CompletionTokens)
	}
	if outcome.Credits == nil || *outcome.Credits != 0.75 {
		t.Fatalf("consumed credit = %v, want 0.75", outcome.Credits)
	}
}

func TestOutcomeFromAggregatePreservesCacheUsage(t *testing.T) {
	for _, test := range []struct {
		name  string
		usage string
		read  int
		write int
	}{
		{name: "top-level cache fields", usage: `"cache_read_tokens":12,"cache_write_tokens":3`, read: 12, write: 3},
		{name: "cached tokens detail fallback", usage: `"prompt_tokens_details":{"cached_tokens":7},"cache_write_tokens":0`, read: 7, write: 0},
		{name: "prompt cache hit tokens", usage: `"prompt_cache_hit_tokens":80,"cache_write_tokens":0`, read: 80, write: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			aggregate, err := Aggregate(strings.NewReader(strings.Join([]string{
				`data: {"id":"c1","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":16,"completion_tokens":2,` + test.usage + `}}`,
				`data: [DONE]`,
				"",
			}, "\n")))
			if err != nil {
				t.Fatal(err)
			}
			outcome, err := outcomeFromAggregate(aggregate)
			if err != nil {
				t.Fatal(err)
			}
			if outcome.CacheReadTokens == nil || *outcome.CacheReadTokens != test.read {
				t.Fatalf("cache read = %v, want %d", outcome.CacheReadTokens, test.read)
			}
			if outcome.CacheWriteTokens == nil || *outcome.CacheWriteTokens != test.write {
				t.Fatalf("cache write = %v, want %d", outcome.CacheWriteTokens, test.write)
			}
		})
	}
}

func TestOutcomeFromAggregateMissingCreditStaysNil(t *testing.T) {
	aggregate, err := Aggregate(strings.NewReader(strings.Join([]string{
		`data: {"id":"c1","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`,
		`data: [DONE]`,
		"",
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := outcomeFromAggregate(aggregate)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Credits != nil {
		t.Fatalf("missing credit should stay nil, got %v", *outcome.Credits)
	}
}

func TestOutcomeFromAggregateExplicitZeroCredit(t *testing.T) {
	aggregate, err := Aggregate(strings.NewReader(strings.Join([]string{
		`data: {"id":"c1","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1,"credit":0}}`,
		`data: [DONE]`,
		"",
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := outcomeFromAggregate(aggregate)
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Credits == nil || *outcome.Credits != 0 {
		t.Fatalf("explicit zero credit should be recorded, got %v", outcome.Credits)
	}
}

func TestClassifyRedactsCredentialShapesInMessage(t *testing.T) {
	got := Classify(500, `upstream boom Authorization: Bearer sk-live-ABCDEFGHijklmnop`)
	if strings.Contains(got.Message, "sk-live-ABCDEFGHijklmnop") {
		t.Fatalf("Classify leaked credential: %q", got.Message)
	}
	if !strings.Contains(got.Message, "Bearer [redacted]") && !strings.Contains(got.Message, "sk-[redacted]") {
		t.Fatalf("Classify missing redaction: %q", got.Message)
	}
}
