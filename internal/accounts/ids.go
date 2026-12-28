package accounts

import (
	"strings"
)

const (
	// RoutingStrategyRoundRobin is a legacy alias. Normalize and migrate map it
	// onto weighted-round-robin (balanced): uniform weights already rotate.
	RoutingStrategyRoundRobin = "round-robin"
	// RoutingStrategyBalanced is the operator-facing alias for weighted-round-robin.
	RoutingStrategyBalanced = "balanced"
	// RoutingStrategyWeightedRoundRobin is the canonical balanced strategy.
	RoutingStrategyWeightedRoundRobin = "weighted-round-robin"
	RoutingStrategyFillFirst          = "fill-first"
	// RoutingStrategyPrimary is the operator-facing alias for fill-first.
	RoutingStrategyPrimary = "primary"
	// RoutingStrategyFEFO is the opt-in earliest-expiry-first strategy. It
	// ranks accounts inside one provider family by the nearest credit-package
	// expiry and leaves cross-provider rotation untouched.
	RoutingStrategyFEFO = "fefo"
	// RoutingStrategyLeastBusy picks the candidate with the fewest in-flight
	// requests (mature least-busy / power-of-two style without EWMA yet).
	RoutingStrategyLeastBusy = "least-busy"
	// RoutingStrategyAdaptive scores live error / TTFB / utilization and
	// weighted-random picks with a small exploration floor (Bifrost / Kong-
	// inspired). Preferred when static strategies cannot track flaky peers.
	RoutingStrategyAdaptive = "adaptive"

	// LegacyQuotaFirst strategies were removed. Boot migration rewrites them
	// to fefo; PATCH rejects them.
	legacyRoutingLeastQuotaFirst = "least-quota-first"
	legacyRoutingMostQuotaFirst  = "most-quota-first"
)

// NormalizeRoutingStrategy maps aliases onto the canonical wire set.
// Unknown values fall back to weighted-round-robin (balanced).
func NormalizeRoutingStrategy(strategy string) string {
	switch strings.ToLower(strings.TrimSpace(strategy)) {
	case RoutingStrategyFillFirst, RoutingStrategyPrimary:
		return RoutingStrategyFillFirst
	case RoutingStrategyWeightedRoundRobin, RoutingStrategyBalanced, RoutingStrategyRoundRobin:
		return RoutingStrategyWeightedRoundRobin
	case RoutingStrategyFEFO:
		return RoutingStrategyFEFO
	case RoutingStrategyLeastBusy:
		return RoutingStrategyLeastBusy
	case RoutingStrategyAdaptive:
		return RoutingStrategyAdaptive
	default:
		return RoutingStrategyWeightedRoundRobin
	}
}

// MigrateRoutingStrategy rewrites removed or legacy stored values onto the
// hard-cut vocabulary. least/most-quota-first become fefo; round-robin becomes
// weighted-round-robin. Other values go through NormalizeRoutingStrategy.
func MigrateRoutingStrategy(strategy string) string {
	raw := strings.ToLower(strings.TrimSpace(strategy))
	switch raw {
	case legacyRoutingLeastQuotaFirst, legacyRoutingMostQuotaFirst:
		return RoutingStrategyFEFO
	case "":
		return RoutingStrategyWeightedRoundRobin
	default:
		return NormalizeRoutingStrategy(raw)
	}
}

// ParseRoutingStrategyInput accepts operator/API input for PATCH. Removed
// quota-first names and unknown values are rejected (no silent map on write).
// Accepted aliases (balanced, round-robin, primary) normalize to canonical wire.
func ParseRoutingStrategyInput(strategy string) (canonical string, ok bool) {
	raw := strings.ToLower(strings.TrimSpace(strategy))
	switch raw {
	case legacyRoutingLeastQuotaFirst, legacyRoutingMostQuotaFirst:
		return "", false
	case RoutingStrategyRoundRobin, RoutingStrategyBalanced, RoutingStrategyWeightedRoundRobin,
		RoutingStrategyPrimary, RoutingStrategyFillFirst,
		RoutingStrategyFEFO, RoutingStrategyLeastBusy, RoutingStrategyAdaptive:
		return NormalizeRoutingStrategy(raw), true
	default:
		return "", false
	}
}

// CanonicalRoutingStrategies are the persisted global strategy values.
func CanonicalRoutingStrategies() []string {
	return []string{
		RoutingStrategyWeightedRoundRobin,
		RoutingStrategyFillFirst,
		RoutingStrategyFEFO,
		RoutingStrategyLeastBusy,
		RoutingStrategyAdaptive,
	}
}

// NormalizeProviderFamily maps a stored or requested provider ID onto the
// canonical family name. An empty value is Qoder, matching the historical
// default account family.
func NormalizeProviderFamily(provider string) string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		return "qoder"
	}
	// muse is a display/routing alias for the Meta Muse family; store and
	// schedule under the canonical "meta" id only.
	if provider == "muse" {
		return "meta"
	}
	return provider
}

// NormalizeRegion maps a stored or requested region onto the canonical
// routing region. An empty value or the shorthand "gl" is global.
func NormalizeRegion(region string) string {
	region = strings.ToLower(strings.TrimSpace(region))
	if region == "" || region == "gl" {
		return "global"
	}
	return region
}

// modelIDReplacer folds "_" / " " onto "-" for CanonicalModelID. A package-level
// Replacer is reused because PickRoute calls CanonicalModelID once per catalog
// spelling on every candidate; constructing a new Replacer each time dominated
// route-pick allocations (see BenchmarkPickRouteRoundRobin).
var modelIDReplacer = strings.NewReplacer("_", "-", " ", "-")

func CanonicalModelID(model string) string {
	// Fast path: already canonical ASCII (no trimming, no uppercase, no
	// separators to fold). PickRoute calls this for every catalog spelling on
	// every candidate, and the common catalog id is already canonical, so
	// skipping ToLower + Replacer avoids three allocations per call.
	if isCanonicalModelASCII(model) {
		return model
	}
	key := strings.ToLower(strings.TrimSpace(model))
	key = modelIDReplacer.Replace(key)
	// Empty is not a model. Returning "auto" here used to turn a failed alias
	// lookup into an accidental alias to the auto model, making allowlist
	// checks treat every catalog entry as served when "auto" was enabled.
	return key
}

// isCanonicalModelASCII reports whether strings.ToLower(strings.TrimSpace(s))
// + modelIDReplacer.Replace would be a no-op. Non-ASCII input falls through to
// the slow path so Unicode case folding and whitespace trimming stay exact.
func isCanonicalModelASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x80 {
			return false
		}
		if c >= 'A' && c <= 'Z' {
			return false
		}
		switch c {
		case '_', ' ', '\t', '\n', '\v', '\f', '\r':
			return false
		}
	}
	return true
}

// NormalizeEnabledModels canonicalizes the catalog models an account may
// serve. Empty means the operator saved a list with nothing selected.
func NormalizeEnabledModels(enabled []string) []string {
	seen := map[string]struct{}{}
	normalizedEnabled := make([]string, 0, len(enabled))
	for _, modelID := range enabled {
		key := CanonicalModelID(modelID)
		if key == "" || key == "auto" {
			continue
		}
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		normalizedEnabled = append(normalizedEnabled, key)
	}
	return normalizedEnabled
}

// NormalizeModelName converts display-name formats sent by external clients
// into the canonical model ID used for routing. It currently strips a leading
// "Provider: " segment (single-word provider, no spaces) before lowercasing
// and folding separators so names like "DeepSeek: DeepSeek V4.1 Flash" become
// "deepseek-v4.1-flash".
func NormalizeModelName(model string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return model
	}
	// Hot path: most client model IDs have no provider prefix. IndexByte avoids
	// allocating a SplitN slice on every PickRoute candidate match.
	if i := strings.IndexByte(model, ':'); i >= 0 {
		provider := strings.TrimSpace(model[:i])
		displayName := strings.TrimSpace(model[i+1:])
		if provider != "" && displayName != "" && !strings.Contains(provider, " ") {
			model = displayName
		}
	}
	return CanonicalModelID(model)
}

// NormalizeWeight maps a stored priority onto a scheduling weight. The
// console exposes 1..100 with 50 as the default; anything outside the range
// falls back to the default so a bad row cannot distort rotation.
func NormalizeWeight(priority int) int {
	if priority < 1 || priority > 100 {
		return defaultWeight
	}
	return priority
}

const defaultWeight = 50
