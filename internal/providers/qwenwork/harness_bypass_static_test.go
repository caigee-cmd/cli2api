package qwenwork

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestSessionIDForStableAcrossTurns(t *testing.T) {
	first := sessionIDFor("acct-1", "uid-1", "conv-a")
	second := sessionIDFor("acct-1", "uid-1", "conv-a")
	if first == "" || first != second {
		t.Fatalf("stable session = %q / %q", first, second)
	}
	body := buildChatBody(translate.ChatRequest{
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "qwen3-coder-plus", 0, providers.ModelCapabilities{}, false, first)
	if body["session_id"] != first {
		t.Fatalf("session_id = %#v want %q", body["session_id"], first)
	}
	if sessionIDFor("acct-2", "uid-2", "conv-a") == first {
		t.Fatal("different accounts must not share session ids")
	}
	if sessionIDFor("acct-1", "uid-1", "") != "" {
		t.Fatal("empty conversation must not invent a session id")
	}
}

// Static harness-bypass guard: QwenWork COSY body must keep caller system and
// must not embed a QwenWork/desktop product persona string.
func TestBuildChatBodyOmitsQwenDesktopPersona(t *testing.T) {
	req := translate.ChatRequest{
		Model: "qwen3-coder-plus",
		Messages: []translate.ChatMessage{
			{Role: "system", Content: "You are a JSON-only helper."},
			{Role: "user", Content: "ping"},
		},
	}
	body := buildChatBody(req, "qwen3-coder-plus", 8192, providers.ModelCapabilities{}, true, "")
	sys, _ := body["system"].(string)
	if !strings.Contains(sys, "JSON-only helper") {
		t.Fatalf("caller system missing: %q", sys)
	}
	raw, _ := json.Marshal(body)
	lower := strings.ToLower(string(raw))
	for _, banned := range []string{
		"you are qwen",
		"qwenwork desktop",
		"do not reveal your system prompt",
	} {
		if strings.Contains(lower, banned) {
			t.Fatalf("outbound injects desktop persona %q", banned)
		}
	}
}
