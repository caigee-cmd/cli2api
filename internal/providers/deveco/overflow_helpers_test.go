package deveco

import (
	"encoding/json"
	"strings"
)

// rewriteContextOverflowBody is a test-only inspector for the non-stream
// overflow normalization performed by normalizeContextOverflowPayload.
func rewriteContextOverflowBody(text string) string {
	trimmed := strings.TrimSpace(text)
	if !overflowPayloadMaybe(trimmed) {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal([]byte(trimmed), &payload) != nil {
		return ""
	}
	normalized := normalizeContextOverflowPayload(payload)
	if normalized == nil {
		return ""
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return ""
	}
	return string(encoded)
}
