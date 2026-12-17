package engine_test

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
)

func TestDiffBodiesCountsMismatch(t *testing.T) {
	n := engine.DiffBodies("workbuddy",
		[]byte(`{"stream":true,"a":1}`),
		[]byte(`{"stream":true}`),
	)
	if n != 1 {
		t.Fatalf("mismatch=%d", n)
	}
}
