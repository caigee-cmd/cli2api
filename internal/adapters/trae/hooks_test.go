package trae

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	legacy "github.com/caigee-cmd/cli2api/internal/providers/trae"
)

func TestLivePrepareBodyObjHonorsEngineV2PrimaryScene(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "v2")
	engine.Refresh()
	t.Cleanup(engine.Refresh)

	body := map[string]any{
		"model":    "glm-5.3",
		"stream":   false,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}
	legacy.PrepareBodyObj(body, legacy.PrimaryScene)
	if body["stream"] != true {
		t.Fatalf("live map path must force stream, got %#v", body["stream"])
	}
	if body["function"] != legacy.PrimaryScene {
		t.Fatalf("live map path must keep PrimaryScene, got %#v", body["function"])
	}
}

func TestLivePrepareBodyObjHonorsSecondaryScene(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "v2")
	engine.Refresh()
	t.Cleanup(engine.Refresh)

	body := map[string]any{
		"model":    "kimi-k2.6",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}
	legacy.PrepareBodyObj(body, legacy.SecondaryScene)
	if body["function"] != legacy.SecondaryScene {
		t.Fatalf("secondary scene must survive v2, got %#v", body["function"])
	}
}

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
		want := legacy.PrepareBody([]byte(src), legacy.PrimaryScene)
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
