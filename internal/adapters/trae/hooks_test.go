package trae

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	legacy "github.com/caigee-cmd/cli2api/internal/providers/trae"
)

func TestPrepareBodyMatchesLegacy(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "v2")
	engine.Refresh()
	t.Cleanup(engine.Refresh)

	cases := []string{
		`{"model":"glm-5.3","stream":false,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"t","parameters":{"type":"object"}}}],"tool_choice":{"type":"function","function":{"name":"t"}}}`,
		`{"model":"glm-5.3","messages":[{"role":"assistant","tool_calls":[{"id":"1","type":"function","function":{"name":"a","arguments":"{}"}}],"content":"ok"}]}`,
	}
	for _, src := range cases {
		got, trace, err := PrepareBody([]byte(src))
		if err != nil {
			t.Fatalf("PrepareBody: %v", err)
		}
		want := legacy.PrepareBody([]byte(src), "")
		if !bytes.Equal(compact(got), compact(want)) {
			t.Fatalf("adapter/legacy diverge\nadapter=%s\nlegacy=%s\ntrace=%v", got, want, trace)
		}
		if len(trace) == 0 {
			t.Fatalf("expected transform trace")
		}
	}
}

func compact(b []byte) []byte {
	var buf bytes.Buffer
	if json.Compact(&buf, b) != nil {
		return b
	}
	return buf.Bytes()
}
