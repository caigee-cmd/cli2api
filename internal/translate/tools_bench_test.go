package translate

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// portableToolsBody builds a tools array whose function names are already in
// the upstream alphabet, which is what every OpenAI/Anthropic-shaped client
// sends. Before the no-op fast path, the whole array was decoded and
// re-encoded for byte-identical output on every request.
func portableToolsBody(tools int) json.RawMessage {
	var b strings.Builder
	b.Grow(tools * 420)
	b.WriteString("[")
	for i := 0; i < tools; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"type":"function","function":{"name":"tool_%02d","description":"Tool %02d does a thing with a moderately long description so the schema has realistic size.","parameters":{"type":"object","properties":{"path":{"type":"string","description":"Path to read"},"limit":{"type":"integer","minimum":1}},"required":["path"],"additionalProperties":false}}}`, i, i)
	}
	b.WriteString("]")
	return json.RawMessage(b.String())
}

func benchmarkSanitize(tools int) func(*testing.B) {
	raw := portableToolsBody(tools)
	return func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			req := ChatRequest{Tools: raw}
			if names := SanitizeChatToolNames(&req); len(names) != 0 {
				b.Fatalf("unexpected rewrite: %v", names)
			}
			if string(req.Tools) != string(raw) {
				b.Fatal("tools were rewritten")
			}
		}
	}
}

func BenchmarkSanitizeChatToolNamesPortable8(b *testing.B)  { benchmarkSanitize(8)(b) }
func BenchmarkSanitizeChatToolNamesPortable40(b *testing.B) { benchmarkSanitize(40)(b) }

// BenchmarkSanitizeChatToolNamesRewrite keeps the rewriting path covered so the
// fast path cannot silently skip work that the upstream actually needs.
func BenchmarkSanitizeChatToolNamesRewrite(b *testing.B) {
	raw := json.RawMessage(`[{"type":"function","function":{"name":"fs.read","description":"Read","parameters":{"type":"object","properties":{}}}}]`)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		req := ChatRequest{Tools: raw}
		names := SanitizeChatToolNames(&req)
		if names["fs_read"] != "fs.read" {
			b.Fatalf("expected rewrite, got %v", names)
		}
	}
}
