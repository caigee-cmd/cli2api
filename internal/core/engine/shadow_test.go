package engine_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
)

func TestMaybePrepareJSONRunsUnderLegacyEnv(t *testing.T) {
	// Outbound prepare is exclusive Spec+Hooks; ENGINE env is ignored.
	t.Setenv("CLI2API_ENGINE", "legacy")
	engine.Refresh()
	t.Cleanup(engine.Refresh)
	src := []byte(`{"stream":false}`)
	got := engine.MaybePrepareJSON(context.Background(), "kimi", src, func(m map[string]any) bool {
		m["stream"] = true
		return true
	})
	var obj map[string]any
	if json.Unmarshal(got, &obj) != nil || obj["stream"] != true {
		t.Fatalf("got=%s", got)
	}
}

func TestUnmarshalIntoMapReplaces(t *testing.T) {
	dst := map[string]any{"old": true}
	if err := engine.UnmarshalIntoMap(dst, []byte(`{"new":1}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := dst["old"]; ok || dst["new"] != float64(1) {
		t.Fatalf("dst=%#v", dst)
	}
}
