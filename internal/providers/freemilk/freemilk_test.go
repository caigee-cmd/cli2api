package freemilk

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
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

func TestCallbackReadsAuthorizationCode(t *testing.T) {
	code, state, err := parseCallback("com.googleusercontent.apps.example:/oauth2callback?code=abc&state=xyz")
	if err != nil {
		t.Fatal(err)
	}
	if code != "abc" || state != "xyz" {
		t.Fatalf("code %q state %q", code, state)
	}
}

func TestGoogleExchangeStoresRefreshableSession(t *testing.T) {
	var gotHeader, gotBody string
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/token") {
			_ = json.NewEncoder(w).Encode(map[string]string{"id_token": testIdentityToken("a@example.com", "Ada")})
			return
		}
		if r.URL.Path != "/auth/google" && r.URL.Path != "/auth/me" {
			return
		}
		gotHeader = r.Header.Get("X-Client-Type")
		payload, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/auth/google" {
			gotBody = string(payload)
		}
		switch r.URL.Path {
		case "/auth/google":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "access-1",
				"refresh_token": "refresh-1",
				"expires_in":    1800,
			})
		case "/auth/me":
			if r.Header.Get("Authorization") != "Bearer access-1" {
				t.Errorf("profile auth %q", r.Header.Get("Authorization"))
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "user-1", "email": "a@example.com", "name": "Ada"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	store := &memoryStore{accounts: map[string]accounts.Account{"acc": {}}, credentials: map[string][]byte{}}
	client := NewClient(store)
	client.apiBase = server.URL
	client.http = server.Client()
	savedTokenURL := GoogleTokenURL
	GoogleTokenURL = server.URL + "/token"
	t.Cleanup(func() { GoogleTokenURL = savedTokenURL })

	session, err := client.StartLogin(context.Background(), "acc")
	if err != nil {
		t.Fatal(err)
	}
	authURL, err := url.Parse(session.AuthURL)
	if err != nil {
		t.Fatal(err)
	}
	query := authURL.Query()
	if authURL.Host != "accounts.google.com" || query.Get("redirect_uri") != GoogleRedirectURI || query.Get("state") != session.State || query.Get("code_challenge_method") != "S256" {
		t.Fatalf("auth url %s", session.AuthURL)
	}
	if done, _, err := client.PollLogin(context.Background(), "acc"); done || err != nil {
		t.Fatalf("poll done %v err %v", done, err)
	}
	if err := client.CompleteLogin(context.Background(), "acc", GoogleRedirectURI+"?code=auth-code&state=other"); err == nil {
		t.Fatal("state mismatch accepted")
	}
	callback := GoogleRedirectURI + "?code=auth-code&state=" + session.State
	if err := client.CompleteLogin(context.Background(), "acc", callback); err != nil {
		t.Fatal(err)
	}
	if gotHeader != ClientType || !strings.Contains(gotBody, "identity_token") || !strings.Contains(gotBody, "user_info") {
		t.Fatalf("header %q body %s", gotHeader, gotBody)
	}
	credential, err := DecodeCredential(store.credentials["acc"])
	if err != nil {
		t.Fatal(err)
	}
	if credential.AccessToken != "access-1" || credential.RefreshToken != "refresh-1" || credential.UserID != "user-1" {
		t.Fatalf("credential %+v", credential)
	}
	if credential.ExpiresAt.Before(time.Now()) {
		t.Fatal("expiry not set")
	}
	if store.observed != "acc:user-1:ready" {
		t.Fatalf("observe %q", store.observed)
	}
}

func TestChatSendsModeHeader(t *testing.T) {
	var mode, model string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/models" {
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]any{{
				"id": "deepseek-v4.1-flash", "name": "DeepSeek V4.1 Flash", "mode": "m10",
				"api_format": "chat_completions", "tier": "free", "context_window": 983040, "accepts_images": true,
			}}})
			return
		}
		mode = r.Header.Get("x-milq-mode")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ = body["model"].(string)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\n")
	}))
	defer server.Close()

	raw, _ := (Credential{AccessToken: "access-1", DeviceID: "device-1"}).Encode()
	store := &memoryStore{
		accounts:    map[string]accounts.Account{"acc": {}},
		credentials: map[string][]byte{"acc": raw},
	}
	client := NewClient(store)
	client.chatBase = server.URL
	client.apiBase = server.URL
	client.http = server.Client()

	response, resolved, err := client.ChatStream(context.Background(), "acc", translate.ChatRequest{
		Model:           "deepseek-v4.1-flash",
		Messages:        []translate.ChatMessage{{Role: "user", Content: "hi"}},
		ReasoningEffort: json.RawMessage(`"high"`),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if mode != "m10" || model != "deepseek-v4.1-flash" {
		t.Fatalf("mode %q model %q", mode, model)
	}
	if resolved.ReasoningLevel != "high" {
		t.Fatalf("level %q", resolved.ReasoningLevel)
	}
	outcome, err := collectStream(response.Body, "deepseek-v4.1-flash")
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Content != "hi" || outcome.FinishReason != "stop" {
		t.Fatalf("outcome %+v", outcome)
	}
}

func TestRefreshReplacesExpiredAccessToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth/refresh" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "access-2", "expires_in": 1800})
	}))
	defer server.Close()

	raw, _ := (Credential{
		AccessToken:  "access-old",
		RefreshToken: "refresh-1",
		ExpiresAt:    time.Now().Add(-time.Minute),
		DeviceID:     "device-1",
	}).Encode()
	store := &memoryStore{
		accounts:    map[string]accounts.Account{"acc": {}},
		credentials: map[string][]byte{"acc": raw},
	}
	client := NewClient(store)
	client.apiBase = server.URL
	client.http = server.Client()

	credential, err := client.credential(context.Background(), "acc")
	if err != nil {
		t.Fatal(err)
	}
	if credential.AccessToken != "access-2" || credential.RefreshToken != "refresh-1" {
		t.Fatalf("credential %+v", credential)
	}
}

func TestClassifyAllowanceAsQuota(t *testing.T) {
	classified := Classify(http.StatusTooManyRequests, `{"detail":"You've used all of today's allowance."}`)
	if classified.Kind != accounts.KindQuota {
		t.Fatalf("kind %s", classified.Kind)
	}
	auth := Classify(http.StatusUnauthorized, `{"detail":"Invalid or expired refresh token"}`)
	if auth.Kind != accounts.KindAuth || strings.Contains(auth.Message, "refresh token value") {
		t.Fatalf("auth %+v", auth)
	}
}

func testIdentityToken(email, name string) string {
	payload, _ := json.Marshal(map[string]string{"email": email, "name": name})
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}
