package policy_test

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/policy"
)

func TestForbidOperatorRegistration(t *testing.T) {
	err := policy.Register("x.invent", policy.ClassOperator, func(body map[string]any) policy.TraceEntry {
		return policy.TraceEntry{}
	})
	if err == nil {
		t.Fatal("operator must be rejected")
	}
}
