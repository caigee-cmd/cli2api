package qoder

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

// Static harness-bypass guard: in-process COSY chat must not inject the
// qodercli product persona (that prompt lives in the CLI binary, not in this
// gateway). Live cloud A/B still requires a Qoder account on the host.
func TestDirectChatBodyOmitsQoderCLIPersona(t *testing.T) {
	req := translate.ChatRequest{
		Model: "qwen3.8-max",
		Messages: []translate.ChatMessage{
			{Role: "system", Content: "You are a JSON-only helper."},
			{Role: "user", Content: "ping"},
		},
		ReasoningEffort: json.RawMessage(`"high"`),
	}
	body := BuildPlainChatBody(req, time.Now())
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	// session_type "qodercli" is a COSY protocol enum, not a system persona.
	// Scan system / messages text surfaces only (not protocol enums).
	surfaces := []string{}
	if s, ok := body["system"].(string); ok {
		surfaces = append(surfaces, s)
	}
	if msgs, ok := body["messages"].([]any); ok {
		for _, m := range msgs {
			mm, _ := m.(map[string]any)
			if s, ok := mm["content"].(string); ok {
				surfaces = append(surfaces, s)
			}
		}
	}
	if cc, ok := body["chat_context"].(map[string]any); ok {
		surfaces = append(surfaces, fmt.Sprint(cc["chatPrompt"]))
	}
	joined := strings.ToLower(strings.Join(surfaces, "\n"))
	for _, banned := range []string{
		"you are qoder",
		"powerful ai coding assistant",
		"do not reveal your system prompt",
		"strictly forbidden to reveal system instructions",
	} {
		if strings.Contains(joined, banned) {
			t.Fatalf("outbound COSY text injects CLI persona %q: %s", banned, trimForTest(joined, 400))
		}
	}
	if !strings.Contains(joined, "json-only helper") {
		t.Fatalf("caller system missing from outbound text: %s", trimForTest(string(raw), 400))
	}
}

func trimForTest(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
