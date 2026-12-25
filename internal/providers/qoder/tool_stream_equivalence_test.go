package qoder

import (
	"encoding/json"
	"strings"
	"testing"
)

// Tool-tag markers are assembled from pieces so the fixtures stay plain text.
const (
	tagOpen  = "<" + "tool_call>"
	tagShut  = "</" + "tool_call>"
	tagPart  = "<" + "tool_"
	tagShutP = "</" + "tool_"
)

// sseOf marshals one Cosy envelope as an upstream data line. Building frames
// with json.Marshal keeps the fixtures readable (no hand-escaped quotes).
func sseOf(body map[string]any) string {
	raw, err := json.Marshal(map[string]any{"body": body})
	if err != nil {
		panic(err)
	}
	return "data: " + string(raw) + "\n\n"
}

func deltaFrame(delta map[string]any, finish any) map[string]any {
	return map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
}

func contentFrame(text string) string {
	return sseOf(deltaFrame(map[string]any{"content": text}, nil))
}

func reasoningFrame(text string) string {
	return sseOf(deltaFrame(map[string]any{"reasoning_content": text}, nil))
}

func finishFrame(reason string) string {
	return sseOf(deltaFrame(map[string]any{}, reason))
}

func usageFrame(prompt, completion int) string {
	return sseOf(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}}},
		"usage":   map[string]any{"prompt_tokens": prompt, "completion_tokens": completion},
	})
}

func errorFrame(message string) string {
	return sseOf(map[string]any{"error": map[string]any{"message": message, "code": "provider_error"}})
}

func structuredToolFrame(args string) string {
	return sseOf(deltaFrame(map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_1", "type": "function",
		"function": map[string]any{"name": "Bash", "arguments": args},
	}}}, nil))
}

// nestedBody wraps a content delta as a JSON-string body, the other upstream
// envelope shape decodeCosyPayload accepts.
func nestedBody(content string) string {
	inner, err := json.Marshal(deltaFrame(map[string]any{"content": content}, nil))
	if err != nil {
		panic(err)
	}
	outer, err := json.Marshal(map[string]any{"body": string(inner)})
	if err != nil {
		panic(err)
	}
	return string(outer)
}

// normaliseSSE strips the per-call random ids (chunk id, synthesised tool-call
// ids) and the timestamp so two runs of the same stream compare byte for byte.
func normaliseSSE(s string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			out = append(out, line)
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		if payload == "[DONE]" {
			out = append(out, line)
			continue
		}
		var v map[string]any
		if json.Unmarshal([]byte(payload), &v) == nil {
			if _, ok := v["id"]; ok {
				v["id"] = "ID"
			}
			if _, ok := v["created"]; ok {
				v["created"] = 0
			}
			if choices, ok := v["choices"].([]any); ok {
				for _, c := range choices {
					choice, ok := c.(map[string]any)
					if !ok {
						continue
					}
					delta, ok := choice["delta"].(map[string]any)
					if !ok {
						continue
					}
					calls, ok := delta["tool_calls"].([]any)
					if !ok {
						continue
					}
					for _, tc := range calls {
						call, ok := tc.(map[string]any)
						if !ok {
							continue
						}
						if _, ok := call["id"]; ok {
							call["id"] = "CALLID"
						}
					}
				}
			}
			b, _ := json.Marshal(v)
			payload = string(b)
		}
		out = append(out, "data: "+payload)
	}
	return strings.Join(out, "\n")
}

// TestToolTagRecoveryMatchesTwoStagePipeline is the equivalence oracle for
// folding tool-tag recovery into the single Cosy walk: for every branch of
// the recovery state machine the client bytes must equal what the old
// map-walk -> remarshal -> pipe -> typed-walk pipeline produced.
func TestToolTagRecoveryMatchesTwoStagePipeline(t *testing.T) {
	tag := tagOpen + " Bash {\"command\":\"pwd\"} " + tagShut
	allowed := map[string]struct{}{"Bash": {}, "Read": {}}

	cases := []struct {
		name     string
		upstream string
	}{
		{"plain-content", contentFrame("hello") + contentFrame(" world") + finishFrame("stop")},
		{"empty-stream", ""},
		{"done-only", "data: [DONE]\n\n"},
		{"whole-tag-one-frame", contentFrame(tag) + finishFrame("stop")},
		{"tag-split-mid-name", contentFrame("prefix "+tagPart) + contentFrame("call> Bash {\"command\":\"pwd\"} "+tagShut) + finishFrame("stop")},
		{"tag-split-mid-json", contentFrame(tagOpen+" Bash {\"comm") + contentFrame("and\":\"pwd\"} "+tagShut) + finishFrame("stop")},
		{"tag-split-close-tag", contentFrame(tagOpen+" Bash {} "+tagShutP) + contentFrame("call>") + finishFrame("stop")},
		{"prose-before-tag", contentFrame("[assistant asks] "+tag) + finishFrame("stop")},
		{"prose-after-tag", contentFrame(tag+" all done") + finishFrame("stop")},
		{"two-tags-one-stream", contentFrame(tag+tag) + finishFrame("stop")},
		{"undeclared-name", contentFrame(tagOpen+" Nope {} "+tagShut) + finishFrame("stop")},
		{"lt-that-is-not-a-tag", contentFrame("a < b and c > d") + finishFrame("stop")},
		{"bare-open-prefix-at-eof", contentFrame("trailing " + tagPart)},
		{"hold-cut-before-finish", contentFrame(tagOpen + " Bash {\"command\":\"pwd\"} ")},
		{"hold-then-usage", contentFrame(tagOpen+" Bash {} ") + usageFrame(3, 4) + contentFrame(tagShut) + finishFrame("stop")},
		{"hold-then-reasoning", contentFrame(tagOpen+" Bash {} ") + reasoningFrame("thinking") + contentFrame(tagShut) + finishFrame("stop")},
		{"hold-then-error", contentFrame(tagOpen+" Bash {} ") + errorFrame("upstream exploded")},
		{"structured-tools-only", structuredToolFrame("{\"command\":\"pwd\"}") + finishFrame("tool_calls")},
		{"structured-then-fake-xml", structuredToolFrame("{}") + contentFrame(tag) + finishFrame("tool_calls")},
		{"hold-then-structured", contentFrame("holding "+tagOpen) + structuredToolFrame("{}") + finishFrame("tool_calls")},
		{"reasoning-only", reasoningFrame("think") + finishFrame("stop")},
		{"usage-only", usageFrame(1, 2)},
		{"error-only", errorFrame("boom")},
		{"content-and-usage", sseOf(map[string]any{
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "hi"}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 5, "completion_tokens": 6},
		})},
		{"heartbeat-and-comments", ": keepalive\n\n" + contentFrame("x") + "\n\n" + finishFrame("stop")},
		{"malformed-frame-skipped", "data: {not json}\n\n" + contentFrame("ok") + finishFrame("stop")},
		{"finish-length", contentFrame(tag) + finishFrame("length")},
		{"nested-string-body", "data: " + nestedBody(tag) + "\n\n" + finishFrame("stop")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var want strings.Builder
			ref := recoverToolTagStreamReference(strings.NewReader(tc.upstream), allowed)
			refErr := writeOpenAIChunks(&want, ref, "m")
			ref.Close()
			if refErr != nil {
				t.Fatalf("reference: %v", refErr)
			}

			var got strings.Builder
			if err := writeOpenAIChunksWithToolTags(&got, strings.NewReader(tc.upstream), "m", allowed); err != nil {
				t.Fatalf("folded: %v", err)
			}
			if normaliseSSE(got.String()) != normaliseSSE(want.String()) {
				t.Fatalf("folded walk diverged from two-stage pipeline\n got: %s\nwant: %s", got.String(), want.String())
			}
		})
	}
}

// TestToolTagRecoveryNoToolsetKeepsRawContent guards the len(allowed)==0 path:
// without a declared toolset the fake XML must reach the client untouched.
func TestToolTagRecoveryNoToolsetKeepsRawContent(t *testing.T) {
	tag := tagOpen + " Bash {} " + tagShut
	upstream := contentFrame(tag) + finishFrame("stop")
	var got strings.Builder
	if err := writeOpenAIChunks(&got, strings.NewReader(upstream), "m"); err != nil {
		t.Fatal(err)
	}
	body := got.String()
	if !strings.Contains(body, "tool_call") {
		t.Fatalf("raw marker lost without a toolset: %s", body)
	}
	if strings.Contains(body, "tool_calls") {
		t.Fatalf("must not synthesise tool_calls without a toolset: %s", body)
	}
}

// BenchmarkToolTagStreamFolded vs BenchmarkToolTagStreamTwoStage measures the
// walk/goroutine/pipe saving on a stream that actually recovers a tool tag.
func benchmarkToolTagUpstream() string {
	tag := tagOpen + " Bash {\"command\":\"pwd\"} " + tagShut
	var b strings.Builder
	for i := 0; i < 200; i++ {
		b.WriteString(contentFrame("chunk "))
	}
	b.WriteString(contentFrame(tag))
	b.WriteString(finishFrame("stop"))
	return b.String()
}

func BenchmarkToolTagStreamFolded(b *testing.B) {
	upstream := benchmarkToolTagUpstream()
	allowed := map[string]struct{}{"Bash": {}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var out strings.Builder
		if err := writeOpenAIChunksWithToolTags(&out, strings.NewReader(upstream), "m", allowed); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkToolTagStreamTwoStage(b *testing.B) {
	upstream := benchmarkToolTagUpstream()
	allowed := map[string]struct{}{"Bash": {}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var out strings.Builder
		ref := recoverToolTagStreamReference(strings.NewReader(upstream), allowed)
		err := writeOpenAIChunks(&out, ref, "m")
		ref.Close()
		if err != nil {
			b.Fatal(err)
		}
	}
}
