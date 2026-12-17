package engine_test

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
)

func TestSelectPCT(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "v2")
	t.Setenv("CLI2API_ENGINE_PCT", "0")
	engine.Refresh()
	if got := engine.Select("workbuddy", "req1"); got != engine.ModeLegacy {
		t.Fatalf("pct0 got %s", got)
	}
	t.Setenv("CLI2API_ENGINE_PCT", "100")
	if got := engine.Select("workbuddy", "req1"); got != engine.ModeV2 {
		t.Fatalf("pct100 got %s", got)
	}
}

func TestProviderOverride(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "legacy")
	t.Setenv("CLI2API_ENGINE_WORKBUDDY", "shadow")
	engine.Refresh()
	if got := engine.ForProvider("workbuddy"); got != engine.ModeShadow {
		t.Fatalf("got %s", got)
	}
}
