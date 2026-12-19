package devin

import (
	"os"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Test-only catalog resets and fixture loader. Production refreshes the cache
// through refreshCatalog; these helpers keep tests isolated and deterministic.

func ClearCatalog() {
	catalogMu.Lock()
	defer catalogMu.Unlock()
	cachedCatalog = nil
	cachedLevels = nil
	cachedAt = time.Time{}
}

func LoadCatalogFixture(path string) ([]providers.ModelInfo, map[string][]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	return ParseCatalogJSON(raw)
}
