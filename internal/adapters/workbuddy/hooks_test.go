package workbuddy

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	legacy "github.com/caigee-cmd/cli2api/internal/providers/workbuddy"
)

func TestPrepareBodyMatchesLegacy(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "v2")
	engine.Refresh()
	t.Cleanup(engine.Refresh)

	cases := []string{
		`{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"m","messages":[{"role":"developer","content":"sys"},{"role":"user","content":"hi"}],"tool_choice":{"type":"auto"},"tools":[]}`,
		`{"model":"m","messages":[{"role":"assistant","tool_calls":[{"id":"1","type":"function","function":{"name":"a","arguments":"{}"}}]},{"role":"assistant","tool_calls":[{"id":"2","type":"function","function":{"name":"b","arguments":"{}"}}]}]}`,
		`{"model":"m","messages":[{"role":"system","content":"You are powered by WorkBuddy."},{"role":"user","content":"hi"}]}`,
	}
	for _, src := range cases {
		got, trace, err := PrepareBody([]byte(src))
		if err != nil {
			t.Fatalf("PrepareBody(%s): %v", src, err)
		}
		want := legacy.PrepareBody([]byte(src))
		if !bytes.Equal(compact(got), compact(want)) {
			t.Fatalf("adapter/legacy diverge\nadapter=%s\nlegacy=%s\ntrace=%v", got, want, trace)
		}
		if len(trace) == 0 {
			t.Fatalf("expected transform trace for %s", src)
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
