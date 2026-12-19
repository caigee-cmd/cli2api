package conformance

import (
	"context"
	"fmt"

	"github.com/caigee-cmd/cli2api/internal/providerspec"
)

// LightSave validates a custom Spec before persist (W12–13). Runs C1/C5/C8 only.
func LightSave(ctx context.Context, s providerspec.Spec) error {
	_ = ctx
	if err := s.Validate(); err != nil {
		return fmt.Errorf("C0 validate: %w", err)
	}
	res := Run(ctx, Harness{Spec: s, Live: false})
	var failed []string
	for _, c := range res.Cases {
		switch c.ID {
		case C1Catalog, C5Errors, C8Transform:
			if !c.OK {
				failed = append(failed, fmt.Sprintf("%s:%s", c.ID, c.Message))
			}
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("light conformance failed: %v", failed)
	}
	return nil
}
