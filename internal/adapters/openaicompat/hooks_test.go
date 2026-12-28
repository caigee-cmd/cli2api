package openaicompat

import (
	"encoding/json"
	"testing"

	legacy "github.com/caigee-cmd/cli2api/internal/providers/openaicompat"
)

func TestPrepareBodyMatchesLegacy(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "shadow")
	t.Setenv("CLI2API_ENGINE_OPENAICOMPAT", "shadow")
	src := []byte(`{"model":"gpt","messages":[{"role":"user","content":"hi"}],"stream":false}`)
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
}
