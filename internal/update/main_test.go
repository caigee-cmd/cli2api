package update

import (
	"os"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestMain(m *testing.M) {
	// github_test drives ListReleases against httptest loopback origins.
	providers.CloudDialGuardExempt.Store(true)
	os.Exit(m.Run())
}
