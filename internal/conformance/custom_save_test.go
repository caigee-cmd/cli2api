package conformance_test

import (
	"context"
	"testing"

	adaptercustom "github.com/caigee-cmd/cli2api/internal/adapters/custom"
	"github.com/caigee-cmd/cli2api/internal/conformance"
)

func TestLightSaveCustom(t *testing.T) {
	spec, err := adaptercustom.Spec()
	if err != nil {
		t.Fatal(err)
	}
	if err := conformance.LightSave(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
}
