package workbuddy

import (
	"testing"
)

// Static harness-bypass guard: EnsureLeadingSystem must not replace a real
// caller system prompt with the WorkBuddy/desktop persona. It may only fill a
// protocol placeholder when the leading system slot is missing/empty (11128).
func TestEnsureLeadingSystemKeepsCallerSystem(t *testing.T) {
	body := map[string]any{
		"messages": []any{
			map[string]any{"role": "system", "content": "You are a JSON-only helper."},
			map[string]any{"role": "user", "content": "ping"},
		},
	}
	EnsureLeadingSystem(body)
	list, _ := body["messages"].([]any)
	first, _ := list[0].(map[string]any)
	if first["content"] != "You are a JSON-only helper." {
		t.Fatalf("caller system rewritten: %#v", first["content"])
	}
}

func TestEnsureLeadingSystemPlaceholderOnlyWhenMissing(t *testing.T) {
	body := map[string]any{
		"messages": []any{
			map[string]any{"role": "user", "content": "ping"},
		},
	}
	EnsureLeadingSystem(body)
	list, _ := body["messages"].([]any)
	first, _ := list[0].(map[string]any)
	if first["role"] != "system" || first["content"] != "You are a helpful assistant." {
		t.Fatalf("expected neutral protocol placeholder, got %#v", first)
	}
}
