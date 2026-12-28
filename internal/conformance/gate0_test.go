package conformance_test

import (
	"context"
	"testing"

	adaptercustom "github.com/caigee-cmd/cli2api/internal/adapters/custom"
	adapterwb "github.com/caigee-cmd/cli2api/internal/adapters/workbuddy"
	"github.com/caigee-cmd/cli2api/internal/conformance"
	"github.com/caigee-cmd/cli2api/internal/core/policy"
	"github.com/caigee-cmd/cli2api/internal/providerspec"
)

func TestGate0WorkBuddyConformance(t *testing.T) {
	spec, err := adapterwb.Spec()
	if err != nil {
		t.Fatal(err)
	}
	reg := providerspec.NewRegistry()
	if err := reg.Register(spec); err != nil {
		t.Fatal(err)
	}
	res := conformance.Run(context.Background(), conformance.Harness{
		Spec:         spec,
		TransformIDs: adapterwb.TransformIDs(),
		PrepareBody:  adapterwb.PrepareBody,
		Live:         false,
	})
	if !res.OK {
		for _, c := range res.Cases {
			if !c.OK {
				t.Errorf("%s %s: %s", c.ID, c.Name, c.Message)
			}
		}
	}
}

func TestGate0CustomConformance(t *testing.T) {
	spec, err := adaptercustom.Spec()
	if err != nil {
		t.Fatal(err)
	}
	if err := providerspec.NewRegistry().Register(spec); err != nil {
		t.Fatal(err)
	}
	res := conformance.Run(context.Background(), conformance.Harness{
		Spec:         spec,
		TransformIDs: adaptercustom.TransformIDs(),
		PrepareBody:  adaptercustom.PrepareBody,
		Live:         false,
	})
	if !res.OK {
		for _, c := range res.Cases {
			if !c.OK {
				t.Errorf("%s %s: %s", c.ID, c.Name, c.Message)
			}
		}
	}
}

func TestOperatorTransformRejected(t *testing.T) {
	err := policy.Register("evil.invent", policy.ClassOperator, func(body map[string]any) policy.TraceEntry {
		return policy.TraceEntry{Class: policy.ClassOperator}
	})
	if err == nil {
		t.Fatal("expected operator register to fail")
	}
}
