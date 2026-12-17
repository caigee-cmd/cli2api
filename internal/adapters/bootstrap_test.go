package adapters_test

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/adapters"
	"github.com/caigee-cmd/cli2api/internal/core/registry"
)

func TestLoadBuiltins(t *testing.T) {
	r := registry.New()
	if err := adapters.LoadBuiltins(r); err != nil {
		t.Fatal(err)
	}
	snap := r.Snapshot()
	if len(snap.Specs) != 19 {
		t.Fatalf("specs=%d want 19", len(snap.Specs))
	}
}
