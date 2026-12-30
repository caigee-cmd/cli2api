package control

import (
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// ProjectModels builds the L1 display catalog from Pool L0 snapshots. It never
// contacts upstream: runtime owns the only write path into AccountModelAllow.Catalog.
func ProjectModels(pool []AccountModelAllow, accountID string, mode CatalogMode) []map[string]any {
	return projectModels(pool, accountID, mode, false)
}

// FilterGatewayCatalog applies key grants and account model selection before
// merging capabilities from sources the request can route to.
func FilterGatewayCatalog(models []map[string]any, pool []AccountModelAllow, identity auth.Identity) []map[string]any {
	aggregationOnly := identity.ModelAggregation && accounts.IsAggregationOnly(identity.AllowedProviders)
	for _, account := range pool {
		if !aggregationOnly && !identity.AllowsProvider(account.Provider) {
			continue
		}
		if account.ModelsRestricted || (!aggregationOnly && !identity.AllowsProviderRegion(account.Provider, account.Region)) {
			pool = grantedCatalogAccounts(pool, identity, aggregationOnly)
			models = projectModels(pool, "", CatalogModeMerge, true)
			break
		}
	}
	if !identity.ModelAggregation {
		models = EnsureProvenModels(models, pool)
	}
	models = FilterModelsByAccountAllow(models, identity, pool)
	return FilterModelsForIdentity(identity, models)
}

// GatewayAggregationMembers preserves each granted region's capabilities
// until the aggregation's configured members have been resolved.
func GatewayAggregationMembers(pool []AccountModelAllow, identity auth.Identity) []map[string]any {
	aggregationOnly := identity.ModelAggregation && accounts.IsAggregationOnly(identity.AllowedProviders)
	return projectModels(grantedCatalogAccounts(pool, identity, aggregationOnly), "", CatalogModeExpand, true)
}

func grantedCatalogAccounts(pool []AccountModelAllow, identity auth.Identity, aggregationOnly bool) []AccountModelAllow {
	if aggregationOnly || len(identity.AllowedProviders) == 0 {
		return pool
	}
	granted := make([]AccountModelAllow, 0, len(pool))
	for _, account := range pool {
		if identity.AllowsProviderRegion(account.Provider, account.Region) {
			granted = append(granted, account)
		}
	}
	return granted
}

func projectModels(pool []AccountModelAllow, accountID string, mode CatalogMode, enabledOnly bool) []map[string]any {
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
			if enabledOnly && item.ModelsRestricted && !accountServesModel(item, modelAllowKey(publicKey)) {
				continue
			}
			key := publicKey + "@" + provider
			if mode == CatalogModeExpand {
				key += "@" + region
			}
			if existing, dup := seen[key]; dup {
				if mode == CatalogModeMerge || enabledOnly {
					MergeModelEntryCapabilities(existing, ModelCapabilitiesEntry(model))
					MergeModelEntryPricing(existing, ProviderModelEntry(model, provider))
				}
				if mode == CatalogModeMerge {
					AddModelRegion(existing, region)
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
