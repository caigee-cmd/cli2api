package kimi

import (
	"encoding/json"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	legacy "github.com/caigee-cmd/cli2api/internal/providers/kimi"
)

func TestPrepareBodyMatchesLegacy(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "shadow")
	t.Setenv("CLI2API_ENGINE_KIMI", "shadow")
	engine.Refresh()
	t.Cleanup(engine.Refresh)
	src := []byte(`{"model":"kimi-k2","messages":[{"role":"developer","content":"sys"},{"role":"user","content":"hi"}],"stream":false}`)
	got, _, err := PrepareBody(src)
	if err != nil {
		t.Fatal(err)
	}
	want := legacy.PrepareBody(src)
	var a, b map[string]any
	if json.Unmarshal(got, &a) != nil || json.Unmarshal(want, &b) != nil {
		t.Fatal("unmarshal")
	}
	if a["stream"] != true || b["stream"] != true {
		t.Fatalf("stream a=%v b=%v", a["stream"], b["stream"])
	}
	opts, _ := a["stream_options"].(map[string]any)
	if opts["include_usage"] != true {
		t.Fatalf("stream_options=%#v", opts)
	}
	msgs, _ := a["messages"].([]any)
	first, _ := msgs[0].(map[string]any)
	if first["role"] != "system" {
		t.Fatalf("role=%v", first["role"])
	}
}
