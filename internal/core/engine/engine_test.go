package engine_test

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
)

func TestSelectAlwaysV2(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "legacy")
	t.Setenv("CLI2API_ENGINE_PCT", "0")
	t.Setenv("CLI2API_ENGINE_WORKBUDDY", "shadow")
	engine.Refresh()
	t.Cleanup(engine.Refresh)

	if got := engine.Global(); got != engine.ModeV2 {
		t.Fatalf("Global=%s", got)
	}
	if got := engine.ForProvider("workbuddy"); got != engine.ModeV2 {
		t.Fatalf("ForProvider=%s", got)
	}
	if got := engine.Select("workbuddy", "req1"); got != engine.ModeV2 {
		t.Fatalf("Select=%s", got)
	}
	if got := engine.Select("custom", ""); got != engine.ModeV2 {
		t.Fatalf("Select empty id=%s", got)
	}
}
