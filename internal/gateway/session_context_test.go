package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

func conversationIDFromTestBody(t *testing.T, r *http.Request, body []byte) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		fields = nil
	}
	return conversationIDFromRequest(r, fields, len(body))
}

func TestConversationIDFromHeaderAliases(t *testing.T) {
	for _, name := range []string{"X-CLI2API-Session", "X-Conversation-Id", "X-Session-ID", "X-Thread-Id", "Thread-Id", "Thread_id", "X-OpenCode-Session"} {
		req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		req.Header.Set(name, "chat-42")
		if got := conversationIDFromTestBody(t, req, nil); got != "chat-42" {
			t.Fatalf("%s = %q", name, got)
		}
	}
}

func TestConversationIDFromBodyAliases(t *testing.T) {
	for _, body := range []string{
		`{"conversation_id":"a"}`,
		`{"conversationId":"b"}`,
		`{"session_id":"c"}`,
		`{"sessionId":"d"}`,
		`{"thread_id":"e"}`,
		`{"metadata":{"conversation_id":"f"}}`,
		`{"meta":{"conversationId":"g"}}`,
		`{"context":{"sessionId":"h"}}`,
	} {
		req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		got := conversationIDFromTestBody(t, req, []byte(body))
		if got == "" {
			t.Fatalf("no id from %s", body)
		}
	}
}

func TestConversationIDHeaderWinsAndBoundsValue(t *testing.T) {
	req := httptest.NewRequest("POST", "/v1/messages", nil)
	req.Header.Set("X-Conversation-ID", "header-wins")
	if got := conversationIDFromTestBody(t, req, []byte(`{"metadata":{"conversation_id":"body"}}`)); got != "header-wins" {
		t.Fatalf("got %q", got)
	}
	if got := conversationIDFromTestBody(t, req, []byte(`{"conversation_id":"`+string(make([]byte, 600))+`"}`)); got != "header-wins" {
		t.Fatalf("oversize value leaked: %q", got)
	}
}

func TestWithConversationIDRoundTrip(t *testing.T) {
	ctx := WithConversationID(httptest.NewRequest("GET", "/", nil).Context(), " abc ")
	if got := ConversationIDFromContext(ctx); got != "abc" {
		t.Fatalf("got %q", got)
	}
}

func TestConversationIDFromHarnessSessionHeaders(t *testing.T) {
	for _, name := range []string{
		"X-Claude-Code-Session-Id",
		"Session-Id",
		"Session_id",
		"X-Http-Session-Id",
		"X-Session-Affinity",
		"X-Slot-Session-Id",
		"X-Task-ID",
		"X-Client-Request-Id",
	} {
		req := httptest.NewRequest("POST", "/v1/messages", nil)
		req.Header.Set(name, "harness-26")
		if got := conversationIDFromTestBody(t, req, []byte(`{"model":"m","messages":[]}`)); got != "harness-26" {
			t.Fatalf("%s = %q", name, got)
		}
	}
}

func TestConversationIDFromClaudeCodeMetadata(t *testing.T) {
	// Current Claude Code builds send metadata.user_id as a JSON string.
	current := []byte(`{"model":"claude","metadata":{"user_id":"{\"device_id\":\"dev-1\",\"account_uuid\":\"acct-1\",\"session_id\":\"6f2c1a44-7d0e-4cc5-9e1e-0e6f4a1f9b2c\"}"}}`)
	if got := conversationIDFromTestBody(t, httptest.NewRequest("POST", "/v1/messages", nil), current); got != "6f2c1a44-7d0e-4cc5-9e1e-0e6f4a1f9b2c" {
		t.Fatalf("current metadata session = %q", got)
	}
	// Older builds use the user_<hash>_account_<uuid>_session_<uuid> suffix.
	legacy := []byte(`{"model":"claude","metadata":{"user_id":"user_abc123_account_11111111-2222-3333-4444-555555555555_session_aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}}`)
	if got := conversationIDFromTestBody(t, httptest.NewRequest("POST", "/v1/messages", nil), legacy); got != "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee" {
		t.Fatalf("legacy metadata session = %q", got)
	}
}

func TestConversationIDFromHarnessBodyAliases(t *testing.T) {
	for body, want := range map[string]string{
		`{"model":"m","prompt_cache_key":"pck-1"}`:            "pck-1",
		`{"model":"m","promptCacheKey":"pck-2"}`:              "pck-2",
		`{"model":"m","conversation":{"id":"conv-obj"}}`:      "conv-obj",
		`{"model":"m","conversation":"conv-str"}`:             "conv-str",
		`{"model":"m","task_id":"task-9"}`:                    "task-9",
		`{"model":"m","metadata":{"session_id":"meta-sess"}}`: "meta-sess",
	} {
		if got := conversationIDFromTestBody(t, httptest.NewRequest("POST", "/v1/responses", nil), []byte(body)); got != want {
			t.Fatalf("body %s = %q, want %q", body, got, want)
		}
	}
}

func TestConversationIDFromDecodedRequestFields(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	body := []byte(`{"sess\u0069on_id":"previous","session_id":null,"prompt_cache_key":"fallback","messages":[]}`)
	fields, err := inspectCompatibilityMedia(body, "chat")
	if err != nil {
		t.Fatal(err)
	}
	if got := conversationIDFromRequest(req, fields, len(body)); got != "fallback" {
		t.Fatalf("session id=%q, want fallback", got)
	}
	req.Header.Set("X-Session-ID", "header")
	if got := conversationIDFromRequest(req, fields, (64<<20)+1); got != "header" {
		t.Fatalf("oversized body session id=%q, want header", got)
	}
}

func TestConversationIDHarnessPrecedence(t *testing.T) {
	// X-CLI2API-Session always wins, even over Claude Code's own headers.
	req := httptest.NewRequest("POST", "/v1/messages", nil)
	req.Header.Set("X-Claude-Code-Session-Id", "claude-sess")
	req.Header.Set("X-CLI2API-Session", "explicit")
	if got := conversationIDFromTestBody(t, req, []byte(`{"metadata":{"user_id":"x_session_aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}}`)); got != "explicit" {
		t.Fatalf("explicit override = %q", got)
	}
	// Claude Code header beats Codex/generic headers.
	req = httptest.NewRequest("POST", "/v1/messages", nil)
	req.Header.Set("X-Claude-Code-Session-Id", "claude-sess")
	req.Header.Set("Session-Id", "codex-sess")
	if got := conversationIDFromTestBody(t, req, nil); got != "claude-sess" {
		t.Fatalf("claude header = %q", got)
	}
	// Claude Code metadata beats a generic session header, matching CLIProxyAPI.
	req = httptest.NewRequest("POST", "/v1/messages", nil)
	req.Header.Set("Session-Id", "codex-sess")
	if got := conversationIDFromTestBody(t, req, []byte(`{"metadata":{"user_id":"{\"session_id\":\"claude-meta\"}"}}`)); got != "claude-meta" {
		t.Fatalf("claude metadata precedence = %q", got)
	}
	// prompt_cache_key (Codex body) beats legacy conversation ids.
	if got := conversationIDFromTestBody(t, httptest.NewRequest("POST", "/v1/responses", nil), []byte(`{"prompt_cache_key":"pck-wins","conversation_id":"legacy"}`)); got != "pck-wins" {
		t.Fatalf("prompt_cache_key precedence = %q", got)
	}
}

func TestConversationIDFromMessagesMatchesCompatibilityParser(t *testing.T) {
	bodies := []string{
		`{"model":"m","messages":[],"session_id":"session-top"}`,
		`{"model":"m","messages":[],"prompt_cache_key":"pck-wins","conversation_id":"legacy"}`,
		`{"model":"m","messages":[],"conversation":{"id":"conversation-object"}}`,
		`{"model":"m","messages":[],"metadata":{"session_id":"metadata-session"}}`,
		`{"model":"m","messages":[],"meta":{"conversationId":"meta-session"}}`,
		`{"model":"m","messages":[],"context":{"sessionId":"context-session"}}`,
		`{"model":"m","messages":[],"metadata":{"user_id":"{\"session_id\":\"claude-json\"}"}}`,
		`{"model":"m","messages":[]}`,
	}
	headers := []map[string]string{
		nil,
		{"Session-Id": "codex-header"},
		{"X-Claude-Code-Session-Id": "claude-header"},
		{"X-Claude-Code-Session-Id": "claude-header", "Session-Id": "codex-header"},
		{"X-CLI2API-Session": "explicit-header", "X-Claude-Code-Session-Id": "claude-header"},
	}
	for _, body := range bodies {
		envelope, err := translate.ParseMessagesEnvelope([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		for _, headerSet := range headers {
			req := httptest.NewRequest("POST", "/v1/messages", nil)
			for name, value := range headerSet {
				req.Header.Set(name, value)
			}
			want := conversationIDFromTestBody(t, req, []byte(body))
			got := conversationIDFromMessages(req, &envelope.Session)
			if got != want {
				t.Fatalf("body=%s headers=%v: envelope id=%q compatibility id=%q", body, headerSet, got, want)
			}
		}
	}
}
