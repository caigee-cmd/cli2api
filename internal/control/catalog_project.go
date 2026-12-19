package control

import (
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// ProjectModels builds the L1 display catalog from Pool L0 snapshots. It never
// contacts upstream: runtime owns the only write path into AccountModelAllow.Catalog.
func ProjectModels(pool []AccountModelAllow, accountID string, mode CatalogMode) []map[string]any {
	var merged []map[string]any
	seen := map[string]map[string]any{}
	for _, item := range pool {
		if accountID != "" && item.AccountID != accountID {
			continue
		}
		provider := strings.TrimSpace(item.Provider)
		if provider == "" {
			continue
		}
		region := accounts.NormalizeRegion(item.Region)
		models := item.Catalog
		if models == nil && item.Models != nil {
			// Tests and ID-only merges: synthesize stub infos from routing IDs.
			models = stubCatalogFromIDs(item.Models)
		}
		for _, model := range models {
			publicKey := strings.TrimSpace(model.PublicModel)
			if publicKey == "" {
				publicKey = strings.TrimSpace(model.NativeModel)
			}
			if publicKey == "" {
				continue
			}
			key := publicKey + "@" + provider
			if mode == CatalogModeExpand {
				key += "@" + region
			}
			if existing, dup := seen[key]; dup {
				if mode == CatalogModeMerge {
					AddModelRegion(existing, region)
					MergeModelEntryCapabilities(existing, ModelCapabilitiesEntry(model))
					MergeModelEntryPricing(existing, ProviderModelEntry(model, provider))
				}
				continue
			}
			entry := ProviderModelEntry(model, provider)
			if mode == CatalogModeExpand {
				entry["region"] = region
			} else {
				AddModelRegion(entry, region)
			}
			seen[key] = entry
			merged = append(merged, entry)
		}
	}
	return merged
}

func stubCatalogFromIDs(ids []string) []providers.ModelInfo {
	out := make([]providers.ModelInfo, 0, len(ids))
	seen := map[string]struct{}{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		key := accounts.CanonicalModelID(id)
		if id == "" || key == "" || key == "auto" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, providers.ModelInfo{PublicModel: id, NativeModel: id})
	}
	return out
}
