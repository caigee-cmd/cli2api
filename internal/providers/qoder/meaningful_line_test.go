package qoder

import (
	"encoding/json"
	"strings"
	"testing"
)

// meaningfulDataLineReference is the pre-typed implementation: a
// map[string]any per data line plus frameFromBody. Kept in the test so the
// typed decode is proven to agree on every frame shape the peek can see.
func meaningfulDataLineReference(payload string) bool {
	if payload == "" || payload == "[DONE]" {
		return false
	}
	var outer map[string]any
	if json.Unmarshal([]byte(payload), &outer) != nil {
		return false
	}
	body := outer
	if nested, ok := outer["body"]; ok {
		switch typed := nested.(type) {
		case string:
			var inner map[string]any
			if json.Unmarshal([]byte(typed), &inner) == nil {
				body = inner
			}
		case map[string]any:
			body = typed
		}
	}
	frame := frameFromBody(body, nil)
	return frame.content != "" || frame.reasoning != "" || len(frame.tools) > 0 || frame.finish != "" || frame.usage != nil || frame.errText != ""
}

// meaningfulLineCases covers the shapes ensureMeaningfulUpstream sees before
// the first client byte: heartbeats, real deltas, terminal frames, usage-only
// frames, error envelopes and the nested Cosy "body" string.
var meaningfulLineCases = []struct {
	name    string
	payload string
	want    bool
}{
	{"empty", "", false},
	{"done", "[DONE]", false},
	{"not-json", "ping", false},
	{"broken-json", `{"body":`, false},
	{"heartbeat-empty-delta", `{"body":{"choices":[{"delta":{},"finish_reason":null}]}}`, false},
	{"heartbeat-no-choices", `{"body":{"choices":[]}}`, false},
	{"heartbeat-null-delta", `{"body":{"choices":[{"delta":null,"finish_reason":null}]}}`, false},
	{"empty-content", `{"body":{"choices":[{"delta":{"content":""}}]}}`, false},
	{"empty-tool-calls", `{"body":{"choices":[{"delta":{"tool_calls":[]}}]}}`, false},
	{"null-tool-calls", `{"body":{"choices":[{"delta":{"tool_calls":null}}]}}`, false},
	{"null-usage", `{"body":{"usage":null,"choices":[{"delta":{}}]}}`, false},
	{"content", `{"body":{"choices":[{"delta":{"content":"hi"}}]}}`, true},
	{"reasoning", `{"body":{"choices":[{"delta":{"reasoning_content":"think"}}]}}`, true},
	{"finish", `{"body":{"choices":[{"delta":{},"finish_reason":"stop"}]}}`, true},
	{"usage", `{"body":{"usage":{"prompt_tokens":1},"choices":[{"delta":{}}]}}`, true},
	{"usage-empty-object", `{"body":{"usage":{},"choices":[{"delta":{}}]}}`, true},
	{"tools", `{"body":{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"Bash","arguments":"{}"}}]}}]}}`, true},
	{"message-not-delta", `{"body":{"choices":[{"message":{"content":"hi"}}]}}`, true},
	{"error", `{"body":{"error":{"message":"boom","code":"x"}}}`, true},
	{"error-quota", `{"body":{"error":{"message":"insufficient quota","code":"insufficient_quota"}}}`, true},
	{"busy-code", `{"code":"10605","message":"{\"code\":\"10605\",\"retryAfterSeconds\":3}"}`, true},
	{"bare-content", `{"choices":[{"delta":{"content":"hi"}}]}`, true},
	{"bare-heartbeat", `{"choices":[{"delta":{},"finish_reason":null}]}`, false},
	{"nested-string-body", `{"body":"{\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}"}`, true},
	{"nested-string-heartbeat", `{"body":"{\"choices\":[{\"delta\":{},\"finish_reason\":null}]}"}`, false},
	{"nested-string-unparseable", `{"body":"not json","code":"10605","message":"{\"code\":\"10605\",\"retryAfterSeconds\":3,\"message\":\"queued\"}"}`, true},
	{"nested-string-unparseable-plain-message", `{"body":"not json","code":"10605","message":"queued"}`, false},
	{"nested-string-empty", `{"body":""}`, false},
}

func TestMeaningfulDataLineTypedMatchesReference(t *testing.T) {
	for _, tc := range meaningfulLineCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := meaningfulDataLine(tc.payload); got != tc.want {
				t.Fatalf("typed=%v want=%v payload=%s", got, tc.want, tc.payload)
			}
			if got := meaningfulDataLineReference(tc.payload); got != tc.want {
				t.Fatalf("reference=%v want=%v payload=%s", got, tc.want, tc.payload)
			}
		})
	}
}

// A frame the typed decoder rejects is also skipped by walkUpstreamCosy, so
// the peek must not treat it as meaningful and hand the client an empty
// stream. This is the one place where typed and map decode differ on
// purpose: the map path tolerated a non-string finish_reason / content.
func TestMeaningfulDataLineRejectsFramesRelayWouldDrop(t *testing.T) {
	malformed := []string{
		`{"body":{"choices":[{"delta":{"content":"hi"},"finish_reason":123}]}}`,
		`{"body":{"choices":[{"delta":{"content":["not","a","string"]}}]}}`,
		`{"body":{"choices":[{"delta":{"content":"hi"}}],"message":42}}`,
	}
	for _, payload := range malformed {
		if meaningfulDataLine(payload) {
			t.Fatalf("typed peek accepted a frame the relay drops: %s", payload)
		}
		var emitted int
		err := walkUpstreamCosy(strings.NewReader("data: "+payload+"\n\n"), func(cosyPayload) error {
			emitted++
			return nil
		})
		if err != nil || emitted != 0 {
			t.Fatalf("relay emitted=%d err=%v for %s", emitted, err, payload)
		}
	}
}

func BenchmarkMeaningfulDataLineHeartbeatTyped(b *testing.B) {
	line := `{"body":{"choices":[{"delta":{},"finish_reason":null}]}}`
	b.SetBytes(int64(len(line)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if meaningfulDataLine(line) {
			b.Fatal("heartbeat must not be meaningful")
		}
	}
}

func BenchmarkMeaningfulDataLineHeartbeatReference(b *testing.B) {
	line := `{"body":{"choices":[{"delta":{},"finish_reason":null}]}}`
	b.SetBytes(int64(len(line)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if meaningfulDataLineReference(line) {
			b.Fatal("heartbeat must not be meaningful")
		}
	}
}
