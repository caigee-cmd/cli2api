package command

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestSessionIDForStablePerConversation(t *testing.T) {
	first := sessionIDFor("acct-1", "conv-a")
	second := sessionIDFor("acct-1", "conv-a")
	if first == "" || first != second {
		t.Fatalf("stable session drifted: %q vs %q", first, second)
	}
	if sessionIDFor("acct-1", "conv-b") == first {
		t.Fatal("different conversations must not share x-session-id")
	}
	if sessionIDFor("acct-2", "conv-a") == first {
		t.Fatal("different accounts must not share x-session-id")
	}
	oneShot := sessionIDFor("acct-1", "")
	if oneShot == "" {
		t.Fatal("empty conversation must still mint a one-shot id")
	}
	if oneShot == sessionIDFor("acct-1", "") {
		t.Fatal("empty conversation must mint a fresh id each call")
	}
}

// Static harness-bypass guard: non-empty caller system must survive as text
// blocks. Empty system wires as "" — upstream then injects the CLI default
// agent prompt (~7.5K); that is a cloud-side invent, not gateway invent.
func TestBuildGenerateKeepsCallerSystemBlocks(t *testing.T) {
	req := translate.ChatRequest{
		Model:     "deepseek/deepseek-v4.1-flash",
		MaxTokens: json.RawMessage(`1024`),
		Messages: []translate.ChatMessage{
			{Role: "system", Content: "You are a JSON-only helper."},
			{Role: "user", Content: "ping"},
		},
	}
	raw, err := buildGenerateRequest(req, "deepseek/deepseek-v4.1-flash", 0)
	if err != nil {
		t.Fatal(err)
	}
	lower := strings.ToLower(string(raw))
	if !strings.Contains(lower, "json-only helper") {
		t.Fatalf("caller system missing from generate body: %s", trim(string(raw), 400))
	}
	for _, banned := range []string{
		"you are command code",
		"coding agent running in the command",
	} {
		if strings.Contains(lower, banned) {
			t.Fatalf("gateway injected CLI persona %q", banned)
		}
	}
}

func TestWireSystemEmptyDocumentsUpstreamInventRisk(t *testing.T) {
	if got := wireSystem(nil); got != "" {
		t.Fatalf("empty must be \"\", got %#v", got)
	}
}

func trim(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
