package translate

import (
	"testing"
)

func TestContentToStringJoinsTextParts(t *testing.T) {
	got := ContentToString([]any{
		map[string]any{"type": "text", "text": "a"},
		map[string]any{"type": "text", "text": "b"},
	})
	if got != "a\nb" {
		t.Fatalf("got %q", got)
	}
}
