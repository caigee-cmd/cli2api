package workbuddy

import (
	"os"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestMain(m *testing.M) {
	// Package tests drive the adapter against httptest loopback origins.
	providers.CloudDialGuardExempt = true
	os.Exit(m.Run())
}
