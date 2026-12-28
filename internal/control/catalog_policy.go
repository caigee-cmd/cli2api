package control

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

var modelsBoolCapFields = []string{"supports_max_mode", "can_disable_thinking"}

func AddModelRegion(entry map[string]any, region string) {
	region = strings.TrimSpace(region)
	if region == "" {
		return
	}
	for _, existing := range EntryModelRegions(entry) {
		if existing == region {
			return
		}
	}
	entry["regions"] = append(EntryModelRegions(entry), region)
}

func EntryModelRegions(entry map[string]any) []string {
	if raw, ok := entry["regions"].([]string); ok {
		return raw
	}
	if region, ok := entry["region"].(string); ok {
		region = strings.TrimSpace(region)
		if region != "" {
			return []string{region}
		}
	}
	return nil
}

// MergeModelEntryCapabilities folds a later source entry into the merged one.
// Numeric capabilities use the smallest maximum every source declares, and
// boolean capabilities are ANDed.
func MergeModelEntryCapabilities(merged, incoming map[string]any) {
	mergeReasoningOptions(merged, incoming)
	mergeMaximumCapability(merged, incoming, "catalog_context_length", "catalog_context_length_max", "")
	mergeMaximumCapability(merged, incoming, "prompt_max_tokens", "prompt_max_tokens_max", "")
	mergeMaximumCapability(merged, incoming, "max_output_tokens", "max_output_tokens_max", "")
	for _, field := range modelsBoolCapFields {
		if value, ok := incoming[field].(bool); ok && !value {
			merged[field] = false
		}
	}
	// Image input survives a merge only when every source declares it: the
	// merged entry is one route, so a failover to a region without image
	// support would reject the image the client already sent. A source that
	// omits the field makes no claim and is left to the other sources, which
	// keeps providers that never declare image support (Trae, Command, Zhipu)
	// from appearing as an explicit "false".
	if supported, ok := incoming["supports_images"].(bool); ok {
		if supported {
			if _, present := merged["supports_images"]; !present {
				merged["supports_images"] = true
			}
		} else if _, present := merged["supports_images"]; present {
			merged["supports_images"] = false
		}
	}
}

func mergeMaximumCapability(merged, incoming map[string]any, baseField, maxField, fallbackField string) {
	left, leftOK := declaredMaximum(merged, baseField, maxField, fallbackField)
	right, rightOK := declaredMaximum(incoming, baseField, maxField, fallbackField)
	if !leftOK || !rightOK {
		delete(merged, baseField)
		delete(merged, maxField)
		return
	}
	if right < left {
		left = right
	}
	merged[baseField] = left
	delete(merged, maxField)
}

func declaredMaximum(entry map[string]any, baseField, maxField, fallbackField string) (int, bool) {
	base, baseOK := catalogInt(entry[baseField])
	maximum, maxOK := catalogInt(entry[maxField])
	if baseOK && base > 0 && (!maxOK || maximum < base) {
		maximum = base
		maxOK = true
	}
	if maxOK && maximum > 0 {
		return maximum, true
	}
	if fallbackField != "" {
		fallback, ok := catalogInt(entry[fallbackField])
		if ok && fallback > 0 {
			return fallback, true
		}
	}
	return 0, false
}

func modelEntryCredits(entry map[string]any) string {
	credits, _ := entry["credits"].(string)
	return strings.TrimSpace(credits)
}

func modelEntryFree(entry map[string]any) (bool, bool) {
	free, ok := entry["free"].(bool)
	return free, ok
}

// MergeModelEntryPricing drops credits/free when source regions disagree.
func MergeModelEntryPricing(merged, incoming map[string]any) {
	if modelEntryCredits(merged) != modelEntryCredits(incoming) {
		delete(merged, "credits")
		delete(merged, "free")
		return
	}
	mergedFree, hasMergedFree := modelEntryFree(merged)
	incomingFree, hasIncomingFree := modelEntryFree(incoming)
	if hasMergedFree != hasIncomingFree || mergedFree != incomingFree {
		delete(merged, "free")
	}
}

func reasoningValues(entry map[string]any, keys ...string) []string {
	if len(keys) == 0 {
		keys = []string{"reasoning_option_values", "reasoning_options"}
	}
	for _, key := range keys {
		switch typed := entry[key].(type) {
		case []string:
			if values := providers.UniqueReasoningOptionValues(typed); len(values) > 0 {
				return values
			}
		case []any:
			raw := make([]string, 0, len(typed))
			for _, item := range typed {
				if value, ok := item.(string); ok {
					raw = append(raw, value)
				}
			}
			if values := providers.UniqueReasoningOptionValues(raw); len(values) > 0 {
				return values
			}
		}
	}
	return nil
}

func mergeReasoningOptionSet(merged, incoming map[string]any, key string) {
	values := reasoningValues(merged, key)
	seen := map[string]struct{}{}
	for _, value := range values {
		seen[strings.ToLower(value)] = struct{}{}
	}
	for _, value := range reasoningValues(incoming, key) {
		if _, ok := seen[strings.ToLower(value)]; ok {
			continue
		}
		seen[strings.ToLower(value)] = struct{}{}
		values = append(values, value)
	}
	if len(values) > 0 {
		merged[key] = values
	}
}

func mergeReasoningOptions(merged, incoming map[string]any) {
	mergeReasoningOptionSet(merged, incoming, "reasoning_options")
	mergeReasoningOptionSet(merged, incoming, "reasoning_option_values")
	for _, key := range []string{"reasoning_default", "reasoning_type"} {
		if _, ok := merged[key]; !ok {
			if value, ok := incoming[key]; ok && value != "" {
				merged[key] = value
			}
		}
	}
}

// ModelCapabilitiesEntry is the merge-only capability view of one provider
// catalog entry. Unlike ProviderModelEntry it always states supports_images
// (true or false) so MergeModelEntryCapabilities can combine regions; the
// public entry only carries the field when the provider declares support.
func ModelCapabilitiesEntry(model providers.ModelInfo) map[string]any {
	entry := map[string]any{}
	if model.Capabilities.ContextWindow > 0 {
		entry["catalog_context_length"] = model.Capabilities.ContextWindow
	}
	if model.Capabilities.ContextWindowMax > 0 {
		entry["catalog_context_length_max"] = model.Capabilities.ContextWindowMax
	}
	if model.Capabilities.MaxOutput > 0 {
		entry["max_output_tokens"] = model.Capabilities.MaxOutput
	}
	if model.Capabilities.PromptMaxTokens > 0 {
		entry["prompt_max_tokens"] = model.Capabilities.PromptMaxTokens
	}
	if model.Capabilities.PromptMaxTokensMax > 0 {
		entry["prompt_max_tokens_max"] = model.Capabilities.PromptMaxTokensMax
	}
	if model.Capabilities.MaxOutputMax > 0 {
		entry["max_output_tokens_max"] = model.Capabilities.MaxOutputMax
	}
	if hasMaxTier(model.Capabilities) {
		entry["supports_max_mode"] = true
	}
	if model.Capabilities.CanDisableThinking {
		entry["can_disable_thinking"] = true
	}
	if len(model.Capabilities.ReasoningOptionValues) > 0 {
		entry["reasoning_option_values"] = model.Capabilities.ReasoningOptionValues
	}
	reasoningOptions := providers.UniqueReasoningOptions(model.Capabilities.ReasoningOptions)
	if len(reasoningOptions) > 0 {
		entry["reasoning_options"] = reasoningOptions
	}
	if model.Capabilities.ReasoningDefault != "" {
		entry["reasoning_default"] = model.Capabilities.ReasoningDefault
	}
	if model.Capabilities.ReasoningType != "" {
		entry["reasoning_type"] = model.Capabilities.ReasoningType
	}
	entry["supports_images"] = model.Capabilities.Images
	return entry
}

// hasMaxTier reports whether a Trae model declares a distinct Max-mode tier.
// Upstream's v2_max_mode_enabled flag is not enough on its own: a model can be
// tagged for max mode while carrying no larger window and no larger ceilings, in
// which case a toggle would be a no-op. Require an actual second tier.
func hasMaxTier(caps providers.ModelCapabilities) bool {
	if caps.ContextWindowMax > 0 && caps.ContextWindowMax != caps.ContextWindow {
		return true
	}
	return caps.PromptMaxTokensMax > 0 || caps.MaxOutputMax > 0
}

func ProviderModelEntry(model providers.ModelInfo, provider string) map[string]any {
	entry := map[string]any{
		"id": model.PublicModel, "object": "model", "owned_by": provider,
		"provider": provider, "native_model": model.NativeModel,
	}
	if strings.TrimSpace(model.DisplayName) != "" {
		entry["display_name"] = model.DisplayName
	}
	if credits := strings.TrimSpace(model.Credits); credits != "" {
		entry["credits"] = credits
	}
	if model.Free {
		entry["free"] = true
	}
	if model.Capabilities.ContextWindow > 0 {
		entry["catalog_context_length"] = model.Capabilities.ContextWindow
	}
	if model.Capabilities.ContextWindowMax > 0 {
		entry["catalog_context_length_max"] = model.Capabilities.ContextWindowMax
	}
	if model.Capabilities.MaxOutput > 0 {
		entry["max_output_tokens"] = model.Capabilities.MaxOutput
	}
	if model.Capabilities.PromptMaxTokens > 0 {
		entry["prompt_max_tokens"] = model.Capabilities.PromptMaxTokens
	}
	if model.Capabilities.PromptMaxTokensMax > 0 {
		entry["prompt_max_tokens_max"] = model.Capabilities.PromptMaxTokensMax
	}
	if model.Capabilities.MaxOutputMax > 0 {
		entry["max_output_tokens_max"] = model.Capabilities.MaxOutputMax
	}
	if hasMaxTier(model.Capabilities) {
		entry["supports_max_mode"] = true
	}
	reasoningOptions := providers.UniqueReasoningOptions(model.Capabilities.ReasoningOptions)
	if len(reasoningOptions) > 0 {
		entry["reasoning_options"] = reasoningOptions
	}
	if len(model.Capabilities.ReasoningOptionValues) > 0 {
		entry["reasoning_option_values"] = model.Capabilities.ReasoningOptionValues
	}
	if model.Capabilities.ReasoningDefault != "" {
		entry["reasoning_default"] = model.Capabilities.ReasoningDefault
	}
	if model.Capabilities.ReasoningType != "" {
		entry["reasoning_type"] = model.Capabilities.ReasoningType
	}
	if model.Capabilities.CanDisableThinking {
		entry["can_disable_thinking"] = true
	}
	if model.Capabilities.Images {
		entry["supports_images"] = true
	}
	return entry
}

// AccountModelAllow is one account's contribution to the public model list.
// A restricted account contributes only EnabledModels; an unrestricted one
// contributes every model of its provider and region. Enabled IDs are the
// canonical form stored by NormalizeEnabledModels.
type AccountModelAllow struct {
	AccountID        string
	Provider         string
	Region           string
	ModelsRestricted bool
	EnabledModels    []string
	// Catalog is the rich L0 upstream snapshot. When non-nil, display
	// projections prefer it over reconstructing entries from Models.
	Catalog []providers.ModelInfo
	// CatalogClientVersion is the client identity that produced Catalog.
	CatalogClientVersion string
	// Models is the routing ID slice derived from Catalog. Nil means
	// unknown (fail open); a non-nil empty slice means a known empty catalog.
	Models   []string
	ModelsAt time.Time
	// ProvenModels are models this account has actually served. They stay
	// discoverable when the provider's next catalog snapshot is incomplete.
	ProvenModels []string
}

// ModelServedByAccounts reports whether at least one account the caller can
// reach will accept this catalog entry. Provider and region grants are applied
// here too, so a key scoped to one family never keeps another family's name
// just because that other account left its list unrestricted.
//
// An empty account list keeps the catalog unchanged: tests and a pool that has
// not reported routing yet must not blank /v1/models. A model stays listed when
// any granted account can serve it — either because that account is
// unrestricted or because the model is in its enabled set. Region-qualified
// entries ("workbuddy-cn/…") only consult accounts of that region; a merged
// entry stays when any of its regions has a serving account.
func ModelServedByAccounts(entry map[string]any, identity auth.Identity, pool []AccountModelAllow) bool {
	if len(pool) == 0 {
		return true
	}
	provider, _ := entry["provider"].(string)
	if provider == "" {
		provider, _ = entry["owned_by"].(string)
	}
	provider = accounts.NormalizeProviderFamily(provider)
	if strings.TrimSpace(provider) == "" {
		return true
	}
	// An aggregation-only key reaches real providers through logical models.
	// Its catalog view still has to contain every member row a connected
	// account serves; otherwise MergeAggregationModels resolves no members
	// and /v1/models hides the logical models the key exists to call.
	aggregationOnly := identity.ModelAggregation && accounts.IsAggregationOnly(identity.AllowedProviders)
	if !aggregationOnly && !identity.AllowsProvider(provider) {
		return false
	}
	regions := EntryModelRegions(entry)
	id, _ := entry["id"].(string)
	modelKey := modelAllowKey(id)
	if modelKey == "" {
		return true
	}
	for _, account := range pool {
		if accounts.NormalizeProviderFamily(account.Provider) != provider {
			continue
		}
		if !aggregationOnly && !identity.AllowsProviderRegion(provider, account.Region) {
			continue
		}
		if !accountServesRegion(account.Region, regions) {
			continue
		}
		if accountServesModel(account, modelKey) {
			return true
		}
	}
	return false
}

// EnsureProvenModels keeps a model that an account has actually served in the
// public catalog even when the provider's latest Models snapshot omitted it.
// The provider catalog is still the primary source; this is the coverage net
// for the same reason ProvenModels exists in the executor.
func EnsureProvenModels(models []map[string]any, pool []AccountModelAllow) []map[string]any {
	if len(pool) == 0 {
		return models
	}
	existing := make(map[string]bool, len(models))
	global := make(map[string]bool, len(models))
	for _, model := range models {
		id, _ := model["id"].(string)
		key := modelAllowKey(id)
		if key == "" {
			continue
		}
		provider := modelEntryProvider(model)
		if provider != "" {
			existing[provider+"@"+key] = true
		} else {
			global[key] = true
		}
	}
	extra := make([]map[string]any, 0)
	seen := make(map[string]bool)
	for _, account := range pool {
		provider := accounts.NormalizeProviderFamily(account.Provider)
		if provider == "" {
			continue
		}
		for _, model := range account.ProvenModels {
			// Match catalog ids with modelAllowKey, not a bare canonicalization:
			// proven ids can carry a provider prefix ("workbuddy-cn/deepseek-x")
			// while the catalog row exposes only the public id.
			key := modelAllowKey(model)
			if key == "" || key == "auto" {
				continue
			}
			if account.ModelsRestricted && !accountServesModel(account, key) {
				continue
			}
			dedupeKey := provider + "@" + key
			if existing[dedupeKey] || global[key] || seen[dedupeKey] {
				continue
			}
			seen[dedupeKey] = true
			entry := map[string]any{
				"id":           key,
				"display_name": key,
				"provider":     provider,
				"owned_by":     provider,
				"proven":       true,
			}
			AddModelRegion(entry, account.Region)
			extra = append(extra, entry)
		}
	}
	if len(extra) == 0 {
		return models
	}
	out := make([]map[string]any, 0, len(models)+len(extra))
	out = append(out, models...)
	out = append(out, extra...)
	return out
}

// DedupeModelEntries is the final console/gateway list normalization. The
// catalog source already merges live upstream rows by public id, but proven
// fallback expansion, cached snapshots and per-region fetches can still leave
// two maps advertising the same provider, region and public id (for example a
// live WorkBuddy row and a proven copy of a dated SKU).
//
// In merge mode rows for the same provider+id collapse across regions and their
// region lists are unioned. In expand mode one row per region is intentional, so
// the region stays part of the key. A real catalog row wins over a proven-only
// fallback; capabilities and pricing fold with the same conservative rules as
// cross-account merges.
func DedupeModelEntries(models []map[string]any, expandRegions bool) []map[string]any {
	if len(models) < 2 {
		return models
	}
	indexByKey := make(map[string]int, len(models))
	out := make([]map[string]any, 0, len(models))
	for _, entry := range models {
		if entry == nil {
			continue
		}
		id, _ := entry["id"].(string)
		keyID := modelAllowKey(id)
		if keyID == "" {
			out = append(out, entry)
			continue
		}
		key := modelEntryProvider(entry) + "@" + keyID
		if expandRegions {
			key += "@" + normalizedEntryRegionKey(entry)
		}
		pos, exists := indexByKey[key]
		if !exists {
			indexByKey[key] = len(out)
			out = append(out, entry)
			continue
		}
		base := out[pos]
		if modelEntryRank(entry) < modelEntryRank(base) {
			merged := entry
			mergeDuplicateModelEntry(merged, base, expandRegions)
			out[pos] = merged
		} else {
			mergeDuplicateModelEntry(base, entry, expandRegions)
		}
	}
	return out
}

// modelEntryRank orders duplicate representatives: live catalog data first,
// proven-only fallback rows last.
func modelEntryRank(entry map[string]any) int {
	if proven, _ := entry["proven"].(bool); proven {
		return 1
	}
	return 0
}

func normalizedEntryRegionKey(entry map[string]any) string {
	regions := EntryModelRegions(entry)
	if len(regions) == 0 {
		return ""
	}
	normalized := make([]string, 0, len(regions))
	for _, region := range regions {
		if canonical := accounts.NormalizeRegion(region); canonical != "" {
			normalized = append(normalized, canonical)
		}
	}
	sort.Strings(normalized)
	return strings.Join(normalized, ",")
}

func mergeDuplicateModelEntry(dst, src map[string]any, expandRegions bool) {
	if !expandRegions {
		for _, region := range EntryModelRegions(src) {
			AddModelRegion(dst, region)
		}
		// AddModelRegion only maintains "regions"; drop a stale singular value
		// so consumers that prefer "region" cannot read a pre-merge region.
		if len(EntryModelRegions(dst)) > 0 {
			delete(dst, "region")
		}
	}
	// Backfill scalar identity fields from the richer duplicate.
	for _, field := range []string{"display_name", "native_model"} {
		if strings.TrimSpace(entryString(dst[field])) == "" {
			if value := strings.TrimSpace(entryString(src[field])); value != "" {
				dst[field] = value
			}
		}
	}
	MergeModelEntryCapabilities(dst, src)
	mergeDuplicatePricing(dst, src)
	// The surviving representative is a real row after a rank upgrade; never
	// leave a folded fallback's synthetic markers on it.
	if modelEntryRank(dst) == 0 {
		delete(dst, "proven")
	}
}

func entryString(value any) string {
	text, _ := value.(string)
	return text
}

// mergeDuplicatePricing folds two rows for the same logical model. Unlike
// MergeModelEntryPricing (which also merges distinct regions/accounts where a
// missing price means "unknown pricing policy"), a proven duplicate often
// simply carries no price at all: an absent value must not erase a known one.
// Only two explicitly different credits/free claims invalidate the field.
func mergeDuplicatePricing(dst, src map[string]any) {
	dstCredits := modelEntryCredits(dst)
	srcCredits := modelEntryCredits(src)
	switch {
	case dstCredits != "" && srcCredits != "" && dstCredits != srcCredits:
		delete(dst, "credits")
		delete(dst, "free")
	case dstCredits == "" && srcCredits != "":
		dst["credits"] = srcCredits
	}

	dstFree, dstHasFree := modelEntryFree(dst)
	srcFree, srcHasFree := modelEntryFree(src)
	if dstHasFree && srcHasFree && dstFree != srcFree {
		delete(dst, "free")
	} else if !dstHasFree && srcHasFree {
		dst["free"] = srcFree
	}
}

func modelEntryProvider(model map[string]any) string {
	provider, _ := model["provider"].(string)
	if strings.TrimSpace(provider) == "" {
		provider, _ = model["owned_by"].(string)
	}
	return accounts.NormalizeProviderFamily(provider)
}

// FilterModelsByAccountAllow drops catalog entries no granted account will
// serve. See ModelServedByAccounts for the empty-pool and mixed-account rules.
func FilterModelsByAccountAllow(models []map[string]any, identity auth.Identity, pool []AccountModelAllow) []map[string]any {
	if len(pool) == 0 || len(models) == 0 {
		return models
	}
	filtered := make([]map[string]any, 0, len(models))
	for _, model := range models {
		if !ModelServedByAccounts(model, identity, pool) {
			continue
		}
		filtered = append(filtered, model)
	}
	return filtered
}

func accountServesRegion(accountRegion string, entryRegions []string) bool {
	if len(entryRegions) == 0 {
		return true
	}
	accountRegion = accounts.NormalizeRegion(accountRegion)
	for _, region := range entryRegions {
		if accounts.NormalizeRegion(region) == accountRegion {
			return true
		}
	}
	return false
}

func accountServesModel(account AccountModelAllow, modelKey string) bool {
	if !account.ModelsRestricted {
		return true
	}
	return accountCanServeID(account, modelKey)
}

// accountCanServeID is the model-list counterpart of the executor's catalog
// check. A restricted account serves only its enabled list: owning a model
// in the catalog snapshot is not the same as the operator leaving it
// checked. An unrestricted account with an unknown (nil) snapshot stays
// fail-open, while a known snapshot has to contain the id or a previous
// success to prove it.
func accountCanServeID(account AccountModelAllow, id string) bool {
	if id == "" {
		return false
	}
	if account.ModelsRestricted {
		for _, enabled := range account.EnabledModels {
			if accounts.CanonicalModelID(enabled) == id {
				return true
			}
		}
		return false
	}
	if account.Models == nil {
		return true
	}
	for _, model := range account.Models {
		if accounts.CanonicalModelID(model) == id {
			return true
		}
	}
	for _, proven := range account.ProvenModels {
		if accounts.CanonicalModelID(proven) == id {
			return true
		}
	}
	return false
}

// modelAllowKey folds a catalog id the same way routing folds a request, and
// strips a provider prefix ("qoder/glm-5.2", "workbuddy-cn/glm-5.2") so a
// prefixed public list matches the bare ids stored on the account. "auto" is a
// real catalog entry and must obey a restricted account's enabled list; only an
// empty/unparseable id bypasses the allowlist.
func modelAllowKey(id string) string {
	id = strings.TrimSpace(id)
	if first, rest, ok := strings.Cut(id, "/"); ok && routeProviderSegment(first) {
		id = rest
	}
	return accounts.NormalizeModelName(id)
}

func routeProviderSegment(segment string) bool {
	segment = strings.ToLower(strings.TrimSpace(segment))
	if segment == "" {
		return false
	}
	for _, descriptor := range providers.List() {
		names := []string{strings.ToLower(descriptor.ID)}
		if descriptor.ID == "meta" {
			names = append(names, "muse")
		}
		for _, name := range names {
			if segment == name {
				return true
			}
			for _, region := range descriptor.Regions {
				if segment == name+"-"+strings.ToLower(region.ID) {
					return true
				}
				if strings.EqualFold(region.ID, "global") && segment == name+"-gl" {
					return true
				}
			}
		}
	}
	return false
}

// FilterModelsForIdentity applies grants after loading the shared catalog.
func FilterModelsForIdentity(identity auth.Identity, models []map[string]any) []map[string]any {
	if len(identity.AllowedProviders) == 0 {
		return models
	}
	// An aggregation-only grant names no real provider. The account allowlist
	// above already decided which real rows can back a logical member.
	// Rejecting their providers here would empty the member index and make
	// the key's /v1/models response contain no logical models.
	if identity.ModelAggregation && accounts.IsAggregationOnly(identity.AllowedProviders) {
		return models
	}
	filtered := make([]map[string]any, 0, len(models))
	for _, model := range models {
		provider, _ := model["provider"].(string)
		if provider == "" {
			provider, _ = model["owned_by"].(string)
		}
		if !identity.AllowsProvider(provider) || !identityAllowsAnyModelRegion(identity, model) {
			continue
		}
		filtered = append(filtered, model)
	}
	return filtered
}

// PrefixModelEntries rewrites bare model ids to provider-prefixed ids
// ("glm-5.2" -> "qoder/glm-5.2"). The gateway accepts bare ids only while the
// cross-provider pool is on; with it off, RejectsBareModel refuses them, so
// model lists must match what the gateway accepts or every client that picks a
// model from the list (console access page, /v1/models consumers) gets a 400.
// Entries already carrying a prefix, and the pooled qoder view (empty provider,
// owned_by=qoder), pass through unchanged. Region-qualified entries use the
// dash form so a specific region stays pinned ("workbuddy-cn/glm-5.3").
func PrefixModelEntries(models []map[string]any) []map[string]any {
	if len(models) == 0 {
		return models
	}
	out := make([]map[string]any, 0, len(models))
	for _, model := range models {
		id, _ := model["id"].(string)
		id = strings.TrimSpace(id)
		provider, _ := model["provider"].(string)
		if provider == "" {
			provider, _ = model["owned_by"].(string)
		}
		if id == "" || provider == "" || strings.Contains(id, "/") {
			out = append(out, model)
			continue
		}
		regions := EntryModelRegions(model)
		prefix := provider
		if len(regions) == 1 {
			switch regions[0] {
			case "cn":
				prefix += "-cn"
			case "global":
				prefix += "-gl"
			}
		}
		entry := CloneModelEntry(model)
		entry["id"] = prefix + "/" + id
		out = append(out, entry)
	}
	return out
}

// CloneModelEntry copies a catalog entry so rewriting its id never mutates the
// shared catalog cache.
func CloneModelEntry(model map[string]any) map[string]any {
	out := make(map[string]any, len(model))
	for key, value := range model {
		out[key] = value
	}
	return out
}

func identityAllowsAnyModelRegion(identity auth.Identity, model map[string]any) bool {
	regions := EntryModelRegions(model)
	if len(regions) == 0 {
		return true
	}
	provider, _ := model["provider"].(string)
	if provider == "" {
		provider, _ = model["owned_by"].(string)
	}
	for _, region := range regions {
		if identity.AllowsProviderRegion(provider, region) {
			return true
		}
	}
	return false
}

func catalogInt(value any) (int, bool) {
	switch typed := value.(type) {
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case float64:
		return int(typed), true
	case json.Number:
		n, err := typed.Int64()
		return int(n), err == nil
	default:
		return 0, false
	}
}

// decorateProviderSettings advertises catalog capabilities only. Console-stored
// max_mode / reasoning_effort no longer overlay the display or chat path;
// harnesses send effort/max explicitly and ResolveReasoningLevel maps them.
func decorateProviderSettings(_ context.Context, _ *Settings, item map[string]any, provider, _ string) {
	dev, _ := catalogInt(item["catalog_context_length"])
	max, _ := catalogInt(item["catalog_context_length_max"])
	// A Trae model truly supports max mode only when it declares a second
	// (larger) tier. Upstream tags a few models with v2_max_mode_enabled even
	// though they carry no Max window and no Max ceiling; trusting that flag
	// alone would surface a toggle that changes nothing. Derive support from the
	// presence of an actual Max tier instead.
	promptBase, _ := catalogInt(item["prompt_max_tokens"])
	promptMaxTier, _ := catalogInt(item["prompt_max_tokens_max"])
	outBase, _ := catalogInt(item["max_output_tokens"])
	outMaxTier, _ := catalogInt(item["max_output_tokens_max"])
	supportsMax := (max > 0 && max != dev) || promptMaxTier > promptBase || outMaxTier > outBase
	if provider == "trae" {
		item["supports_max_mode"] = supportsMax
	}
	item["max_mode"] = false
	if dev > 0 {
		item["context_length"] = dev
		item["default_context_length"] = dev
	}
	if defaultLevel, _ := item["reasoning_default"].(string); defaultLevel != "" {
		item["reasoning_effort"] = defaultLevel
	}
	item["context_custom"] = false
}

// DecorateModelsWithContext copies catalog capability ads onto the console
// model list without mutating the shared snapshot. Operator overlays (stored
// context windows / max_mode / reasoning_effort) are ignored: they do not
// affect chat, and the console no longer edits them.
//
// decorateQoderContext advertises default vs Max window tiers from the
// upstream catalog. Qoder has no is_max_mode flag upstream; clients that want
// the larger window send it themselves.
func decorateQoderContext(settings *Settings, item map[string]any, settingsKey string, _ int, _ bool) {
	dev, _ := catalogInt(item["catalog_context_length"])
	if dev <= 0 && settings != nil {
		dev = settings.DefaultContextLength(settingsKey)
	}
	maxWindow, _ := catalogInt(item["catalog_context_length_max"])
	item["supports_max_mode"] = maxWindow > dev
	item["max_mode"] = false
	if dev > 0 {
		item["context_length"] = dev
		item["default_context_length"] = dev
	}
	item["context_custom"] = false
}

func DecorateModelsWithContext(ctx context.Context, settings *Settings, models []map[string]any) []map[string]any {
	decorated := make([]map[string]any, 0, len(models))
	for _, model := range models {
		item := make(map[string]any, len(model)+4)
		for key, value := range model {
			item[key] = value
		}
		id, _ := item["id"].(string)
		provider, _ := item["provider"].(string)
		if provider == "" {
			provider, _ = item["owned_by"].(string)
		}
		provider = strings.ToLower(strings.TrimSpace(provider))
		settingsKey := ModelContextKey(id)
		item["settings_key"] = settingsKey
		item["context_editable"] = false
		if catalogWindow, ok := catalogInt(item["catalog_context_length"]); ok && catalogWindow > 0 {
			item["catalog_context_length"] = catalogWindow
		}
		switch provider {
		case "trae", "workbuddy", "kimi", "codearts":
			decorateProviderSettings(ctx, settings, item, provider, settingsKey)
		case "qoder":
			decorateQoderContext(settings, item, settingsKey, 0, false)
		default:
			// Prefer the window the provider actually reports for this model over
			// the hardcoded fallback, so the console never mis-sizes a model.
			defaultValue := DefaultContextForModel(settingsKey)
			if catalogWindow, ok := catalogInt(item["catalog_context_length"]); ok && catalogWindow > 0 {
				defaultValue = catalogWindow
			} else if settings != nil {
				defaultValue = settings.DefaultContextLength(settingsKey)
			}
			item["context_length"] = defaultValue
			item["default_context_length"] = defaultValue
			item["context_custom"] = false
		}
		decorated = append(decorated, item)
	}
	return decorated
}
