package translate

import (
	"fmt"
	"strings"
	"testing"
)

// responsesBenchBody builds a Codex-shaped Responses body: a namespaced tool
// plus a long input, so the per-request cost of touching the whole body is
// visible next to the cost of touching only the tool members.
func responsesBenchBody(turns int) []byte {
	var b strings.Builder
	b.Grow(1024 + turns*260)
	b.WriteString(`{"model":"gpt-6-2sol","stream":true,"store":false,"instructions":"You are a coding agent working in a large repository.",`)
	b.WriteString(`"tools":[{"type":"namespace","name":"fs","tools":[{"type":"function","name":"read","description":"Read a file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}]},`)
	b.WriteString(`{"type":"function","name":"shell","description":"Run a command","parameters":{"type":"object","properties":{"cmd":{"type":"string"}},"required":["cmd"]}}],`)
	b.WriteString(`"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Inspect the routing layer and summarize the retry budget semantics."}]}`)
	for i := 0; i < turns; i++ {
		fmt.Fprintf(&b, `,{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Turn %d: the retry budget is consumed per failure kind and the wall clock is bounded."}]}`, i)
		fmt.Fprintf(&b, `,{"type":"message","role":"user","content":[{"type":"input_text","text":"Continue with the session affinity and cooldown decision details, turn %d."}]}`, i)
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

// BenchmarkResponseToolNamesFromBody is the path the gateway used to take: copy
// the whole body, then parse it again just to read the tool declarations.
func BenchmarkResponseToolNamesFromBody(b *testing.B) {
	body := responsesBenchBody(120)
	req, err := ParseNativeResponses(body)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if names := ResponseToolNames(req.Body()); len(names) == 0 {
			b.Fatal("expected namespaced tool names")
		}
	}
}

// BenchmarkNativeResponsesToolNames parses the body once and reads the tool
// members that ParseNativeResponses already decoded.
func BenchmarkNativeResponsesToolNames(b *testing.B) {
	body := responsesBenchBody(120)
	req, err := ParseNativeResponses(body)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if names := req.ToolNames(); len(names) == 0 {
			b.Fatal("expected namespaced tool names")
		}
	}
}
