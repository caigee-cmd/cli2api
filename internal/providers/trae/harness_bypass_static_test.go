package trae

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// Static harness-bypass guard: Solo chat mapping must not inject Trae IDE /
// libharness product persona text. Live llm_utils_chat A/B still needs an
// account on the host.
func TestApplySoloChatFieldsOmitsTraeIDEPersona(t *testing.T) {
	obj := map[string]any{
		"model": "glm-5.2",
		"messages": []any{
			map[string]any{"role": "system", "content": "You are a JSON-only helper."},
			map[string]any{"role": "user", "content": "ping"},
		},
	}
	req := translate.ChatRequest{
		Model:           "glm-5.2",
		ReasoningEffort: json.RawMessage(`"high"`),
	}
	caps := providers.ModelCapabilities{
		Reasoning:        true,
		ReasoningOptions: []string{"low", "high", "xhigh"},
		MaxMode:          true,
	}
	applySoloChatFields(obj, req, false, "", caps, "uid-1", "session-1")
	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	lower := strings.ToLower(string(raw))
	for _, banned := range []string{
		"you are trae",
		"libharness",
		"solo agent running in",
		"bytedance",
	} {
		if strings.Contains(lower, banned) {
			t.Fatalf("outbound Solo body injects IDE persona %q: %s", banned, string(raw))
		}
	}
}
