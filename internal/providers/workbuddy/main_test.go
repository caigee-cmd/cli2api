package workbuddy

import (
	"os"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestMain(m *testing.M) {
	// Package tests drive the adapter against httptest loopback origins.
	providers.CloudDialGuardExempt.Store(true)
	// Keep catalog version discovery hermetic: without an explicit pin,
	// WarmAsync can fetch the live npm feed and change the UA mid-test.
	_ = os.Setenv("CLI2API_WORKBUDDY_CN_VERSION", CLIVersion)
	_ = os.Setenv("CLI2API_WORKBUDDY_GLOBAL_VERSION", CLIVersion)
	os.Exit(m.Run())
}
