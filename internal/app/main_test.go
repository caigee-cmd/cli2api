package app_test

import (
	"os"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestMain(m *testing.M) {
	// Regression tests hook Qoder Direct at httptest loopback origins.
	providers.CloudDialGuardExempt.Store(true)
	os.Exit(m.Run())
}
