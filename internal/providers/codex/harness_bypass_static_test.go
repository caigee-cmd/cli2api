package codex

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Static harness-bypass guard aligned with live probe
// (scripts/harness-bypass-probe against chatgpt.com/backend-api/codex):
// ChatGPT bodies must not invent the Codex CLI long instructions template.
func TestApplyChatGPTBodyDropsEmptyInstructions(t *testing.T) {
	in := []byte(`{"model":"gpt-6-luna","store":false,"instructions":"","input":[]}`)
	out := applyChatGPTBody(in)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(out, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["instructions"]; ok {
		t.Fatalf("empty instructions must be omitted, got %s", fields["instructions"])
	}
}

func TestEnsureCodexInstructionsDoesNotInjectCLIPersona(t *testing.T) {
	in := []byte(`{"model":"m","input":[]}`)
	out := ensureCodexInstructions(in)
	lower := strings.ToLower(string(out))
	for _, banned := range []string{
		"coding agent running in the codex cli",
		"terminal-based coding assistant",
	} {
		if strings.Contains(lower, banned) {
			t.Fatalf("protocol fill injected CLI persona %q: %s", banned, out)
		}
	}
}

func TestSessionIDForPrefersConversation(t *testing.T) {
	accountOnly := sessionIDFor(context.Background(), "acct-1")
	if accountOnly == "" {
		t.Fatal("account-scoped session id required")
	}
	ctx := providers.WithConversation(context.Background(), "codex-thread")
	withConv := sessionIDFor(ctx, "acct-1")
	if withConv == "" || withConv == accountOnly {
		t.Fatalf("conversation-scoped id = %q account-only = %q", withConv, accountOnly)
	}
	if again := sessionIDFor(ctx, "acct-1"); again != withConv {
		t.Fatalf("conversation session unstable: %q / %q", withConv, again)
	}
	if sessionIDFor(ctx, "acct-2") == withConv {
		t.Fatal("different accounts must not share conversation session ids")
	}
}
