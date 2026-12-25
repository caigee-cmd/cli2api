package zhipu

import (
	"encoding/json"
	"testing"

	legacy "github.com/caigee-cmd/cli2api/internal/providers/zhipu"
)

func TestPrepareBodyMatchesLegacy(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "shadow")
	t.Setenv("CLI2API_ENGINE_ZHIPU", "shadow")
	src := []byte(`{"model":"glm-4","messages":[{"role":"developer","content":"sys"},{"role":"user","content":"hi"}],"stream":false}`)
	got, _, err := PrepareBody(src)
	if err != nil {
		t.Fatal(err)
	}
	want := legacy.PrepareBody(src)
	var a, b map[string]any
	if json.Unmarshal(got, &a) != nil || json.Unmarshal(want, &b) != nil {
		t.Fatalf("unmarshal got/want")
	}
	if a["stream"] != true || b["stream"] != true {
		t.Fatalf("stream got=%v want=%v", a["stream"], b["stream"])
	}
	msgs, _ := a["messages"].([]any)
	if len(msgs) < 1 {
		t.Fatal("messages missing")
	}
	first, _ := msgs[0].(map[string]any)
	if first["role"] != "system" {
		t.Fatalf("role=%v want system", first["role"])
	}
}
