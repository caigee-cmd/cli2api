package updater

import (
	"os"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestMain(m *testing.M) {
	// Health checks in executor tests hit httptest loopback origins.
	providers.CloudDialGuardExempt.Store(true)
	os.Exit(m.Run())
}
