package executor

import (
	"log"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/route"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

type Item struct {
	ID       string
	URL      string
	Provider string
	Region   string
	Runtime  string
	// Weight is the per-account scheduling weight (1..100). Accounts share
	// the default, so the pool stays a plain round-robin until an operator
	// differentiates them.
	Weight int
	// DownUntil is the later of UpstreamDownUntil and GatewayDownUntil so
	// existing routing helpers keep a single "is cooling" check. Prefer the
	// split clocks when projecting to the console.
	DownUntil         time.Time
	UpstreamDownUntil time.Time
	GatewayDownUntil  time.Time
	// UpstreamKind / GatewayKind record which failure kind owns each
	// account-wide clock so a gateway timeout cannot hide an upstream quota
	// cool-down from quota recovery, and vice versa.
	UpstreamKind string
	GatewayKind  string
	// QuotaCooldownGeneration fences recovery probes against later account
	// quota failures. It is process-local scheduler state, not account data.
	QuotaCooldownGeneration uint64 `json:"-"`
	LastError               string
	LastKind                string
	Ready                   *bool
	Hot                     *bool
	InFlight                int
	// InFlightSince is when the slot last went from idle to busy
	// (InFlight 0→1). Cleared when InFlight returns to 0. Read-only
	// console projection for /api/live elapsed; no new SM.
	InFlightSince time.Time
	// MaxInFlight caps concurrent requests routed to this account. Zero
	// means unknown and does not block routing.
	MaxInFlight int
	// Available* mirror accounts.Account schedule (window + timezone + weekdays).
	AvailableStart      string
	AvailableEnd        string
	AvailableTimezone   string
	AvailableDays       string
	Restarts            int
	RuntimeState        string
	NextRestartAt       time.Time
	RestartBackoffLevel int
	Quota               *QuotaSnapshot
	// CreditFloor is this account's per-account credit floor override. Nil
	// means "not set" and defers to the pool's default floor; a non-nil
	// value (including 0, which disables the floor for this account) wins.
	CreditFloor *float64
	// PercentFloor is this account's per-account percent-quota floor override.
	// Nil defers to the pool's default percent floor; a non-nil value (including
	// 0, which disables the floor for this account) wins.
	PercentFloor *float64
	// Catalog is the last successful rich upstream snapshot for this
	// account (L0). Display projections and routing ID slices are derived
	// from it. A nil slice means unknown (fail open).
	Catalog []providers.ModelInfo
	// CatalogClientVersion is the catalog-only client identity that produced
	// Catalog (versionfeed Get or explicit pin). Empty when the provider has
	// no version channel.
	CatalogClientVersion string
	// CatalogVersionChannel is the versionfeed channel keyed for stale checks
	// when the feed promotes a newer client identity.
	CatalogVersionChannel string
	// Models is the routing ID slice derived from Catalog. A nil slice means
	// unknown (fail open); a non-nil slice, including empty, is used to filter
	// PublicModel. Entries keep the provider-native spelling so Trae
	// config_name case is preserved.
	Models   []string
	ModelsAt time.Time
	// NativeModels maps a canonical public model ID onto the provider-native
	// key its own catalog uses for that model. Qoder's catalog carries a
	// distinct mapped_key ("qfmodel") behind a friendly public ID, and its
	// gateway only routes the mapped key; sending the public ID leaves the
	// gateway waiting without answering. A public ID absent from this map
	// keeps its own spelling. Treated as an immutable snapshot: replaced
	// wholesale by MergeNativeModels / RemoveModel (copy-on-write).
	NativeModels map[string]string
	// FreeModels are the public IDs in Models the provider prices at zero.
	// A zero-price model spends no credits, so an account whose quota is
	// exhausted can still serve it and must not be filtered out on quota
	// alone. Nil means the provider reported no pricing.
	FreeModels []string
	// ProvenModels are public IDs this account has actually served. A
	// later catalog refresh must not drop a model that just succeeded:
	// WorkBuddy CLI snapshots can omit a live ID and would otherwise
	// leave only quota-cooled empty-catalog accounts on that route.
	ProvenModels []string
	// ModelDownUntil is the later per-model deadline across upstream and
	// gateway sources. ModelUpstreamDownUntil / ModelGatewayDownUntil hold
	// the split clocks; sync them whenever either side changes.
	ModelDownUntil         map[string]time.Time
	ModelUpstreamDownUntil map[string]time.Time
	ModelGatewayDownUntil  map[string]time.Time
	// ModelBackoff is the per-model backoff ladder, mirroring
	// ModelDownUntil. One model's repeated failures must not inflate the
	// ladder for a different model. The account-wide BackoffLevel covers
	// non-model-scoped failures.
	ModelBackoff map[string]int
	// ModelLastKind is the per-model previous failure kind, mirroring
	// ModelBackoff. The backoff ladder only climbs on a repeat of the same
	// kind, and that comparison must be scoped per model: a rate_limit on
	// model-A followed by auth on model-B must not make a later auth on
	// model-A look like a repeat. The account-wide LastKind covers
	// non-model-scoped failures.
	ModelLastKind map[string]string
	// BackoffLevel climbs on repeated failures of the same kind and resets
	// on success, so a persistently failing account backs off instead of
	// being retried at a fixed interval.
	BackoffLevel int
	// NoCooldown is pool mode: MarkClassified records the failure but does not
	// write a cooldown for transient kinds, so the account stays in rotation.
	NoCooldown bool
	// EnabledModels is the catalog models this account may serve when
	// ModelsRestricted is set. An empty restricted list serves nothing.
	EnabledModels    []string
	ModelsRestricted bool
	// routedAutoModel is populated only on a PickRoute snapshot when a quota
	// block forced restricted "auto" onto a confirmed-free enabled member. It
	// keeps dispatch and cooldown bookkeeping pinned to that exact choice.
	routedAutoModel string
	// Route-local quota inputs let the shared quota gate recognize a floor or
	// FEFO block without widening restrictedAutoFreeModel's public signature.
	routeCreditFloorDefault  float64
	routePercentFloorDefault float64
	routeFEFONow             time.Time
	// normProvider / normRegion remember the canonical spellings written by
	// Upsert so the per-pick routing scan can skip re-normalizing every
	// account. Both are validated against the live fields before use, so a
	// directly mutated Item still normalizes correctly.
	normProvider string
	normRegion   string
	// StateVersion is a process-local monotonic stamp assigned under p.mu
	// whenever a persistable mutation lands. The persistence observer runs
	// after p.mu is released, so concurrent observers can enqueue snapshots
	// out of production order; the version lets the drainer discard a stale
	// snapshot that arrives after a newer one for the same account. Not
	// persisted: it only orders in-memory snapshots.
	StateVersion uint64
}

// IdleProbeCandidate is one cheap, currently routable account/model pair for
// the idle self-test loop. The item is an opaque probe snapshot; callers only
// inspect the metadata and pass the candidate back to ProbeIdleCandidate.
type IdleProbeCandidate struct {
	Key       string
	Model     string
	Provider  string
	Region    string
	AccountID string
	Free      bool
	Credits   string
	item      Item
}

// RouteQuery selects candidates for one public model request. Empty fields are
// not filtered; excluded account IDs are honored before anything else.
type RouteQuery struct {
	PublicModel      string
	PreferAccount    string
	ProviderFilter   string
	RegionFilter     string
	AllowedProviders []string
	Excluded         map[string]struct{}
	// Eligible, when set, admits only items that can serve the request's
	// protocol (for example native Responses input the chat form cannot
	// carry). Nil admits every item.
	Eligible func(Item) bool
	// ModelResolver, when set, maps an item to the concrete model it should
	// serve for this request (used by aggregated/virtual model IDs). It MUST be
	// a pure read-only function over an immutable per-request snapshot: no Pool
	// calls, no facade/DB/network access, no shared state writes. It is invoked
	// while Pool.mu is held, so keeping it side-effect free avoids deadlocks and
	// lock-order inversions. Nil preserves the historical PublicModel behavior.
	ModelResolver func(Item) string
	// Aggregation routing overrides. When set, these steer a virtual model's
	// per-model strategy instead of the global pool strategy. All are pure
	// read-only functions over the immutable per-request plan.
	StrategyOverride string
	PriorityResolver func(Item) int
	WeightResolver   func(Item) int
	// fefoNow is set only by a FEFO pool. Other strategies keep the historical
	// quota gate, even when a cached package has since expired.
	fefoNow time.Time
	// creditFloorDefault is the global floor, filled in by PickRoute from the
	// pool. An account's Item.CreditFloor override wins when non-nil.
	creditFloorDefault  float64
	percentFloorDefault float64
}

// effectiveModel returns the concrete model to match/cooldown for an item.
// Without a resolver this is exactly PublicModel, so all existing routes are
// byte-for-byte equivalent.
func effectiveModel(item Item, q RouteQuery) string {
	if q.ModelResolver != nil {
		if resolved := q.ModelResolver(item); resolved != "" {
			return resolved
		}
	}
	return q.PublicModel
}

func itemRegion(item Item) string {
	if item.normRegion != "" && item.normRegion == item.Region {
		return item.normRegion
	}
	return NormalizeRegion(item.Region)
}

func itemProviderFamily(item Item) string {
	if item.normProvider != "" && item.normProvider == item.Provider {
		return item.normProvider
	}
	return NormalizeProviderFamily(item.Provider)
}

func routeModel(model string) string {
	id := NormalizeModelName(model)
	if id == "" || id == "auto" {
		return ""
	}
	return id
}

// isAutoModelName distinguishes the real catalog model named "auto" from an
// empty model request. "auto" is advertised by providers that implement their
// own selection (WorkBuddy), not a wildcard every account can serve; routing it
// as a wildcard sent it to accounts whose adapter requires a concrete model and
// produced errors such as "codearts model is required".
func isAutoModelName(model string) bool {
	return NormalizeModelName(model) == "auto"
}

func itemHasCatalogModel(item Item, want string) bool {
	if want == "" || item.Models == nil {
		return false
	}
	for _, model := range item.Models {
		if CanonicalModelID(model) == want {
			return true
		}
	}
	return false
}

func itemHasProvenModel(item Item, want string) bool {
	if want == "" {
		return false
	}
	for _, model := range item.ProvenModels {
		if CanonicalModelID(model) == want {
			return true
		}
	}
	return false
}

func rememberProvenModel(item *Item, model string) {
	if item == nil {
		return
	}
	want := routeModel(model)
	if want == "" || itemHasProvenModel(*item, want) {
		return
	}
	native := NativeModelID(*item, model)
	if strings.TrimSpace(native) == "" {
		native = model
	}
	// Copy-on-write: PickRoute / clone share the prior slice header.
	next := append([]string(nil), item.ProvenModels...)
	item.ProvenModels = append(next, native)
}

func dropProvenModel(item *Item, want string) {
	if item == nil || want == "" || len(item.ProvenModels) == 0 {
		return
	}
	// Copy-on-write: never reuse the shared backing array via [:0].
	next := make([]string, 0, len(item.ProvenModels))
	for _, model := range item.ProvenModels {
		if CanonicalModelID(model) != want {
			next = append(next, model)
		}
	}
	if len(next) == 0 {
		item.ProvenModels = nil
		return
	}
	item.ProvenModels = next
}

// itemCouldServeModel reports whether this account belongs on a model route
// at all, including unknown-catalog accounts that are currently cooling.
// Cooling empty-catalog accounts must stay visible as retry hints so a
// quota pool is not reported as model_not_available.
func itemCouldServeModel(item Item, publicModel string) bool {
	if isAutoModelName(publicModel) {
		return !item.ModelsRestricted || restrictedAutoModelID(item, true) != ""
	}
	want := routeModel(publicModel)
	if want == "" {
		return true
	}
	if !itemModelAllowed(item, want) {
		return false
	}
	if itemHasCatalogModel(item, want) || itemHasProvenModel(item, want) {
		return true
	}
	return item.Models == nil
}

// itemModelAllowed reports whether the requested public name is one this
// account is permitted to serve when ModelsRestricted is set.
func itemModelAllowed(item Item, want string) bool {
	if !item.ModelsRestricted {
		return true
	}
	for _, model := range item.EnabledModels {
		if CanonicalModelID(model) == want {
			return true
		}
	}
	return false
}

// AccountModelID returns the model id this account should send upstream for
// the client's public name. "auto" uses an explicitly supported auto model,
// otherwise it resolves through the account's allowed catalog models.
func AccountModelID(item Item, publicModel string) string {
	if isAutoModelName(publicModel) {
		return autoAccountModelID(item, publicModel)
	}
	return strings.TrimSpace(publicModel)
}

// autoAccountModelID keeps the literal "auto" only for accounts that advertise
// it, and otherwise falls back to the first enabled catalog model. Providers
// such as CodeArts require a concrete model name; forwarding "auto" to them
// produced errors like "codearts model is required" while the request had a
// perfectly valid account behind it.
func autoAccountModelID(item Item, publicModel string) string {
	if item.routedAutoModel != "" {
		return item.routedAutoModel
	}
	if item.ModelsRestricted {
		if routed := restrictedAutoModelID(item, false); routed != "" {
			return routed
		}
		return ""
	}
	if itemHasCatalogModel(item, "auto") || itemHasProvenModel(item, "auto") {
		return "auto"
	}
	for _, model := range item.Models {
		if strings.TrimSpace(model) != "" {
			return NativeModelID(item, model)
		}
	}
	return strings.TrimSpace(publicModel)
}

// ItemCouldServeModel reports whether this account belongs on a model route at
// all, including cooling unknown-catalog accounts. Sticky routing uses this so
// a bound cooling account still pins provider/region before PickRoute escapes.
func ItemCouldServeModel(item Item, publicModel string) bool {
	return itemCouldServeModel(item, publicModel)
}

func itemHasModelPre(item Item, want string, auto bool) bool {
	if auto {
		return !item.ModelsRestricted || restrictedAutoModelID(item, false) != ""
	}
	if want == "" {
		return true
	}
	if !itemModelAllowed(item, want) {
		return false
	}
	if itemHasCatalogModel(item, want) || itemHasProvenModel(item, want) {
		return true
	}
	if item.Models == nil {
		// Unknown catalog fail-open only for accounts that can send now.
		// A quota-cooled account must not occupy this model just because
		// its catalog fetch failed.
		return !itemDown(item, time.Now())
	}
	return false
}

func itemHasModel(item Item, publicModel string) bool {
	return itemHasModelPre(item, routeModel(publicModel), isAutoModelName(publicModel))
}

// restrictedAutoModelID picks an enabled public model this account can route
// for an "auto" request. A known catalog must contain the selected model. An
// unknown catalog may use a configured model only while the account is usable,
// unless the caller is checking whether a cooling account could serve later.
func restrictedAutoModelID(item Item, includeCoolingUnknown bool) string {
	candidates := restrictedAutoModelCandidates(item, includeCoolingUnknown)
	if len(candidates) == 0 {
		return ""
	}
	now := time.Now()
	if restrictedAutoQuotaBlocked(item, routeQuotaInputs(item), now) {
		// A paid quota block permits only a confirmed-free member. Returning
		// no model is safer than falling back to an enabled paid member.
		return restrictedAutoFreeModel(item, candidates, now)
	}
	for _, candidate := range candidates {
		key := cooldownModelKey(candidate)
		if until := item.ModelDownUntil[key]; until.IsZero() || !now.Before(until) {
			return candidate
		}
	}
	return candidates[0]
}

func restrictedAutoModelCandidates(item Item, includeCoolingUnknown bool) []string {
	var candidates []string
	seen := make(map[string]struct{}, len(item.EnabledModels))
	for _, enabled := range item.EnabledModels {
		enabled = strings.TrimSpace(enabled)
		want := CanonicalModelID(enabled)
		if want == "" {
			continue
		}
		if want == "auto" {
			if itemHasCatalogModel(item, want) || itemHasProvenModel(item, want) ||
				(item.Models == nil && (includeCoolingUnknown || !itemDown(item, time.Now()))) {
				if _, ok := seen[want]; !ok {
					seen[want] = struct{}{}
					candidates = append(candidates, "auto")
				}
			}
			continue
		}
		if itemHasCatalogModel(item, want) || itemHasProvenModel(item, want) {
			native := NativeModelID(item, enabled)
			key := cooldownModelKey(native)
			if _, ok := seen[key]; !ok {
				seen[key] = struct{}{}
				candidates = append(candidates, native)
			}
			continue
		}
		if item.Models == nil && (includeCoolingUnknown || !itemDown(item, time.Now())) {
			native := NativeModelID(item, enabled)
			key := cooldownModelKey(native)
			if _, ok := seen[key]; !ok {
				seen[key] = struct{}{}
				candidates = append(candidates, native)
			}
		}
	}
	return candidates
}

// restrictedAutoFreeModel selects a confirmed-free enabled member only while
// paid quota is blocked. Candidates already carry their provider-native
// spelling, so callers can use the returned value directly for dispatch.
func restrictedAutoFreeModel(item Item, candidates []string, now time.Time) string {
	if !restrictedAutoQuotaBlocked(item, routeQuotaInputs(item), now) {
		return ""
	}
	return availableRestrictedAutoFreeModel(item, candidates, now)
}

func availableRestrictedAutoFreeModel(item Item, candidates []string, now time.Time) string {
	for _, candidate := range candidates {
		if !restrictedAutoCandidateFree(item, candidate) {
			continue
		}
		until := item.ModelDownUntil[cooldownModelKey(candidate)]
		if until.IsZero() || !now.Before(until) {
			return candidate
		}
	}
	return ""
}

// routeQuotaInputs restores the route-local floor/FEFO values stamped onto an
// Item before routeQuotaExceeded calls restrictedAutoFreeModel.
func routeQuotaInputs(item Item) RouteQuery {
	return RouteQuery{
		PublicModel:         "auto",
		creditFloorDefault:  item.routeCreditFloorDefault,
		percentFloorDefault: item.routePercentFloorDefault,
		fefoNow:             item.routeFEFONow,
	}
}

func withRouteQuotaInputs(item Item, q RouteQuery) Item {
	item.routeCreditFloorDefault = q.creditFloorDefault
	item.routePercentFloorDefault = q.percentFloorDefault
	item.routeFEFONow = q.fefoNow
	return item
}

// restrictedAutoCandidateFree maps a native candidate back to its public
// enabled-model entry before checking catalog pricing. Qoder can expose a
// friendly public ID that differs from the gateway-native key, and FreeModels
// stores the public spelling.
func restrictedAutoCandidateFree(item Item, candidate string) bool {
	if itemServesFreeModel(item, candidate) {
		return true
	}
	candidateKey := cooldownModelKey(candidate)
	for _, enabled := range item.EnabledModels {
		if cooldownModelKey(NativeModelID(item, enabled)) == candidateKey &&
			itemServesFreeModel(item, enabled) {
			return true
		}
	}
	return false
}

// restrictedAutoQuotaBlocked applies the same paid-quota blockers as routing,
// plus an account-wide upstream quota cooldown. The latter can exist while the
// quota snapshot is nil, so it is checked before the quota sample.
func restrictedAutoQuotaBlocked(item Item, q RouteQuery, now time.Time) bool {
	if item.AccountUpstreamQuotaCooling(now) {
		return true
	}
	if item.Quota == nil {
		return false
	}
	if item.Quota.Exceeded {
		return true
	}
	if item.Quota.Confidence == string(providers.QuotaConfidenceUnknown) {
		return false
	}
	if !q.fefoNow.IsZero() {
		if _, depleted, tracked := fefoQuotaState(item, q.fefoNow); tracked && depleted {
			return true
		}
	}
	var floor float64
	var applies bool
	switch item.Quota.Unit {
	case "credits":
		floor, applies = q.creditFloorDefault, true
		if item.CreditFloor != nil {
			floor = *item.CreditFloor
		}
	case "percent":
		floor, applies = q.percentFloorDefault, true
		if item.PercentFloor != nil {
			floor = *item.PercentFloor
		}
	}
	return applies && floor > 0 && !(item.Quota.Remaining > floor)
}

// restrictedAutoFreeModelForQuotaBlock returns a free route only when paid
// quota is blocked. Healthy accounts keep their existing enabled-model order.
func restrictedAutoFreeModelForQuotaBlock(item Item, q RouteQuery, now time.Time) string {
	if !isAutoModelName(effectiveModel(item, q)) || !item.ModelsRestricted ||
		!restrictedAutoQuotaBlocked(item, q, now) {
		return ""
	}
	return availableRestrictedAutoFreeModel(item, restrictedAutoModelCandidates(item, true), now)
}

// NativeModelID returns the provider-native catalog spelling for a public
// model. Trae config_name is case-sensitive; routing matches on the
// canonical form, but the upstream request must keep the original ID.
// Qoder's catalog reports a mapped_key that differs from the public ID, and
// its gateway routes only the mapped key, so a recorded mapping wins over the
// catalog's own spelling.
func NativeModelID(item Item, publicModel string) string {
	want := routeModel(publicModel)
	if want == "" {
		return strings.TrimSpace(publicModel)
	}
	if native := strings.TrimSpace(item.NativeModels[want]); native != "" {
		return native
	}
	for _, model := range item.Models {
		if CanonicalModelID(model) == want {
			return model
		}
	}
	for _, model := range item.ProvenModels {
		if CanonicalModelID(model) == want {
			return model
		}
	}
	return strings.TrimSpace(publicModel)
}

func providerAllowed(provider, region string, allowed []string) bool {
	return ProviderRegionAllowed(provider, region, allowed)
}

// itemWeight is the effective scheduling weight. Every account at the default
// keeps plain round-robin; differentiated accounts are picked proportionally.
func itemWeight(item Item) int {
	return NormalizeWeight(item.Weight)
}

// routeItemWeight prefers an aggregation member's configured weight over the
// account weight when this is an aggregated route. Member weights are already
// normalized by accounts.PrepareCreateAggregation (1..1_000_000), so they are
// used as-is; only account weights go through NormalizeWeight (1..100).
func routeItemWeight(item Item, q RouteQuery) int {
	if q.WeightResolver != nil {
		return q.WeightResolver(item)
	}
	return itemWeight(item)
}

func itemReady(item Item) bool {
	return item.Ready == nil || *item.Ready
}

// itemServesFreeModel reports whether publicModel is one this account prices at
// zero. A zero-price model spends no credits, so an exhausted account can still
// serve it; filtering it out on quota alone would drop the account from routes
// that would in fact work. Models the catalog has not priced are not assumed
// free — the price is unknown, and the account stays filtered out.
func itemServesFreeModel(item Item, publicModel string) bool {
	return itemServesFreeModelNorm(item, routeModel(publicModel))
}

func itemServesFreeModelNorm(item Item, want string) bool {
	if want == "" || len(item.FreeModels) == 0 {
		return false
	}
	for _, model := range item.FreeModels {
		if CanonicalModelID(model) == want {
			return true
		}
	}
	return false
}

func routeBaseMatches(item Item, q RouteQuery) bool {
	item = withRouteQuotaInputs(item, q)
	if routeQuotaExceeded(item, q) {
		return false
	}
	return routeReadyAndScoped(item, q)
}

// routeReadyAndScoped is routeBaseMatches without the quota gate, so callers
// can pair it with the quota check to tell "blocked only by quota" from
// "blocked by provider/region/readiness/exclusion" without duplicating the
// scoping conditions.
func routeReadyAndScoped(item Item, q RouteQuery) bool {
	if !itemReady(item) {
		return false
	}
	if _, skip := q.Excluded[item.ID]; skip {
		return false
	}
	if !providerAllowed(item.Provider, itemRegion(item), q.AllowedProviders) {
		return false
	}
	// PickRoute pre-normalizes query filters once. Item side still runs
	// Normalize* so empty/legacy spellings ("" region → global) keep matching.
	if q.ProviderFilter != "" && itemProviderFamily(item) != q.ProviderFilter {
		return false
	}
	if q.RegionFilter != "" && itemRegion(item) != q.RegionFilter {
		return false
	}
	if q.Eligible != nil && !q.Eligible(item) {
		return false
	}
	return true
}

// normalizeRouteFilters canonicalizes ProviderFilter / RegionFilter once per
// pick so routeMatches does not re-normalize them on every account.
func normalizeRouteFilters(q *RouteQuery) {
	if q.ProviderFilter != "" {
		q.ProviderFilter = NormalizeProviderFamily(q.ProviderFilter)
	}
	if q.RegionFilter != "" {
		q.RegionFilter = NormalizeRegion(q.RegionFilter)
	}
}

// routeBlockedByQuota reports whether an item would match the route except
// that its quota is exceeded. Free-model accounts are never quota-blocked:
// they spend no credits, so an exhausted account can still serve them.
func routeBlockedByQuota(item Item, q RouteQuery) bool {
	item = withRouteQuotaInputs(item, q)
	if !routeQuotaExceeded(item, q) {
		return false
	}
	resolved, ok := routeResolvedModel(item, q)
	if !ok {
		return false
	}
	return routeReadyAndScoped(item, q) && itemCouldServeModel(item, resolved)
}

// routeResolvedModel returns the concrete model this item serves for the
// route. For an aggregate route the resolver is authoritative: an item that
// belongs to no plan member must not fall back to the virtual public model.
// Otherwise an empty-catalog account in another region could be admitted by
// the generic unknown-catalog fail-open and dispatched with the virtual ID.
func routeResolvedModel(item Item, q RouteQuery) (string, bool) {
	if q.ModelResolver == nil {
		return q.PublicModel, true
	}
	resolved := q.ModelResolver(item)
	if routeModel(resolved) == "" {
		return "", false
	}
	return resolved, true
}

func routeMatches(item Item, q RouteQuery) bool {
	item = withRouteQuotaInputs(item, q)
	if q.ModelResolver == nil {
		// Non-aggregate route: every candidate resolves to the same public
		// model, so normalize it once here instead of four times inside the
		// quota and model helpers.
		want := routeModel(q.PublicModel)
		auto := isAutoModelName(q.PublicModel)
		if routeQuotaExceededPre(item, q, q.PublicModel, want, auto) {
			return false
		}
		if !routeReadyAndScoped(item, q) {
			return false
		}
		return itemHasModelPre(item, want, auto)
	}
	if routeQuotaExceeded(item, q) {
		return false
	}
	if !routeReadyAndScoped(item, q) {
		return false
	}
	resolved, ok := routeResolvedModel(item, q)
	return ok && itemHasModel(item, resolved)
}

func routeHintMatches(item Item, q RouteQuery) bool {
	item = withRouteQuotaInputs(item, q)
	if !routeBaseMatches(item, q) {
		return false
	}
	resolved, ok := routeResolvedModel(item, q)
	return ok && itemCouldServeModel(item, resolved)
}

type Pool struct {
	mu    sync.Mutex
	items []Item
	// byID maps account ID → index in items so ID lookups on the request path
	// (ByID, Acquire, Release, MarkOK, MarkClassified, ...) are O(1) instead of
	// a full slice scan per call. Guarded by mu; maintained by Upsert/Remove
	// and lazily rebuilt by indexLocked if items were replaced out of band.
	byID map[string]int
	// stateChanged is closed and replaced whenever scheduling state can make a
	// previously saturated route dispatchable again. Requests waiting for an
	// account slot snapshot this channel before scanning, then re-pick on wake.
	stateChanged chan struct{}
	// lastPicked tracks the rotation cursor per route, keyed by
	// provider|region|model, as the *ID* of the previous pick.
	//
	// A numeric index into a shrinking candidate set silently re-seats the
	// rotation: candidates drop out whenever a retry excludes an account, an
	// account enters cooldown, or a model becomes unavailable. Indexing a
	// monotonic counter into that changing slice starves some accounts and
	// hammers others. Keying on the previous pick's ID resumes rotation at
	// the account that follows it, whatever happened in between.
	lastPicked map[string]string
	// lastRegion remembers the region a route was last served from. Request
	// handlers pin the region from whichever account is picked first, so an
	// unpinned pick decides the region for the whole request. Without this a
	// mixed-region pool would flip between regions as rotation advances.
	lastRegion map[string]string
	// weightCounter holds smooth-WRR running counters per route, keyed like
	// lastPicked and then by account ID. Only used when weights differ.
	weightCounter   map[string]map[string]int64
	routingStrategy string
	// aggregationStrategyOverride, when true, lets each aggregate model use
	// its own Strategy field. When false, aggregate routes inherit the global
	// routingStrategy and ignore per-model Strategy (except failover budgets).
	aggregationStrategyOverride bool
	// defaultCreditFloor is the global credit floor applied to accounts that
	// have no per-account override. Zero disables the floor. Guarded by mu.
	defaultCreditFloor  float64
	defaultPercentFloor float64
	// circuitPolicy + circuitCounts implement soft-open fuses before a
	// cooldown clock is written (LiteLLM allowed_fails / Portkey CB).
	circuitPolicy CircuitPolicy
	circuitCounts map[string]circuitCounter
	// adaptive holds per-account live health for RoutingStrategyAdaptive.
	adaptive map[string]*adaptiveSample
	// lastAdaptiveRoll is the [0,1) draw from the most recent adaptive /
	// SelectStateful pick under p.mu (replayable AdaptivePickWeighted roll).
	lastAdaptiveRoll float64
	// stateCounter is the monotonic source for Item.StateVersion. Bumped
	// under p.mu on every persistable mutation, so the version stamped onto
	// a snapshot reflects its true production order even though the observer
	// runs after the lock is released.
	stateCounter uint64
	// quotaCooldownCounter assigns unique, monotonic generations to account
	// quota cooldown writes without retaining tombstones for deleted accounts.
	quotaCooldownCounter uint64
	observer             PoolObserver
	// catalogGeneration bumps whenever any account's L0 catalog is written or
	// expired. Display projections memoize against this, not a wall-clock TTL.
	catalogGeneration atomic.Uint64
	// routeCand / regionTally are PickRoute scratch buffers reused under mu so
	// candidate build/sort/region tally avoid a fresh alloc and (for sort)
	// avoid swapping full Item values on every request.
	routeCand   []int
	coreCands   []route.Candidate
	regionTally map[string]int
}

// PoolObserver receives a cloned Item after a persistable mutation
// (MarkClassified / MarkOK). The callback is data-only: Pool never
// accepts *Store, and the Manager persist goroutine is the writer.
type PoolObserver func(Item)

// rotationLimit bounds the cursor map so long-tailed model IDs cannot grow it
// without bound. Hitting the limit resets every route's cursor, which costs
// one rotation reseed rather than unbounded memory.
const rotationLimit = 4096

func rotationKey(q RouteQuery) string {
	model := routeModel(q.PublicModel)
	return providerFilterKey(q) + "|" + itemRegion(Item{Region: q.RegionFilter}) + "|" + model
}

func providerFilterKey(q RouteQuery) string {
	if q.ProviderFilter != "" {
		return strings.ToLower(strings.TrimSpace(q.ProviderFilter))
	}
	return "*"
}

// effectiveRoutingStrategy resolves the strategy actually used for one query.
// Model pools may override the global pool strategy; every route helper must
// agree with PickRoute or retry counts and quota gates diverge from selection.
func (p *Pool) effectiveRoutingStrategy(q RouteQuery) string {
	strategy := p.routingStrategy
	if q.StrategyOverride != "" {
		raw := strings.ToLower(strings.TrimSpace(q.StrategyOverride))
		if raw == AggregationStrategyPriority {
			strategy = AggregationStrategyPriority
		} else {
			strategy = NormalizeRoutingStrategy(q.StrategyOverride)
		}
	}
	return strategy
}

func NewPool(urls []string, ids []string) *Pool {
	items := make([]Item, 0, len(urls))
	for i, url := range urls {
		id := "default"
		if i < len(ids) && ids[i] != "" {
			id = ids[i]
		} else if len(urls) > 1 {
			id = "worker-" + itoa(i+1)
		}
		items = append(items, Item{
			ID: id, URL: url, Provider: "qoder", Runtime: "child_process",
		})
	}
	return &Pool{
		items:                       items,
		routingStrategy:             RoutingStrategyWeightedRoundRobin,
		aggregationStrategyOverride: false,
		defaultCreditFloor:          0,
		defaultPercentFloor:         0,
		circuitPolicy:               DefaultCircuitPolicy(),
		circuitCounts:               map[string]circuitCounter{},
	}
}

// SetDefaultCreditFloor sets the global floor applied to accounts without a
// per-account override. Zero disables the floor.
func (p *Pool) SetDefaultCreditFloor(floor float64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.defaultCreditFloor = floor
	p.mu.Unlock()
}

// SetDefaultPercentFloor sets the global floor for percent-denominated quota.
// Zero disables the percent floor.
func (p *Pool) SetDefaultPercentFloor(floor float64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.defaultPercentFloor = floor
	p.mu.Unlock()
}

// SetCreditFloor sets one account's per-account credit-floor override.
func (p *Pool) SetCreditFloor(id string, floor *float64) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := p.indexLocked(id); i >= 0 {
		p.items[i].CreditFloor = floor
	}
}

// SetPercentFloor sets one account's per-account percent-floor override.
func (p *Pool) SetPercentFloor(id string, floor *float64) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := p.indexLocked(id); i >= 0 {
		p.items[i].PercentFloor = floor
	}
}

func (p *Pool) SetRoutingStrategy(strategy string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.routingStrategy = NormalizeRoutingStrategy(strategy)
	p.lastPicked = make(map[string]string)
	p.lastRegion = make(map[string]string)
	p.weightCounter = make(map[string]map[string]int64)
	p.mu.Unlock()
}

func (p *Pool) RoutingStrategy() string {
	if p == nil {
		return RoutingStrategyWeightedRoundRobin
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return NormalizeRoutingStrategy(p.routingStrategy)
}

// SetAggregationStrategyOverride toggles whether aggregate models may override
// the global routing strategy. Nil-safe.
func (p *Pool) SetAggregationStrategyOverride(enabled bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.aggregationStrategyOverride = enabled
	p.mu.Unlock()
}

// AggregationStrategyOverride reports whether per-model aggregate strategies
// replace the global routing strategy for logical model routes.
func (p *Pool) AggregationStrategyOverride() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.aggregationStrategyOverride
}

func (p *Pool) SetWeight(id string, weight int) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := p.indexLocked(id); i >= 0 {
		p.items[i].Weight = NormalizeWeight(weight)
	}
}

func (p *Pool) Len() int {
	return p.LenRoute(RouteQuery{})
}

// PoolCounts is a lock-scoped snapshot of live pool occupancy for console
// summaries. It avoids rebuilding full AccountView rows on every poll.
type PoolCounts struct {
	Items    int
	Ready    int
	Hot      int
	Cooling  int
	InFlight int
}

// Counts returns ready/hot/cooling/in-flight totals from the live pool.
func (p *Pool) Counts() PoolCounts {
	if p == nil {
		return PoolCounts{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	out := PoolCounts{Items: len(p.items)}
	for _, item := range p.items {
		// Match chat routing: outside the daily availability window does not
		// count as ready even when the runtime itself is healthy.
		if itemReady(item) && itemScheduleOpen(item, now) {
			out.Ready++
		}
		if item.Hot != nil && *item.Hot {
			out.Hot++
		}
		if itemDown(item, now) {
			out.Cooling++
		}
		out.InFlight += item.InFlight
	}
	return out
}

// LiveSlot is the pool-side occupancy/cooldown slice for one /api/live poll.
type LiveSlot struct {
	InFlight       int
	InFlightSince  time.Time
	DownUntil      time.Time
	ModelDownUntil map[string]time.Time
	LastKind       string
}

// LiveSlots returns a one-lock occupancy map keyed by account id.
func (p *Pool) LiveSlots() map[string]LiveSlot {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	out := make(map[string]LiveSlot, len(p.items))
	for _, item := range p.items {
		slot := LiveSlot{
			InFlight:      item.InFlight,
			InFlightSince: item.InFlightSince,
			LastKind:      item.LastKind,
		}
		if !item.DownUntil.IsZero() && now.Before(item.DownUntil) {
			slot.DownUntil = item.DownUntil
		}
		if len(item.ModelDownUntil) > 0 {
			models := make(map[string]time.Time, len(item.ModelDownUntil))
			for model, until := range item.ModelDownUntil {
				if now.Before(until) {
					models[model] = until
				}
			}
			if len(models) > 0 {
				slot.ModelDownUntil = models
			}
		}
		out[item.ID] = slot
	}
	return out
}

// ConsoleSlot is the pool slice an AccountView list needs without cloning
// Catalog / Models / routing maps from Item.clone.
type ConsoleSlot struct {
	Ready                  *bool
	Hot                    *bool
	InFlight               int
	InFlightSince          time.Time
	Restarts               int
	RuntimeState           string
	RestartBackoffLevel    int
	NextRestartAt          time.Time
	Quota                  *QuotaSnapshot
	LastError              string
	LastKind               string
	DownUntil              time.Time
	UpstreamDownUntil      time.Time
	GatewayDownUntil       time.Time
	ModelDownUntil         map[string]time.Time
	ModelUpstreamDownUntil map[string]time.Time
	ModelGatewayDownUntil  map[string]time.Time
}

// ConsoleSlots returns one-lock console projections keyed by account id.
func (p *Pool) ConsoleSlots() map[string]ConsoleSlot {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]ConsoleSlot, len(p.items))
	for _, item := range p.items {
		slot := ConsoleSlot{
			Ready:               item.Ready,
			Hot:                 item.Hot,
			InFlight:            item.InFlight,
			InFlightSince:       item.InFlightSince,
			Restarts:            item.Restarts,
			RuntimeState:        item.RuntimeState,
			RestartBackoffLevel: item.RestartBackoffLevel,
			NextRestartAt:       item.NextRestartAt,
			LastError:           item.LastError,
			LastKind:            item.LastKind,
			DownUntil:           item.DownUntil,
			UpstreamDownUntil:   item.UpstreamDownUntil,
			GatewayDownUntil:    item.GatewayDownUntil,
		}
		if item.Quota != nil {
			q := *item.Quota
			slot.Quota = &q
		}
		if len(item.ModelDownUntil) > 0 {
			slot.ModelDownUntil = copyTimeMap(item.ModelDownUntil)
		}
		if len(item.ModelUpstreamDownUntil) > 0 {
			slot.ModelUpstreamDownUntil = copyTimeMap(item.ModelUpstreamDownUntil)
		}
		if len(item.ModelGatewayDownUntil) > 0 {
			slot.ModelGatewayDownUntil = copyTimeMap(item.ModelGatewayDownUntil)
		}
		out[item.ID] = slot
	}
	return out
}

func copyTimeMap(in map[string]time.Time) map[string]time.Time {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]time.Time, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// LenRoute counts the candidate set for one route query, so retry attempts
// match the current pool instead of every registered account.
// ReadyItems returns ready accounts for a route without moving a cursor.
// Aggregation seat scans only need identity, catalog snapshots, ProvenModels,
// Quota, and InFlight after the readiness filters run under p.mu, so this
// uses cloneReady (clears cooldown maps; shares ProvenModels/Quota).
func (p *Pool) ReadyItems(q RouteQuery) []Item {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	normalizeRouteFilters(&q)
	now := time.Now()
	if p.effectiveRoutingStrategy(q) == RoutingStrategyFEFO {
		q.fefoNow = now
	}
	q.creditFloorDefault = p.defaultCreditFloor
	q.percentFloorDefault = p.defaultPercentFloor
	out := make([]Item, 0, len(p.items))
	for _, item := range p.items {
		if routeMatches(item, q) && routeAccountAvailable(item, q, now) && !itemModelDown(item, q, now) && !itemSaturated(item) && itemScheduleOpen(item, now) {
			out = append(out, item.cloneReady())
		}
	}
	return out
}

// RotateIDs orders ids from the round-robin cursor. advance moves the cursor
// to the id this call starts on. A failover call leaves the cursor where the
// request's first pick put it.
func (p *Pool) RotateIDs(key string, ids []string, advance bool) []string {
	if p == nil || len(ids) == 0 {
		return append([]string(nil), ids...)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ensureRotationKey(key)
	start := 0
	if last, ok := p.lastPicked[key]; ok {
		for i, id := range ids {
			if id == last {
				if advance {
					start = (i + 1) % len(ids)
				} else {
					start = i
				}
				break
			}
		}
	}
	if advance {
		p.lastPicked[key] = ids[start]
	}
	out := make([]string, 0, len(ids))
	out = append(out, ids[start:]...)
	out = append(out, ids[:start]...)
	return out
}

// AggregateCandidateCount counts concrete (account, member) pairs that can
// serve one aggregate route. LenRoute intentionally counts accounts, but a
// request may need several attempts on the same account when it exposes more
// than one member model. The retry budget must cover those member attempts or
// a healthy second member can never be reached.
func (p *Pool) AggregateCandidateCount(q RouteQuery, plan *AggregatePlan) int {
	if p == nil || plan == nil {
		return 0
	}
	members := plan.routingMembers()
	if len(members) == 0 {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	normalizeRouteFilters(&q)
	now := time.Now()
	if p.effectiveRoutingStrategy(q) == RoutingStrategyFEFO {
		q.fefoNow = now
	}
	q.creditFloorDefault = p.defaultCreditFloor
	q.percentFloorDefault = p.defaultPercentFloor
	count := 0
	for i := range p.items {
		item := p.items[i]
		if !itemScheduleOpen(item, now) {
			continue
		}
		for _, member := range members {
			if member.AccountID != "" && member.AccountID != item.ID {
				continue
			}
			if member.Region != "" && NormalizeRegion(member.Region) != itemRegion(item) {
				continue
			}
			if aggregateMemberProvider(member.Provider) != aggregateMemberProvider(itemProvider(item)) {
				continue
			}
			if !itemHasModel(item, member.Model) {
				continue
			}
			memberQuery := q
			memberQuery.PublicModel = member.Model
			memberQuery.ModelResolver = nil
			memberQuery.PriorityResolver = nil
			memberQuery.WeightResolver = nil
			if routeMatches(item, memberQuery) {
				count++
			}
		}
	}
	return count
}
func (p *Pool) LenRoute(q RouteQuery) int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	normalizeRouteFilters(&q)
	if p.effectiveRoutingStrategy(q) == RoutingStrategyFEFO {
		q.fefoNow = time.Now()
	}
	q.creditFloorDefault = p.defaultCreditFloor
	q.percentFloorDefault = p.defaultPercentFloor
	count := 0
	for _, item := range p.items {
		if routeMatches(item, q) {
			count++
		}
	}
	return count
}

// HasCapacity reports whether the route has an account that can take a
// request right now: ready, not cooling, and under its concurrency cap.
// A route whose only accounts are concurrency-saturated returns false so
// session affinity can leave a full provider instead of failing the request.
func (p *Pool) HasCapacity(q RouteQuery) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	normalizeRouteFilters(&q)
	now := time.Now()
	if p.effectiveRoutingStrategy(q) == RoutingStrategyFEFO {
		q.fefoNow = now
	}
	q.creditFloorDefault = p.defaultCreditFloor
	q.percentFloorDefault = p.defaultPercentFloor
	for _, item := range p.items {
		if routeMatches(item, q) && routeAccountAvailable(item, q, now) && !itemModelDown(item, q, now) && !itemSaturated(item) && itemScheduleOpen(item, now) {
			return true
		}
	}
	return false
}

// QuotaBlockedForModel reports whether at least one account could serve the
// model but is kept out of routing solely because its quota is exceeded. The
// caller uses this to surface a quota error instead of a generic "no accounts
// available" when every model-serving account is out of credits.
func (p *Pool) QuotaBlockedForModel(q RouteQuery) (Item, bool) {
	if p == nil {
		return Item{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	normalizeRouteFilters(&q)
	if p.effectiveRoutingStrategy(q) == RoutingStrategyFEFO {
		q.fefoNow = time.Now()
	}
	q.creditFloorDefault = p.defaultCreditFloor
	q.percentFloorDefault = p.defaultPercentFloor
	for _, item := range p.items {
		if routeBlockedByQuota(item, q) {
			return item.clone(), true
		}
	}
	return Item{}, false
}

// CooldownModelID resolves the account's native catalog ID for a public or
// alias model without copying the whole item. The success path calls this
// once per request, so a deep clone here would put a catalog-sized allocation
// on every MarkOK. Returns publicModel unchanged when the account is unknown.
func (p *Pool) CooldownModelID(id, publicModel string) string {
	if p == nil || id == "" {
		return publicModel
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	q := RouteQuery{
		PublicModel:         publicModel,
		creditFloorDefault:  p.defaultCreditFloor,
		percentFloorDefault: p.defaultPercentFloor,
	}
	if p.effectiveRoutingStrategy(q) == RoutingStrategyFEFO {
		q.fefoNow = now
	}
	if i := p.indexLocked(id); i >= 0 {
		if freeModel := restrictedAutoFreeModelForQuotaBlock(p.items[i], q, now); freeModel != "" {
			return cooldownModelKey(freeModel)
		}
		return cooldownModelKey(AccountModelID(p.items[i], publicModel))
	}
	return publicModel
}

func (p *Pool) ByID(id string) (Item, bool) {
	if p == nil {
		return Item{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := p.indexLocked(id); i >= 0 {
		return p.items[i].clone(), true
	}
	return Item{}, false
}

// rebuildByIDLocked rebuilds the ID index. Callers must hold p.mu.
func (p *Pool) rebuildByIDLocked() {
	index := make(map[string]int, len(p.items))
	for i := range p.items {
		index[p.items[i].ID] = i
	}
	p.byID = index
}

// indexLocked returns the position of id in p.items, or -1. Callers must hold
// p.mu. The index is verified against the live slice so a stale entry (for
// example after a direct test mutation) degrades to a scan instead of a wrong
// item.
func (p *Pool) indexLocked(id string) int {
	if id == "" {
		return -1
	}
	if p.byID == nil {
		p.rebuildByIDLocked()
	}
	if i, ok := p.byID[id]; ok && i >= 0 && i < len(p.items) && p.items[i].ID == id {
		return i
	}
	for i := range p.items {
		if p.items[i].ID == id {
			p.byID[id] = i
			return i
		}
	}
	return -1
}

// StateChanged returns a channel that closes on the next scheduling-state
// mutation (slot release, account upsert/remove, or health/probe update).
// Callers snapshot it before scanning candidates so a release between the
// scan and the wait cannot be lost.
func (p *Pool) StateChanged() <-chan struct{} {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stateChanged == nil {
		p.stateChanged = make(chan struct{})
	}
	return p.stateChanged
}

func (p *Pool) notifyStateChangedLocked() {
	if p.stateChanged != nil {
		close(p.stateChanged)
	}
	p.stateChanged = make(chan struct{})
}

func (p *Pool) Pick(prefer string, excluded map[string]struct{}) (Item, bool) {
	return p.PickRoute(RouteQuery{PreferAccount: prefer, Excluded: excluded})
}

// PickRoute picks one item. Provider filtering, cooldown, pin, exclusion, and
// round-robin are applied in that order. The fallback path returns the item
// with the earliest cooldown so callers can surface a classified error.
//
// The returned Item is a clone: once the pool lock is released the caller may
// inspect cooldown maps and catalog slices while other requests mutate the
// live entry, so aliasing them would be a data race.
func (p *Pool) PickRoute(q RouteQuery) (Item, bool) {
	if p == nil {
		return Item{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.items) == 0 {
		return Item{}, false
	}
	now := time.Now()
	normalizeRouteFilters(&q)
	if p.effectiveRoutingStrategy(q) == RoutingStrategyFEFO {
		q.fefoNow = now
	}
	q.creditFloorDefault = p.defaultCreditFloor
	q.percentFloorDefault = p.defaultPercentFloor
	item, ok := p.pickRouteLocked(q)
	if !ok {
		return Item{}, false
	}
	item = withRouteQuotaInputs(item.clone(), q)
	if freeModel := restrictedAutoFreeModelForQuotaBlock(item, q, now); freeModel != "" {
		item.routedAutoModel = freeModel
	}
	return item, true
}

func (p *Pool) pickRouteLocked(q RouteQuery) (Item, bool) {
	now := time.Now()
	normalizeRouteFilters(&q)
	strategy := p.effectiveRoutingStrategy(q)
	if strategy == RoutingStrategyFEFO {
		q.fefoNow = now
	}
	q.creditFloorDefault = p.defaultCreditFloor
	q.percentFloorDefault = p.defaultPercentFloor
	// Priority aggregation routes order candidates by canvas priority. A
	// session pin must never bypass that order: a pin on a later seat reached
	// during an earlier failover (for example the final custom-API seat) is
	// ignored while an earlier seat still has a ready candidate. Other
	// strategies keep the historical hot-pin short-circuit so round-robin /
	// weighted session affinity is unchanged.
	priorityOrdered := strategy == AggregationStrategyPriority && q.PriorityResolver != nil
	if q.PreferAccount != "" && !priorityOrdered {
		if pinned, handled, ok := p.preferAccountLocked(q, now); handled {
			return pinned, ok
		}
		// Historical Qoder clients may pin an unknown account label; fall back
		// to normal scheduling like the pre-provider pool did. A cooling pin
		// sticky-escapes among eligible accounts that still serve the model.
	}
	// One pass: collect ready candidate *indices* into a reused buffer so we
	// never allocate a fresh []Item and never swap full Item values in sort.
	cand := p.routeCand[:0]
	if cap(cand) < len(p.items) {
		cand = make([]int, 0, len(p.items))
	}
	for i := range p.items {
		item := p.items[i]
		if !routeMatches(item, q) {
			continue
		}
		if routeAccountAvailable(item, q, now) && !itemModelDown(item, q, now) && !itemSaturated(item) && itemScheduleOpen(item, now) {
			cand = append(cand, i)
		}
	}
	p.routeCand = cand
	// Candidates that are ready right now. Sorted by ID so the rotation
	// cursor can resume from the previous pick even as the set changes.
	if len(cand) == 0 {
		// Nothing is ready right now. Distinguish the two failure modes so
		// the caller does not dispatch a request that the worker is
		// guaranteed to reject: if every eligible account is only
		// concurrency-saturated (no cooldown in effect), MaxInFlight is the
		// sole bottleneck and the executor should back off rather than send.
		// If any account is cooling, surface the one that frees up soonest so
		// the caller can report a classified retry-after error.
		var best Item
		found := false
		for i := range p.items {
			item := p.items[i]
			if !routeHintMatches(item, q) {
				continue
			}
			if routeAccountAvailable(item, q, now) && !itemModelDown(item, q, now) && itemScheduleOpen(item, now) {
				// Saturated only — skip; not a candidate for the retry hint.
				continue
			}
			if !found || resumeAt(item, q, now).Before(resumeAt(best, q, now)) {
				best = item
				found = true
			}
		}
		return best, found
	}
	// Priority strategy: order candidates by the aggregation member's
	// configured priority (lower first), then ID for a stable tie-break. The
	// existing failover loop excludes the picked account on error, which
	// naturally falls through to the next priority.
	items := p.items
	if strategy == AggregationStrategyPriority && q.PriorityResolver != nil {
		slices.SortStableFunc(cand, func(a, b int) int {
			ia, ib := items[a], items[b]
			pi, pj := q.PriorityResolver(ia), q.PriorityResolver(ib)
			if pi != pj {
				if pi < pj {
					return -1
				}
				return 1
			}
			return strings.Compare(ia.ID, ib.ID)
		})
	} else {
		slices.SortFunc(cand, func(a, b int) int {
			return strings.Compare(items[a].ID, items[b].ID)
		})
	}
	key := rotationKey(q)
	p.ensureRotationKey(key)
	// When the caller has not pinned a region, keep serving the region this
	// route used last (if it still has a candidate). Request handlers pin the
	// region from the first account picked, so an unpinned pick decides the
	// region for the whole request; letting rotation decide it would flip
	// regions as rotation advances. On a cold route there is no history, so
	// pick the region with the most candidates and remember it — starting at
	// the alphabetically first account would otherwise let one small region
	// capture the route.
	//
	// Region affinity is only meaningful for a single-provider route. A
	// cross-provider route (a bare model shared by several provider families,
	// or an aggregated model whose members carry their own provider/region)
	// must rank every member; latching one region would silently pin the whole
	// route to that region's provider and strand the other members.
	if q.RegionFilter == "" && q.ModelResolver == nil {
		// One pass answers both questions: cross-provider, and whether every
		// candidate sits in a single region (the common deployment). A
		// single-region set cannot be narrowed by the latch, so recording the
		// region is enough and the tally/filter scans are skipped.
		first := items[cand[0]]
		firstProvider := itemProvider(first)
		firstRegion := itemRegion(first)
		crossProvider := false
		singleRegion := true
		for _, idx := range cand[1:] {
			it := items[idx]
			if itemProvider(it) != firstProvider {
				crossProvider = true
			}
			if singleRegion && itemRegion(it) != firstRegion {
				singleRegion = false
			}
			if crossProvider && !singleRegion {
				break
			}
		}
		switch {
		case crossProvider, singleRegion:
			p.lastRegion[key] = firstRegion
		default:
			if previous, ok := p.lastRegion[key]; ok {
				// The latch is a hint, not a commitment: the pool can change
				// underneath it. Keep the remembered region only while it still
				// carries a fair share of the route; a latch left far behind by
				// a bulk pool change is dropped so the route re-seats below.
				latched := countRegionIdx(items, cand, previous)
				if latched > 0 && !regionLatchStaleIdx(p, items, cand, latched) {
					cand = filterRegionIdx(items, cand, previous)
				} else {
					delete(p.lastRegion, key)
				}
			}
			if _, ok := p.lastRegion[key]; !ok {
				if preferred := largestRegionIdx(p, items, cand); preferred != "" {
					p.lastRegion[key] = preferred
					cand = filterRegionIdx(items, cand, preferred)
				}
			}
		}
	} else {
		p.lastRegion[key] = itemRegion(items[cand[0]])
	}
	if strategy == RoutingStrategyFEFO {
		cand = fefoCandidateIdx(items, cand, q.PublicModel, now, q.ModelResolver)
	}
	p.routeCand = cand
	// All strategies pick from candidate indices — no per-request []Item materialize.
	if useCoreRouteLive(strategy) {
		picked := p.pickViaCoreLocked(items, cand, q, strategy, key)
		p.lastPicked[key] = picked.ID
		p.lastRegion[key] = itemRegion(picked)
		return picked, true
	}
	if strategy == AggregationStrategyPriority && q.PriorityResolver != nil {
		// Canvas priority defines strict tiers. cand is sorted by
		// (priority asc, id asc), so the highest-priority ready tier is the
		// contiguous prefix sharing cand[0]'s priority. Selection never leaves
		// this tier while it has a ready account, so a request cannot escape to
		// a later canvas seat (e.g. the final custom-API seat).
		tierCand := topPriorityTierCand(items, cand, q.PriorityResolver)

		var picked Item
		pickedSet := false
		// Same-tier session affinity wins inside the top tier so a multi-turn
		// conversation keeps its provider-side session/prefix cache. A pin on a
		// lower tier is deliberately ignored: canvas priority wins and the
		// request must not escape to a later seat while an earlier seat still has
		// a ready account.
		if q.PreferAccount != "" {
			if idx := candidateIndexByID(items, tierCand, q.PreferAccount); idx >= 0 {
				picked = items[idx]
				pickedSet = true
			}
		}
		if !pickedSet {
			// No same-tier pin: spread the tier's accounts by their own account
			// weight (the console "priority" 1..100) and live health (error EMA,
			// TTFB, in-flight). A wildcard seat shares one member weight, so the
			// member resolver is dropped for in-tier scoring; keeping it would
			// give every sibling the same base and collapse the choice back to
			// ID order. ModelResolver is retained so adaptive samples stay keyed
			// by the resolved upstream model.
			tierQ := q
			tierQ.WeightResolver = nil
			picked = p.pickAdaptiveIdx(items, tierCand, tierQ, p.lastPicked[key])
		}
		p.lastPicked[key] = picked.ID
		p.lastRegion[key] = itemRegion(picked)
		return picked, true
	}
	var picked Item
	switch strategy {
	case RoutingStrategyAdaptive:
		picked = p.pickAdaptiveIdx(items, cand, q, p.lastPicked[key])
	case RoutingStrategyLeastBusy:
		picked = pickLeastBusyIdx(items, cand, p.lastPicked[key])
	case RoutingStrategyFillFirst:
		picked = pickFillFirstWithWeightIdx(items, cand, q)
	case RoutingStrategyWeightedRoundRobin:
		weighted, ok := p.pickWeightedIdx(items, cand, key, q)
		if !ok {
			picked = items[cand[successorIndexIdx(items, cand, p.lastPicked[key])]]
		} else {
			// Differentiated weights: smooth weighted round-robin keeps the
			// load proportional without bursting one high-weight account first.
			picked = weighted
		}
	default:
		picked = items[cand[successorIndexIdx(items, cand, p.lastPicked[key])]]
	}
	p.lastPicked[key] = picked.ID
	p.lastRegion[key] = itemRegion(picked)
	return picked, true
}

// candidateIndexByID returns the index into cand (indices into p.items) for the
// given account ID, or -1 when it is not a ready candidate for this query.
func candidateIndexByID(items []Item, cand []int, id string) int {
	for _, idx := range cand {
		if items[idx].ID == id {
			return idx
		}
	}
	return -1
}

// topPriorityTierCand returns the contiguous prefix of a priority-sorted cand
// that shares the highest-priority (lowest numeric) member priority. cand must
// already be sorted by (priority asc, id asc); the sort in pickRouteLocked
// guarantees that. It is a pure slice view (no allocation) so the caller can
// run in-tier selection without materializing a second candidate set.
func topPriorityTierCand(items []Item, cand []int, resolver func(Item) int) []int {
	if len(cand) == 0 || resolver == nil {
		return cand
	}
	top := resolver(items[cand[0]])
	end := 1
	for end < len(cand) && resolver(items[cand[end]]) == top {
		end++
	}
	return cand[:end]
}

// preferAccountLocked resolves PreferAccount under p.mu. handled=true means the
// pin path decided the outcome (ok may still be false for model-mismatch).
func (p *Pool) preferAccountLocked(q RouteQuery, now time.Time) (Item, bool, bool) {
	var pinned *Item
	for i := range p.items {
		if p.items[i].ID != q.PreferAccount {
			continue
		}
		copy := p.items[i]
		pinned = &copy
		break
	}
	if pinned == nil {
		return Item{}, false, false
	}
	if _, skip := q.Excluded[pinned.ID]; skip {
		return Item{}, false, false
	}
	if routeModel(q.PublicModel) != "" && !itemCouldServeModel(*pinned, effectiveModel(*pinned, q)) {
		return Item{}, true, false
	}
	if routeMatches(*pinned, q) && routeAccountAvailable(*pinned, q, now) &&
		!itemModelDown(*pinned, q, now) && !itemSaturated(*pinned) && itemScheduleOpen(*pinned, now) {
		return *pinned, true, true
	}
	return Item{}, false, false
}

func pickFillFirstWithWeightIdx(items []Item, cand []int, q RouteQuery) Item {
	picked := items[cand[0]]
	for _, idx := range cand[1:] {
		item := items[idx]
		if routeItemWeight(item, q) > routeItemWeight(picked, q) ||
			(routeItemWeight(item, q) == routeItemWeight(picked, q) && item.ID < picked.ID) {
			picked = item
		}
	}
	return picked
}

// pickLeastBusyIdx chooses the candidate with the fewest in-flight requests.
// Ties rotate from lastID so a quiet pair does not pin forever.
// cand is already ID-sorted by PickRoute, so a single forward scan finds the
// successor among ties without allocating a secondary slice.
func pickLeastBusyIdx(items []Item, cand []int, lastID string) Item {
	minInFlight := items[cand[0]].InFlight
	for _, idx := range cand[1:] {
		if items[idx].InFlight < minInFlight {
			minInFlight = items[idx].InFlight
		}
	}
	first := -1
	for _, idx := range cand {
		item := items[idx]
		if item.InFlight != minInFlight {
			continue
		}
		if first < 0 {
			first = idx
		}
		if lastID == "" || item.ID > lastID {
			return item
		}
	}
	return items[first]
}

// pickWeightedIdx runs smooth weighted round-robin when candidates have differing
// weights. It reports false when every candidate shares one weight, which
// leaves plain round-robin in charge: with a uniform pool the two are
// equivalent, and the ID cursor is what keeps rotation stable across a
// changing candidate set.
func (p *Pool) pickWeightedIdx(items []Item, cand []int, key string, q RouteQuery) (Item, bool) {
	total := int64(0)
	uniform := true
	first := routeItemWeight(items[cand[0]], q)
	for _, idx := range cand {
		weight := int64(routeItemWeight(items[idx], q))
		total += weight
		if weight != int64(first) {
			uniform = false
		}
	}
	if uniform || total <= 0 {
		return Item{}, false
	}
	if p.weightCounter == nil {
		p.weightCounter = map[string]map[string]int64{}
	}
	if p.weightCounter[key] == nil {
		p.weightCounter[key] = map[string]int64{}
	}
	// Smooth WRR: add each candidate's weight to its running counter and take
	// the largest, then subtract the total from the winner. This spreads picks
	// evenly across a window instead of front-loading the heaviest candidate.
	best := -1
	var bestCurrent int64
	for _, idx := range cand {
		item := items[idx]
		current := p.weightCounter[key][item.ID] + int64(routeItemWeight(item, q))
		p.weightCounter[key][item.ID] = current
		if best < 0 || current > bestCurrent {
			best = idx
			bestCurrent = current
		}
	}
	if best < 0 {
		return Item{}, false
	}
	p.weightCounter[key][items[best].ID] -= total
	return items[best], true
}

// successorIndexIdx returns the position in cand of the first candidate ordered
// after lastID, wrapping to the head. Candidates are sorted by ID, so this
// resumes rotation at the account following the previous pick even when
// candidates were filtered out in between. An empty lastID starts at the head.
func successorIndexIdx(items []Item, cand []int, lastID string) int {
	if lastID == "" {
		return 0
	}
	index := sort.Search(len(cand), func(i int) bool { return items[cand[i]].ID > lastID })
	if index >= len(cand) {
		return 0
	}
	return index
}

// ensureRotationKey keeps the cursor map bounded. Must be called with p.mu held.
func (p *Pool) ensureRotationKey(key string) {
	if p.lastPicked == nil {
		p.lastPicked = make(map[string]string)
	}
	if p.lastRegion == nil {
		p.lastRegion = make(map[string]string)
	}
	if _, ok := p.lastPicked[key]; !ok && len(p.lastPicked) >= rotationLimit {
		p.lastPicked = make(map[string]string)
		p.lastRegion = make(map[string]string)
		p.weightCounter = make(map[string]map[string]int64)
	}
}

// regionLatchStaleIdx reports whether a route's remembered region has been
// left far behind by the rest of its candidates. The factor-of-two hysteresis
// keeps a roughly balanced pool on its current region instead of thrashing
// between two comparable regions, while a latch left behind by a bulk pool
// change is dropped so the route re-seats on the largest region. Must be
// called with p.mu held.
func regionLatchStaleIdx(p *Pool, items []Item, cand []int, latchedCount int) bool {
	return latchedCount*2 < largestRegionCountIdx(p, items, cand)
}

func (p *Pool) resetRegionTally() map[string]int {
	tally := p.regionTally
	if tally == nil {
		tally = make(map[string]int, 4)
		p.regionTally = tally
		return tally
	}
	for k := range tally {
		delete(tally, k)
	}
	return tally
}

// largestRegionCountIdx returns how many candidates sit in the biggest region.
func largestRegionCountIdx(p *Pool, items []Item, cand []int) int {
	counts := p.resetRegionTally()
	for _, idx := range cand {
		counts[itemRegion(items[idx])]++
	}
	best := 0
	for _, count := range counts {
		if count > best {
			best = count
		}
	}
	return best
}

// largestRegionIdx returns the region with the most candidates, breaking ties
// by name so the choice is stable across restarts rather than map-order random.
func largestRegionIdx(p *Pool, items []Item, cand []int) string {
	counts := p.resetRegionTally()
	for _, idx := range cand {
		counts[itemRegion(items[idx])]++
	}
	best := ""
	bestCount := 0
	for region, count := range counts {
		if count > bestCount || (count == bestCount && (best == "" || region < best)) {
			best = region
			bestCount = count
		}
	}
	return best
}

func countRegionIdx(items []Item, cand []int, region string) int {
	n := 0
	for _, idx := range cand {
		if itemRegion(items[idx]) == region {
			n++
		}
	}
	return n
}

// filterRegionIdx narrows candidate indices to one region in place.
func filterRegionIdx(items []Item, cand []int, region string) []int {
	n := 0
	for _, idx := range cand {
		if itemRegion(items[idx]) == region {
			cand[n] = idx
			n++
		}
	}
	return cand[:n]
}

// itemSaturated reports whether the account already serves its configured
// concurrency limit. InFlight is owned by Acquire/Release on the request
// path; PickRoute uses this to skip accounts already at capacity.
func itemSaturated(item Item) bool {
	if item.MaxInFlight <= 0 {
		return false
	}
	return item.InFlight >= item.MaxInFlight
}

// itemModelDown applies the per-model cooldown: one model hitting a limit
// must not take the whole account offline for other models.
// routeAccountAvailable treats a known-free model as usable through an
// account-wide quota cooldown. The quota clock proves the paid balance is
// exhausted, not that a zero-priced model is unavailable. Gateway, auth, and
// every other account-wide failure still block the free route.
func routeAccountAvailable(item Item, q RouteQuery, now time.Time) bool {
	if !itemDown(item, now) {
		return true
	}
	if !routeServesFreeModel(item, q, now) {
		return false
	}
	return accountQuotaOnlyCooldown(item, now)
}

func routeServesFreeModel(item Item, q RouteQuery, now time.Time) bool {
	model := effectiveModel(item, q)
	if itemServesFreeModel(item, model) {
		return true
	}
	if !isAutoModelName(model) || !item.ModelsRestricted {
		return false
	}
	if item.routedAutoModel != "" && restrictedAutoCandidateFree(item, item.routedAutoModel) {
		return true
	}
	return restrictedAutoFreeModelForQuotaBlock(item, q, now) != ""
}

func accountQuotaOnlyCooldown(item Item, now time.Time) bool {
	if !itemDown(item, now) {
		return false
	}
	if !item.GatewayDownUntil.IsZero() && now.Before(item.GatewayDownUntil) {
		return false
	}
	if !item.UpstreamDownUntil.IsZero() && now.Before(item.UpstreamDownUntil) {
		kind := item.UpstreamKind
		if kind == "" {
			kind = item.LastKind
		}
		return kind == KindQuota
	}
	// Legacy snapshots predate the split clocks.
	return item.UpstreamDownUntil.IsZero() && item.GatewayDownUntil.IsZero() && item.LastKind == KindQuota
}
func itemModelDown(item Item, q RouteQuery, now time.Time) bool {
	// Empty cooldown map is the common case; checking it before resolving the
	// model skips the normalization/allocations PickRoute would pay per candidate.
	// With no per-model deadlines both the auto and concrete branches below
	// would return false, so the early exit is equivalent.
	if len(item.ModelDownUntil) == 0 {
		return false
	}
	if isAutoModelName(effectiveModel(item, q)) && item.ModelsRestricted {
		candidates := restrictedAutoModelCandidates(item, true)
		if len(candidates) == 0 {
			return false
		}
		for _, candidate := range candidates {
			until := item.ModelDownUntil[cooldownModelKey(candidate)]
			if until.IsZero() || !now.Before(until) {
				return false
			}
		}
		return true
	}
	model := cooldownModel(item, effectiveModel(item, q))
	if model == "" {
		return false
	}
	until, ok := item.ModelDownUntil[model]
	return ok && now.Before(until)
}

func cooldownModel(item Item, publicModel string) string {
	return cooldownModelKey(AccountModelID(item, publicModel))
}

// modelScopedCooldown reports whether a failure kind belongs to the requested
// model. Auth, quota, and hot-context readiness are account-level: another
// model cannot succeed with the same bad credential, exhausted balance, or
// missing worker context, so those keep the account-wide cooldown. Every other
// failure that names a model is scoped to it, so one broken or rate-limited
// model cannot park the account for the models that still work.
func modelScopedCooldown(kind string) bool {
	switch kind {
	case KindAuth, KindQuota, KindNotReady:
		return false
	}
	return true
}

// resumeAt is the moment an item becomes usable again for this route,
// considering account/model cooldowns and the daily availability window.
func resumeAt(item Item, q RouteQuery, now time.Time) time.Time {
	next := item.DownUntil
	publicModel := effectiveModel(item, q)
	if routeServesFreeModel(item, q, now) && accountQuotaOnlyCooldown(item, now) {
		// The account-level quota clock does not block a confirmed zero-price
		// route. Keep model and availability-schedule clocks below intact.
		next = time.Time{}
	}
	if isAutoModelName(publicModel) && item.ModelsRestricted {
		if modelUntil, allDown := restrictedAutoModelCooldownUntil(item, now); allDown &&
			(next.IsZero() || modelUntil.After(next)) {
			next = modelUntil
		}
	} else {
		model := cooldownModel(item, publicModel)
		if model != "" {
			if until, ok := item.ModelDownUntil[model]; ok && (next.IsZero() || until.After(next)) {
				next = until
			}
		}
	}
	if sched := accounts.ScheduleNextOpen(itemSchedule(item), now); !sched.IsZero() {
		if next.IsZero() || sched.After(next) {
			next = sched
		}
	}
	return next
}

func restrictedAutoModelCooldownUntil(item Item, now time.Time) (time.Time, bool) {
	candidates := restrictedAutoModelCandidates(item, true)
	if len(candidates) == 0 {
		return time.Time{}, false
	}
	var earliest time.Time
	for _, candidate := range candidates {
		until := item.ModelDownUntil[cooldownModelKey(candidate)]
		if until.IsZero() || !now.Before(until) {
			return time.Time{}, false
		}
		if earliest.IsZero() || until.Before(earliest) {
			earliest = until
		}
	}
	return earliest, !earliest.IsZero()
}

func itemSchedule(item Item) accounts.AvailabilitySchedule {
	return accounts.AvailabilitySchedule{
		Start: item.AvailableStart, End: item.AvailableEnd,
		Timezone: item.AvailableTimezone, Days: item.AvailableDays,
	}
}

func itemScheduleOpen(item Item, now time.Time) bool {
	return accounts.ScheduleAvailableAt(itemSchedule(item), now)
}

// RetryAfter reports how long the selected item remains unavailable for a route.
// PickRoute may return a cooling item as a retry hint; callers must check this
// value before dispatching the request.
func (p *Pool) RetryAfter(item Item, publicModel string, resolver ...func(Item) string) time.Duration {
	if p == nil {
		return 0
	}
	q := RouteQuery{PublicModel: publicModel}
	if len(resolver) > 0 && resolver[0] != nil {
		q.ModelResolver = resolver[0]
	}
	until := resumeAt(item, q, time.Now())
	if until.IsZero() {
		return 0
	}
	remaining := time.Until(until)
	if remaining <= 0 {
		return 0
	}
	return remaining
}

func (p *Pool) MarkDown(id string, d time.Duration, err string) {
	// Intentional account-wide park (tests / operator helpers). KindUnavailable
	// is model-scoped and would no-op without a Model; not_ready is account-wide.
	p.MarkClassified(id, Classified{Kind: KindNotReady, Cooldown: d, Message: err})
}

// MarkClassifiedDecision applies the executor reliability decision as the sole
// cooldown authority. It deliberately shares the write path with
// MarkClassified after narrowing the cooldown inputs to the decision scope,
// duration, and exact account/model/member identity.
func (p *Pool) MarkClassifiedDecision(id string, c Classified, decision ReliabilityDecision) {
	if p == nil || id == "" {
		return
	}
	if !decision.Cool || decision.Scope == CoolScopeNone || decision.Duration <= 0 {
		// Exact diagnosis only: clear any cooldown hint so the shared writer
		// cannot invent a clock the decision did not authorize.
		c.Cooldown = 0
		c.RetryAfter = 0
	} else {
		c.Cooldown = decision.Duration
		if decision.Wait > 0 {
			c.RetryAfter = decision.Wait
		}
		if decision.Scope == CoolScopeAccount {
			c.Model = ""
		} else if decision.Scope == CoolScopeModel {
			c.Model = firstNonEmpty(decision.Model, c.Model)
		}
		if decision.AccountID != "" {
			id = decision.AccountID
		}
	}
	p.MarkClassified(id, c)
}
func (p *Pool) MarkClassified(id string, c Classified) {
	if p == nil || id == "" || c.Kind == KindModelNotAvailable || c.Kind == KindCanceled {
		return
	}
	var changed *Item
	p.mu.Lock()
	for i := p.indexLocked(id); i >= 0; i = -1 {
		p.items[i].LastError = c.Message
		// Backoff climbs only on a repeat of the same kind. The previous
		// kind must be captured BEFORE overwriting it, and the comparison
		// must be scoped per model: rate_limit on model-A followed by auth
		// on model-B must not make a later auth on model-A look like a
		// repeat. Account-wide LastKind covers account-scoped failures.
		//
		// Auth, quota, and worker readiness stay account-wide; every other
		// failure that names a model is scoped to that model. A 5xx or timeout
		// on one model must not park the account for the models that still
		// work. Adaptive samples use the same scope so a flaky model does not
		// demote siblings on the same personal account.
		model := cooldownModelKey(c.Model)
		accountWide := !modelScopedCooldown(c.Kind)
		if accountWide {
			model = ""
		}
		// Model-scoped kinds (rate_limit / 5xx / timeout / …) without a model
		// name must not invent an account-wide park. Decide/coolScopeFor already
		// treat that as CoolScopeNone; MarkClassified must match so only auth,
		// quota, and not_ready can take the whole account offline.
		//
		// A rejected request body is the caller's fault, so it writes no clock
		// of either scope even when a caller attaches a cooldown hint: the
		// account and the model both stay healthy for the next request.
		skipCooldownClock := (!accountWide && model == "") || c.Kind == KindInvalidRequest
		// Invalid client requests must not demote seats in adaptive routing;
		// ObserveStreamFailure already skips them — keep MarkClassified aligned.
		if !skipCooldownClock {
			p.recordAdaptiveFailureLocked(id, model)
		}
		var prevKind string
		source := normalizeCooldownSource(c.Source)
		if model != "" {
			if p.items[i].ModelLastKind != nil {
				prevKind = p.items[i].ModelLastKind[model]
			}
		} else if !skipCooldownClock {
			if source == CooldownSourceGateway {
				prevKind = p.items[i].GatewayKind
			} else {
				prevKind = p.items[i].UpstreamKind
			}
		}
		if prevKind == "" && !skipCooldownClock {
			// Items built by older paths / tests only carried LastKind.
			prevKind = p.items[i].LastKind
		}
		if c.Kind != KindInvalidRequest && !skipCooldownClock {
			if model != "" {
				// Copy-on-write: ModelLastKind is a shared immutable snapshot.
				p.items[i].ModelLastKind = cowStringMap(p.items[i].ModelLastKind)
				p.items[i].ModelLastKind[model] = c.Kind
			} else {
				p.items[i].LastKind = c.Kind
			}
		}
		if c.Cooldown > 0 && !skipCooldownClock && !(p.items[i].NoCooldown && poolModeSkipsCooldown(c.Kind)) {
			scope := CoolScopeAccount
			if model != "" {
				scope = CoolScopeModel
			}
			// Soft-open fuse: capacity noise (rate_limit / short 5xx) must not
			// park the account/model on the first blip. Auth/quota still open
			// immediately (allowed fails = 0).
			if !p.circuitShouldOpen(id, model, scope, c.Kind, c.Hard) {
				p.stateCounter++
				p.items[i].StateVersion = p.stateCounter
				snapshot := p.items[i].cloneObserver()
				changed = &snapshot
				break
			}
			// Repeated failures of the same kind back off exponentially so a
			// persistently broken account stops consuming attempts at a fixed
			// interval. A new failure kind starts the ladder over. Backoff is
			// tracked per model when the cooldown is model-scoped, so one
			// model's repeat failures don't inflate another model's ladder.
			level := 0
			if prevKind == c.Kind && c.Kind != KindInvalidRequest {
				if model != "" {
					// Copy-on-write: ModelBackoff is a shared immutable snapshot.
					p.items[i].ModelBackoff = cowIntMap(p.items[i].ModelBackoff)
					if p.items[i].ModelBackoff[model] < backoffMaxLevel {
						p.items[i].ModelBackoff[model]++
					}
					level = p.items[i].ModelBackoff[model]
				} else {
					if p.items[i].BackoffLevel < backoffMaxLevel {
						p.items[i].BackoffLevel++
					}
					level = p.items[i].BackoffLevel
				}
			} else {
				// New kind: reset that ladder so it starts over.
				if model != "" {
					p.items[i].ModelBackoff = cowIntMap(p.items[i].ModelBackoff)
					p.items[i].ModelBackoff[model] = 0
				} else {
					p.items[i].BackoffLevel = 0
				}
			}
			cooldown := c.Cooldown
			if level > 1 && !c.Hard {
				cooldown, _ = nextBackoffCooldown(c.Cooldown, level-1)
				// Jitter only on escalated repeats so shared outages do not
				// wake every account together. First cool of a kind stays
				// exact (quota-to-midnight, Retry-After, tests).
				cooldown = applyCooldownJitter(cooldown)
			}
			until := time.Now().Add(cooldown)
			if model != "" {
				// Scope to one model: a 5xx or rate limit on glm-5.3 must not
				// take the account offline for deepseek-v4-flash.
				setModelCooldownSource(&p.items[i], model, source, until)
			} else {
				setAccountCooldownSource(&p.items[i], source, until)
				if source == CooldownSourceUpstream && c.Kind == KindQuota {
					p.quotaCooldownCounter++
					p.items[i].QuotaCooldownGeneration = p.quotaCooldownCounter
				}
				if source == CooldownSourceGateway {
					p.items[i].GatewayKind = c.Kind
				} else {
					p.items[i].UpstreamKind = c.Kind
				}
			}
			p.clearCircuitCounter(id, model, scope)
		}
		// Stamp a monotonic version under the lock so the persistence
		// drainer can discard a stale snapshot that arrives after a newer
		// one for the same account (the observer runs after p.mu is
		// released, so observer-arrival order is not production order).
		p.stateCounter++
		p.items[i].StateVersion = p.stateCounter
		// cloneObserver keeps cooldown maps for the persistence drainer and
		// drops Catalog/Models/Quota so dirty-set entries do not pin them.
		snapshot := p.items[i].cloneObserver()
		changed = &snapshot
	}
	observer := p.observer
	p.mu.Unlock()
	if changed != nil && observer != nil {
		observer(*changed)
	}
}

// ClearAccountQuotaCooldown drops an account-wide upstream quota cooldown
// without touching the gateway clock or model-scoped capacity 429s. Used when
// a later quota probe shows remaining usage, so the account can route again
// before the quota deadline expires even if a local gateway timeout or
// not-ready gate is also cooling the account.
func (p *Pool) ClearAccountQuotaCooldown(id string) {
	p.clearAccountQuotaCooldown(id, nil)
}

// AccountQuotaCooldownGeneration returns the generation of upstream account
// quota cooldown writes observed for one account.
func (p *Pool) AccountQuotaCooldownGeneration(id string) uint64 {
	if p == nil || id == "" {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := p.indexLocked(id); i >= 0 {
		return p.items[i].QuotaCooldownGeneration
	}
	return 0
}

// ClearAccountQuotaCooldownIfGeneration clears quota cooldown only when no
// newer upstream quota failure was recorded after the caller's probe began.
func (p *Pool) ClearAccountQuotaCooldownIfGeneration(id string, generation uint64) bool {
	return p.clearAccountQuotaCooldown(id, &generation)
}

func (p *Pool) clearAccountQuotaCooldown(id string, expectedGeneration *uint64) bool {
	if p == nil || id == "" {
		return false
	}
	var changed *Item
	p.mu.Lock()
	for i := range p.items {
		it := &p.items[i]
		if it.ID != id {
			continue
		}
		if expectedGeneration != nil && it.QuotaCooldownGeneration != *expectedGeneration {
			p.mu.Unlock()
			return false
		}
		if it.UpstreamDownUntil.IsZero() && it.GatewayDownUntil.IsZero() && it.DownUntil.IsZero() {
			p.mu.Unlock()
			return false
		}
		// Legacy single-clock items never populated the split clocks; treat
		// their DownUntil as the upstream clock so a quota probe recovery
		// still clears it.
		if it.UpstreamDownUntil.IsZero() && it.GatewayDownUntil.IsZero() && !it.DownUntil.IsZero() {
			it.UpstreamDownUntil = it.DownUntil
			it.UpstreamKind = it.LastKind
		}
		if it.UpstreamDownUntil.IsZero() {
			// Only the gateway clock is active; nothing for a quota probe to clear.
			p.mu.Unlock()
			return false
		}
		kind := it.UpstreamKind
		if kind == "" {
			kind = it.LastKind
		}
		if kind != "" && kind != KindQuota {
			p.mu.Unlock()
			return false
		}
		it.UpstreamDownUntil = time.Time{}
		it.UpstreamKind = ""
		syncAccountDownUntil(it)
		gatewayActive := !it.GatewayDownUntil.IsZero() && time.Now().Before(it.GatewayDownUntil)
		if gatewayActive {
			// The active gateway clock owns the account error state now.
			if it.LastKind == KindQuota || it.LastKind == "" {
				it.LastKind = it.GatewayKind
			}
		} else {
			it.LastError = ""
			it.LastKind = ""
			it.BackoffLevel = 0
		}
		p.stateCounter++
		it.StateVersion = p.stateCounter
		snapshot := it.cloneObserver()
		changed = &snapshot
		break
	}
	observer := p.observer
	p.mu.Unlock()
	if changed != nil && observer != nil {
		observer(*changed)
	}
	return changed != nil
}

// ClearAccountAuthCooldown drops only an account-wide upstream auth cooldown.
// A successful authenticated check-in proves the credential works; it does not
// prove that a quota, rate-limit, or model-specific failure has recovered.
func (p *Pool) ClearAccountAuthCooldown(id string) {
	if p == nil || id == "" {
		return
	}
	var changed *Item
	p.mu.Lock()
	for i := range p.items {
		it := &p.items[i]
		if it.ID != id {
			continue
		}
		if it.UpstreamDownUntil.IsZero() && !it.DownUntil.IsZero() {
			it.UpstreamDownUntil = it.DownUntil
			it.UpstreamKind = it.LastKind
		}
		kind := it.UpstreamKind
		if kind == "" {
			kind = it.LastKind
		}
		if it.UpstreamDownUntil.IsZero() || kind != KindAuth {
			p.mu.Unlock()
			return
		}
		it.UpstreamDownUntil = time.Time{}
		it.UpstreamKind = ""
		syncAccountDownUntil(it)
		gatewayActive := !it.GatewayDownUntil.IsZero() && time.Now().Before(it.GatewayDownUntil)
		if gatewayActive {
			if it.LastKind == KindAuth || it.LastKind == "" {
				it.LastKind = it.GatewayKind
			}
		} else {
			it.LastError = ""
			it.LastKind = ""
			it.BackoffLevel = 0
		}
		p.stateCounter++
		it.StateVersion = p.stateCounter
		snapshot := it.cloneObserver()
		changed = &snapshot
		break
	}
	observer := p.observer
	p.mu.Unlock()
	if changed != nil && observer != nil {
		observer(*changed)
	}
}

// ClearCooldown is the operator-driven reset behind the console button. With
// an empty model it drops the account-wide cooldown and every model-scoped
// one, together with the backoff ladders and last-failure state. With a model
// it drops only that model's cooldown and ladder, and clears the account-level
// failure state once no cooldown of any scope remains.
//
// Unlike MarkOK it does not call rememberProvenModel: clearing by hand is not
// evidence that the model works. It reports whether the account exists.
func (p *Pool) ClearCooldown(id, model string) bool {
	if p == nil || id == "" {
		return false
	}
	var changed *Item
	p.mu.Lock()
	for i := p.indexLocked(id); i >= 0; i = -1 {
		if scoped := cooldownModelKey(model); scoped != "" {
			clearModelCooldown(&p.items[i], scoped)
			if p.items[i].ModelBackoff != nil {
				p.items[i].ModelBackoff = cowIntMap(p.items[i].ModelBackoff)
				delete(p.items[i].ModelBackoff, scoped)
				if len(p.items[i].ModelBackoff) == 0 {
					p.items[i].ModelBackoff = nil
				}
			}
			if p.items[i].ModelLastKind != nil {
				p.items[i].ModelLastKind = cowStringMap(p.items[i].ModelLastKind)
				delete(p.items[i].ModelLastKind, scoped)
				if len(p.items[i].ModelLastKind) == 0 {
					p.items[i].ModelLastKind = nil
				}
			}
			if !time.Now().Before(p.items[i].DownUntil) && !hasActiveModelCooldown(p.items[i].ModelDownUntil) {
				p.items[i].LastError = ""
				p.items[i].LastKind = ""
				p.items[i].BackoffLevel = 0
			}
		} else {
			p.items[i].UpstreamDownUntil = time.Time{}
			p.items[i].GatewayDownUntil = time.Time{}
			p.items[i].UpstreamKind = ""
			p.items[i].GatewayKind = ""
			p.items[i].DownUntil = time.Time{}
			p.items[i].LastError = ""
			p.items[i].LastKind = ""
			p.items[i].BackoffLevel = 0
			p.items[i].ModelDownUntil = nil
			p.items[i].ModelUpstreamDownUntil = nil
			p.items[i].ModelGatewayDownUntil = nil
			p.items[i].ModelBackoff = nil
			p.items[i].ModelLastKind = nil
		}
		log.Printf("pool cooldown cleared by operator account=%s model=%s", id, model)
		p.stateCounter++
		p.items[i].StateVersion = p.stateCounter
		snapshot := p.items[i].cloneObserver()
		changed = &snapshot
	}
	observer := p.observer
	p.mu.Unlock()
	if changed == nil {
		return false
	}
	if observer != nil {
		observer(*changed)
	}
	return true
}

// hasActiveModelCooldown reports whether any model-scoped cooldown is still in
// the future. Expired entries linger in the map until the next write, so a bare
// length check would overcount.
func hasActiveModelCooldown(cooldowns map[string]time.Time) bool {
	now := time.Now()
	for _, until := range cooldowns {
		if now.Before(until) {
			return true
		}
	}
	return false
}

// MarkOK records a success. When model is non-empty, only that model's
// cooldown and backoff ladder are cleared: a success on model-B must not
// un-cool a still-rate-limited model-A, and a streaming 200 (headers only)
// must not discard a mid-stream failure recorded for another model. When
// model is empty the account is treated as fully healthy: account-wide
// cooldown, backoff, and all model-scoped state are cleared.
func (p *Pool) MarkOK(id, model string) {
	if p == nil || id == "" {
		return
	}
	var changed *Item
	p.mu.Lock()
	for i := p.indexLocked(id); i >= 0; i = -1 {
		stateChanged := false
		p.recordAdaptiveSuccessLocked(id, model, 0)
		scoped := cooldownModelKey(model)
		if scoped != "" {
			p.clearCircuitCounter(id, scoped, CoolScopeModel)
			// Model-scoped success: clear only this model's
			// cooldown/backoff/last-kind.
			wasCooling := false
			if until, ok := p.items[i].ModelDownUntil[scoped]; ok {
				stateChanged = true
				wasCooling = time.Now().Before(until)
			}
			if p.items[i].ModelUpstreamDownUntil != nil || p.items[i].ModelGatewayDownUntil != nil {
				if _, ok := p.items[i].ModelUpstreamDownUntil[scoped]; ok {
					stateChanged = true
				}
				if _, ok := p.items[i].ModelGatewayDownUntil[scoped]; ok {
					stateChanged = true
				}
			}
			clearModelCooldown(&p.items[i], scoped)
			if _, ok := p.items[i].ModelBackoff[scoped]; ok {
				stateChanged = true
			}
			if p.items[i].ModelBackoff != nil {
				p.items[i].ModelBackoff = cowIntMap(p.items[i].ModelBackoff)
				delete(p.items[i].ModelBackoff, scoped)
				if len(p.items[i].ModelBackoff) == 0 {
					p.items[i].ModelBackoff = nil
				}
			}
			if _, ok := p.items[i].ModelLastKind[scoped]; ok {
				stateChanged = true
			}
			if p.items[i].ModelLastKind != nil {
				p.items[i].ModelLastKind = cowStringMap(p.items[i].ModelLastKind)
				delete(p.items[i].ModelLastKind, scoped)
				if len(p.items[i].ModelLastKind) == 0 {
					p.items[i].ModelLastKind = nil
				}
			}
			// Only declare the account fully healthy when no cooldown of
			// any scope remains; otherwise keep the in-flight failure state.
			if wasCooling {
				log.Printf("pool cooldown cleared account=%s model=%s", id, scoped)
			}
			if p.items[i].DownUntil.IsZero() && len(p.items[i].ModelDownUntil) == 0 {
				if p.items[i].LastError != "" || p.items[i].LastKind != "" || p.items[i].BackoffLevel != 0 {
					stateChanged = true
				}
				p.items[i].LastError = ""
				p.items[i].LastKind = ""
				p.items[i].BackoffLevel = 0
			}
			rememberProvenModel(&p.items[i], model)
		} else {
			// Account-wide success: the account proved it can serve traffic.
			stateChanged = !p.items[i].DownUntil.IsZero() || p.items[i].LastError != "" ||
				p.items[i].LastKind != "" || p.items[i].BackoffLevel != 0 ||
				len(p.items[i].ModelDownUntil) > 0
			p.clearCircuitCountersForAccount(id)
			p.items[i].UpstreamDownUntil = time.Time{}
			p.items[i].GatewayDownUntil = time.Time{}
			p.items[i].UpstreamKind = ""
			p.items[i].GatewayKind = ""
			p.items[i].DownUntil = time.Time{}
			p.items[i].LastError = ""
			p.items[i].LastKind = ""
			p.items[i].BackoffLevel = 0
			p.items[i].ModelDownUntil = nil
			p.items[i].ModelUpstreamDownUntil = nil
			p.items[i].ModelGatewayDownUntil = nil
			p.items[i].ModelBackoff = nil
			p.items[i].ModelLastKind = nil
		}
		// A plain success on an already-healthy account is the common case on
		// the hot path. Bumping StateVersion there would enqueue a persistence
		// snapshot, and the drainer writes RecordPoolState + SaveCooldowns to
		// SQLite for a state that did not change. ProvenModels is memory-only,
		// so it alone is not a reason to persist.
		if stateChanged {
			p.stateCounter++
			p.items[i].StateVersion = p.stateCounter
			snapshot := p.items[i].cloneObserver()
			changed = &snapshot
		}
	}
	observer := p.observer
	p.mu.Unlock()
	if changed != nil && observer != nil {
		observer(*changed)
	}
}

// SetModelRouting updates the enabled-model allowlist on a live item.
func (p *Pool) SetModelRouting(id string, enabled []string, restricted bool) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.indexLocked(id)
	if i < 0 {
		return
	}
	if len(enabled) == 0 {
		p.items[i].EnabledModels = nil
	} else {
		p.items[i].EnabledModels = append([]string(nil), enabled...)
	}
	p.items[i].ModelsRestricted = restricted
	// The allowlist filters the public display projection (AccountModelAllow),
	// so memoized projections keyed by CatalogGeneration must miss.
	p.catalogGeneration.Add(1)
}

// poolModeSkipsCooldown reports whether a failure kind is transient enough
// that a pool-mode account stays in rotation. Auth failures are excluded: a
// revoked credential fails every request, so it still cools down.
func poolModeSkipsCooldown(kind string) bool {
	switch kind {
	case KindRateLimit, KindUnavailable, KindNotReady, KindQuota:
		return true
	}
	return false
}

// SetNoCooldown toggles pool mode on a live item. Enabling it also clears any
// cooldown already recorded, so the account returns to rotation immediately.
func (p *Pool) SetNoCooldown(id string, noCooldown bool) {
	if p == nil || id == "" {
		return
	}
	found := false
	p.mu.Lock()
	if i := p.indexLocked(id); i >= 0 {
		p.items[i].NoCooldown = noCooldown
		found = true
	}
	p.mu.Unlock()
	if found && noCooldown {
		p.ClearCooldown(id, "")
	}
}

// SetAvailableWindow updates the availability schedule on a live item.
func (p *Pool) SetAvailableWindow(id string, schedule accounts.AvailabilitySchedule) {
	if p == nil || id == "" {
		return
	}
	normalized, err := accounts.NormalizeAvailabilitySchedule(schedule)
	if err != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := p.indexLocked(id); i >= 0 {
		p.items[i].AvailableStart = normalized.Start
		p.items[i].AvailableEnd = normalized.End
		p.items[i].AvailableTimezone = normalized.Timezone
		p.items[i].AvailableDays = normalized.Days
	}
}

// MergeHealth updates readiness/hotness/restarts/lastError/runtime_state from
// a probe. It does not touch InFlight: probe snapshots are stale within
// seconds and race Acquire/Release on the request path. The executor is the
// source of truth for in-flight concurrency. inFlight is accepted for call
// compatibility and ignored.
func (p *Pool) MergeHealth(id string, ready, hot bool, inFlight, restarts int, lastError string) {
	_ = inFlight
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.indexLocked(id)
	if i < 0 {
		return
	}
	// A crashed daemon sits in dead with a restart deadline. Overview
	// refresh probes the stale URL and would otherwise wipe the
	// countdown into auth_failed before recoverAccount can spawn again.
	if p.items[i].RuntimeState == "dead" && !ready && !hot {
		if lastError != "" {
			p.items[i].LastError = lastError
		}
		return
	}
	r, h := ready, hot
	p.items[i].Ready = &r
	p.items[i].Hot = &h
	p.items[i].Restarts = restarts
	p.items[i].LastError = lastError
	p.items[i].NextRestartAt = time.Time{}
	p.items[i].RestartBackoffLevel = 0
	if ready || hot {
		p.items[i].RuntimeState = "ready"
	} else if lastError != "" {
		p.items[i].RuntimeState = "auth_failed"
	} else {
		p.items[i].RuntimeState = "starting"
	}
	if lastError == "" {
		p.items[i].LastKind = ""
	}
	p.notifyStateChangedLocked()
}

// Acquire reserves one in-flight slot for the account. Returns false when the
// id is unknown or MaxInFlight > 0 and the account is already at capacity.
func (p *Pool) Acquire(id string) bool {
	if p == nil || id == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.indexLocked(id)
	if i < 0 {
		return false
	}
	if p.items[i].MaxInFlight > 0 && p.items[i].InFlight >= p.items[i].MaxInFlight {
		return false
	}
	if p.items[i].InFlight == 0 {
		p.items[i].InFlightSince = time.Now()
	}
	p.items[i].InFlight++
	return true
}

// Release frees one in-flight slot. Unknown ids are a no-op; the counter
// never goes below zero.
func (p *Pool) Release(id string) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.indexLocked(id)
	if i < 0 {
		return
	}
	if p.items[i].InFlight > 0 {
		p.items[i].InFlight--
		if p.items[i].InFlight == 0 {
			p.items[i].InFlightSince = time.Time{}
		}
	}
	p.notifyStateChangedLocked()
}

func (p *Pool) SetRuntimeState(id, state string, nextRestartAt time.Time, backoffLevel int, lastError string) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.indexLocked(id)
	if i < 0 {
		return
	}
	p.items[i].RuntimeState = strings.TrimSpace(state)
	p.items[i].NextRestartAt = nextRestartAt
	p.items[i].RestartBackoffLevel = backoffLevel
	if p.items[i].RuntimeState == "ready" || p.items[i].RuntimeState == "hot" {
		ready := true
		p.items[i].Ready = &ready
	} else {
		ready, hot := false, false
		p.items[i].Ready = &ready
		p.items[i].Hot = &hot
	}
	if lastError != "" {
		p.items[i].LastError = lastError
	} else if p.items[i].RuntimeState == "ready" || p.items[i].RuntimeState == "hot" {
		p.items[i].LastError = ""
		p.items[i].LastKind = ""
	}
}

func (p *Pool) MergeModels(id string, models []string) {
	p.MergeModelsWithPricing(id, models, nil)
}

// CatalogGeneration is the process-local L0 generation. Display projections
// memoize against it so a successful MergeCatalog or ExpireCatalogs is visible
// on the next read without a wall-clock TTL.
func (p *Pool) CatalogGeneration() uint64 {
	if p == nil {
		return 0
	}
	return p.catalogGeneration.Load()
}

// MergeNativeModels replaces the account's provider-native key map with the
// mapping from a successful catalog refresh. Qoder reuses gateway keys across
// releases (qmodel_preview -> qmodel_38max), so entries absent from the fresh
// catalog are dropped rather than kept. A nil/empty map clears the mapping
// ("every model keeps its public spelling"). Callers must only pass the
// result of a successful refresh.
func (p *Pool) MergeNativeModels(id string, nativeModels map[string]string) {
	if p == nil || id == "" {
		return
	}
	copied := make(map[string]string, len(nativeModels))
	for public, native := range nativeModels {
		key := CanonicalModelID(public)
		value := strings.TrimSpace(native)
		if key == "" || key == "auto" || value == "" || key == CanonicalModelID(value) {
			continue
		}
		copied[key] = value
	}
	if len(copied) == 0 {
		copied = nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := p.indexLocked(id); i >= 0 {
		p.items[i].NativeModels = copied
	}
}

// MergeCatalog writes the rich L0 upstream snapshot and derives Models /
// FreeModels / ModelsAt. clientVersion and versionChannel stamp the catalog
// identity used for the fetch (empty when the provider has no versionfeed).
func (p *Pool) MergeCatalog(id string, models []providers.ModelInfo, clientVersion, versionChannel string) {
	if p == nil || id == "" {
		return
	}
	copied := make([]providers.ModelInfo, 0, len(models))
	ids := make([]string, 0, len(models)*3)
	free := make([]string, 0, len(models))
	seen := map[string]struct{}{}
	freeSeen := map[string]struct{}{}
	for _, model := range models {
		public := strings.TrimSpace(model.PublicModel)
		native := strings.TrimSpace(model.NativeModel)
		display := strings.TrimSpace(model.DisplayName)
		if public == "" {
			public = native
		}
		if native == "" {
			native = public
		}
		canonical := CanonicalModelID(public)
		if canonical == "" {
			continue
		}
		declaresAuto := canonical == "auto"
		model.PublicModel = public
		model.NativeModel = native
		model.DisplayName = display
		copied = append(copied, model)
		for _, spelling := range []string{public, native, display} {
			spelling = strings.TrimSpace(spelling)
			key := CanonicalModelID(spelling)
			if spelling == "" || key == "" || (key == "auto" && !declaresAuto) {
				continue
			}
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			ids = append(ids, spelling)
		}
		if !model.Free {
			continue
		}
		for _, spelling := range []string{public, native, display} {
			spelling = strings.TrimSpace(spelling)
			key := CanonicalModelID(spelling)
			if spelling == "" || key == "" || key == "auto" {
				continue
			}
			if _, ok := freeSeen[key]; ok {
				continue
			}
			freeSeen[key] = struct{}{}
			free = append(free, spelling)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.indexLocked(id)
	if i < 0 {
		return
	}
	p.items[i].Catalog = copied
	p.items[i].CatalogClientVersion = strings.TrimSpace(clientVersion)
	p.items[i].CatalogVersionChannel = strings.TrimSpace(versionChannel)
	p.items[i].Models = ids
	p.items[i].FreeModels = free
	p.items[i].ModelsAt = time.Now()
	p.catalogGeneration.Add(1)
}

// ExpireCatalogs clears ModelsAt for accounts whose CatalogVersionChannel is
// in channels so EnsureModelCatalogs treats them as stale. Bumps generation.
func (p *Pool) ExpireCatalogs(channels ...string) int {
	if p == nil || len(channels) == 0 {
		return 0
	}
	want := map[string]struct{}{}
	for _, ch := range channels {
		ch = strings.ToLower(strings.TrimSpace(ch))
		if ch != "" {
			want[ch] = struct{}{}
		}
	}
	if len(want) == 0 {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for i := range p.items {
		ch := strings.ToLower(strings.TrimSpace(p.items[i].CatalogVersionChannel))
		if _, ok := want[ch]; !ok {
			continue
		}
		p.items[i].ModelsAt = time.Time{}
		n++
	}
	if n > 0 {
		p.catalogGeneration.Add(1)
	}
	return n
}

// MergeModelsWithPricing replaces an account's cached catalog and records which
// of those models the provider prices at zero. A nil free list means the
// provider reported no pricing, which is treated as "nothing known is free"
// rather than "everything is free". Prefer MergeCatalog when rich ModelInfo is
// available; this path builds stub infos for tests and legacy callers.
func (p *Pool) MergeModelsWithPricing(id string, models, freeModels []string) {
	if p == nil || id == "" {
		return
	}
	freeSet := map[string]struct{}{}
	for _, model := range freeModels {
		key := CanonicalModelID(model)
		if key != "" && key != "auto" {
			freeSet[key] = struct{}{}
		}
	}
	infos := make([]providers.ModelInfo, 0, len(models))
	seen := map[string]struct{}{}
	for _, model := range models {
		native := strings.TrimSpace(model)
		canonical := CanonicalModelID(native)
		if canonical == "" || canonical == "auto" || native == "" {
			continue
		}
		if _, ok := seen[canonical]; ok {
			continue
		}
		seen[canonical] = struct{}{}
		info := providers.ModelInfo{PublicModel: native, NativeModel: native}
		if _, ok := freeSet[canonical]; ok {
			info.Free = true
		}
		infos = append(infos, info)
	}
	p.MergeCatalog(id, infos, "", "")
}

// RemoveModel drops one public ID from a cached catalog so a stale snapshot
// cannot keep sending traffic to an account that no longer serves the model.
func (p *Pool) RemoveModel(id, model string) {
	want := routeModel(model)
	if p == nil || id == "" || want == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.indexLocked(id)
	if i < 0 {
		return
	}
	changed := false
	if p.items[i].Models != nil {
		next := make([]string, 0, len(p.items[i].Models))
		for _, existing := range p.items[i].Models {
			if CanonicalModelID(existing) != want {
				next = append(next, existing)
			} else {
				changed = true
			}
		}
		p.items[i].Models = next
	}
	if p.items[i].Catalog != nil {
		// ProjectModels prefers Catalog over Models, so evicting only the
		// routing IDs would leave /v1/models advertising a model that
		// routing now refuses. Filter a fresh slice so clones keep their
		// immutable snapshot.
		nextCatalog := make([]providers.ModelInfo, 0, len(p.items[i].Catalog))
		for _, entry := range p.items[i].Catalog {
			if modelInfoMatches(entry, want) {
				changed = true
				continue
			}
			nextCatalog = append(nextCatalog, entry)
		}
		p.items[i].Catalog = nextCatalog
	}
	if p.items[i].FreeModels != nil {
		nextFree := make([]string, 0, len(p.items[i].FreeModels))
		for _, existing := range p.items[i].FreeModels {
			if CanonicalModelID(existing) != want {
				nextFree = append(nextFree, existing)
			} else {
				changed = true
			}
		}
		p.items[i].FreeModels = nextFree
	}
	if p.items[i].NativeModels != nil {
		// Copy-on-write: NativeModels is a shared immutable snapshot for
		// clone()/PickRoute. In-place delete would mutate older clones.
		nextNative := make(map[string]string, len(p.items[i].NativeModels))
		for public, native := range p.items[i].NativeModels {
			if public != want {
				nextNative[public] = native
			} else {
				changed = true
			}
		}
		if len(nextNative) == 0 {
			p.items[i].NativeModels = nil
		} else {
			p.items[i].NativeModels = nextNative
		}
	}
	if itemHasProvenModel(p.items[i], want) {
		dropProvenModel(&p.items[i], want)
		changed = true
	}
	// Force the manager to refresh this account's catalog on the next
	// request instead of trusting the now-mutated snapshot for the TTL.
	p.items[i].ModelsAt = time.Time{}
	if changed {
		p.catalogGeneration.Add(1)
	}
}

// HoldModel puts one route model on a model-scoped hold without changing the
// account or adaptive health. It is used after an upstream proves the model is
// unavailable despite still appearing in its catalog, preventing catalog
// refresh churn from immediately re-enabling the dead deployment.
func (p *Pool) HoldModel(id, model string, d time.Duration) {
	want := routeModel(model)
	if p == nil || id == "" || want == "" || d <= 0 {
		return
	}
	until := time.Now().Add(d)
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.indexLocked(id)
	if i < 0 {
		return
	}
	setModelCooldownSource(&p.items[i], want, CooldownSourceUpstream, until)
	p.catalogGeneration.Add(1)
}

// modelInfoMatches reports whether a rich catalog entry uses the canonical
// model id as any of the spellings MergeCatalog exposes to routing.
func modelInfoMatches(entry providers.ModelInfo, want string) bool {
	return CanonicalModelID(entry.PublicModel) == want ||
		CanonicalModelID(entry.NativeModel) == want ||
		CanonicalModelID(entry.DisplayName) == want
}

// MergeQuota publishes a new quota pointer for the account. Callers must pass
// a fresh *QuotaSnapshot (or nil); never mutate fields of a snapshot that is
// already live in the pool — PickRoute / clone share that pointer until the
// next MergeQuota.
func (p *Pool) MergeQuota(id string, quota *QuotaSnapshot) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := p.indexLocked(id); i >= 0 {
		p.items[i].Quota = quota
	}
}

func (p *Pool) Snapshot() []map[string]any {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	out := make([]map[string]any, 0, len(p.items))
	for _, item := range p.items {
		ready := !itemDown(item, now) && itemScheduleOpen(item, now)
		if item.Ready != nil {
			ready = *item.Ready && ready
		}
		hot := false
		if item.Hot != nil {
			hot = *item.Hot
		}
		modelCooldowns := map[string]string{}
		for model, until := range item.ModelDownUntil {
			if now.Before(until) {
				modelCooldowns[model] = until.UTC().Format(time.RFC3339)
			}
		}
		out = append(out, map[string]any{
			"id":                    item.ID,
			"url":                   item.URL,
			"provider":              item.Provider,
			"region":                item.Region,
			"runtime":               item.Runtime,
			"ready":                 ready,
			"hot":                   hot,
			"in_flight":             item.InFlight,
			"in_flight_since":       pastTime(item.InFlightSince),
			"restarts":              item.Restarts,
			"runtime_state":         item.RuntimeState,
			"next_restart_at":       nullableTime(item.NextRestartAt, now),
			"restart_backoff_level": item.RestartBackoffLevel,
			"kind":                  item.LastKind,
			"down_until":            nullableTime(item.DownUntil, now),
			"model_cooldowns":       modelCooldowns,
			"last_error":            item.LastError,
		})
	}
	return out
}

func itemDown(item Item, now time.Time) bool {
	return !item.DownUntil.IsZero() && now.Before(item.DownUntil)
}

func normalizeCooldownSource(source string) string {
	return accounts.NormalizeCooldownSource(source)
}

func laterTime(a, b time.Time) time.Time {
	if a.IsZero() {
		return b
	}
	if b.IsZero() || a.After(b) {
		return a
	}
	return b
}

func syncAccountDownUntil(item *Item) {
	if item == nil {
		return
	}
	item.DownUntil = laterTime(item.UpstreamDownUntil, item.GatewayDownUntil)
}

// AccountUpstreamQuotaCooling reports whether the account-wide upstream clock
// is currently a quota cool-down. Items that predate the split clocks (and
// tests that only set DownUntil + LastKind) are still recognized.
func (item Item) AccountUpstreamQuotaCooling(now time.Time) bool {
	until := item.UpstreamDownUntil
	if until.IsZero() && item.GatewayDownUntil.IsZero() {
		until = item.DownUntil
	}
	if until.IsZero() || !now.Before(until) {
		return false
	}
	if item.UpstreamKind != "" {
		return item.UpstreamKind == KindQuota
	}
	return item.LastKind == KindQuota
}

func setAccountCooldownSource(item *Item, source string, until time.Time) {
	if item == nil {
		return
	}
	if source == CooldownSourceGateway {
		item.GatewayDownUntil = until
	} else {
		item.UpstreamDownUntil = until
	}
	syncAccountDownUntil(item)
}

// cowTimeMap / cowIntMap / cowStringMap copy-on-write a shared cooldown map
// before in-place mutation. PickRoute/ByID/Items/clone share these headers
// until MarkClassified / MarkOK / ClearCooldown publish a replacement.
func cowTimeMap(in map[string]time.Time) map[string]time.Time {
	out := make(map[string]time.Time, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cowIntMap(in map[string]int) map[string]int {
	out := make(map[string]int, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cowStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func syncModelDownUntil(item *Item, model string) {
	if item == nil || model == "" {
		return
	}
	var until time.Time
	if item.ModelUpstreamDownUntil != nil {
		until = laterTime(until, item.ModelUpstreamDownUntil[model])
	}
	if item.ModelGatewayDownUntil != nil {
		until = laterTime(until, item.ModelGatewayDownUntil[model])
	}
	if until.IsZero() {
		if item.ModelDownUntil == nil {
			return
		}
		item.ModelDownUntil = cowTimeMap(item.ModelDownUntil)
		delete(item.ModelDownUntil, model)
		if len(item.ModelDownUntil) == 0 {
			item.ModelDownUntil = nil
		}
		return
	}
	item.ModelDownUntil = cowTimeMap(item.ModelDownUntil)
	item.ModelDownUntil[model] = until
}

func setModelCooldownSource(item *Item, model, source string, until time.Time) {
	if item == nil || model == "" {
		return
	}
	if source == CooldownSourceGateway {
		item.ModelGatewayDownUntil = cowTimeMap(item.ModelGatewayDownUntil)
		item.ModelGatewayDownUntil[model] = until
	} else {
		item.ModelUpstreamDownUntil = cowTimeMap(item.ModelUpstreamDownUntil)
		item.ModelUpstreamDownUntil[model] = until
	}
	syncModelDownUntil(item, model)
}

func clearModelCooldown(item *Item, model string) {
	if item == nil || model == "" {
		return
	}
	if item.ModelUpstreamDownUntil != nil {
		item.ModelUpstreamDownUntil = cowTimeMap(item.ModelUpstreamDownUntil)
		delete(item.ModelUpstreamDownUntil, model)
		if len(item.ModelUpstreamDownUntil) == 0 {
			item.ModelUpstreamDownUntil = nil
		}
	}
	if item.ModelGatewayDownUntil != nil {
		item.ModelGatewayDownUntil = cowTimeMap(item.ModelGatewayDownUntil)
		delete(item.ModelGatewayDownUntil, model)
		if len(item.ModelGatewayDownUntil) == 0 {
			item.ModelGatewayDownUntil = nil
		}
	}
	syncModelDownUntil(item, model)
}

// clone returns a copy of item whose shared reference fields stay safe to
// read after the pool lock is released.
//
// Cooldown maps (ModelDownUntil / Upstream / Gateway / Backoff / LastKind)
// are shared immutable snapshots: MarkClassified / MarkOK / ClearCooldown
// copy-on-write before mutating, so PickRoute / ByID / Items / the observer
// skip five map allocations on every route while older snapshots keep a
// consistent view.
//
// ProvenModels is shared the same way: rememberProvenModel / dropProvenModel
// publish a replacement slice. Quota is a shared immutable pointer:
// MergeQuota replaces the pointer wholesale and must not mutate fields of a
// published *QuotaSnapshot in place.
//
// Catalog / Models / FreeModels / EnabledModels / NativeModels are also
// shared immutable snapshots: MergeCatalog, MergeNativeModels, RemoveModel,
// and SetModelRouting replace those maps/slices wholesale under p.mu.
func (item Item) clone() Item {
	return item
}

// cloneObserver is the persistence / account-event snapshot handed to
// PoolObserver after MarkClassified / MarkOK / ClearCooldown. It keeps the
// cooldown clocks and runtime identity the drainer and console bus need, but
// drops Catalog / Models / NativeModels / FreeModels / ProvenModels / Quota /
// EnabledModels so a dirty-set entry does not pin those large shared headers
// until the SQLite write finishes.
func (item Item) cloneObserver() Item {
	out := item
	out.routedAutoModel = ""
	out.routeCreditFloorDefault = 0
	out.routePercentFloorDefault = 0
	out.routeFEFONow = time.Time{}
	out.Catalog = nil
	out.Models = nil
	out.NativeModels = nil
	out.FreeModels = nil
	out.ProvenModels = nil
	out.Quota = nil
	out.EnabledModels = nil
	out.CreditFloor = nil
	out.PercentFloor = nil
	return out
}

// cloneReady is the cheap ReadyItems / aggregation seat-scan snapshot. Cooldown
// maps were already consulted under Pool.mu and seat scorers do not read them,
// so they are cleared. ProvenModels and Quota share the same COW / wholesale
// replacement headers as clone.
func (item Item) cloneReady() Item {
	out := item
	out.ModelDownUntil = nil
	out.ModelUpstreamDownUntil = nil
	out.ModelGatewayDownUntil = nil
	out.ModelBackoff = nil
	out.ModelLastKind = nil
	return out
}

// cloneProbe is the diagnostic RoutableItems snapshot. Route matching already
// ran under Pool.mu; the probe loop only needs identity, worker URL/runtime,
// Models/NativeModels/ProvenModels for sanitizeForItem.
// Catalog/Quota/FreeModels/EnabledModels and cooldown maps are cleared so a
// long probe batch does not pin those headers across upstream round-trips.
// A detached []Item is still required: probes hold each account across HTTP
// I/O after releasing the pool lock, so a live ForEach callback cannot retain
// the entry.
func (item Item) cloneProbe() Item {
	out := item
	out.Catalog = nil
	out.FreeModels = nil
	out.EnabledModels = nil
	out.Quota = nil
	out.CreditFloor = nil
	out.PercentFloor = nil
	out.ModelDownUntil = nil
	out.ModelUpstreamDownUntil = nil
	out.ModelGatewayDownUntil = nil
	out.ModelBackoff = nil
	out.ModelLastKind = nil
	return out
}

func nullableTime(t time.Time, now time.Time) any {
	if t.IsZero() || !now.Before(t) {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}

// pastTime formats a historical timestamp (e.g. InFlightSince). Unlike
// nullableTime it does not require the instant to be in the future.
func pastTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func (p *Pool) Upsert(item Item) {
	if p == nil || item.ID == "" {
		return
	}
	// Route-only auto resolution is a selection snapshot, never source state.
	item.routedAutoModel = ""
	item.routeCreditFloorDefault = 0
	item.routePercentFloorDefault = 0
	item.routeFEFONow = time.Time{}
	item.Provider = NormalizeProviderFamily(item.Provider)
	item.Region = NormalizeRegion(item.Region)
	item.normProvider = item.Provider
	item.normRegion = item.Region
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := p.indexLocked(item.ID); i >= 0 {
		// Carry runtime state forward, but only when the caller did not
		// supply a value. Restoring persisted cooldowns needs to write
		// these fields; the old unconditional copy silently discarded
		// them.
		if item.DownUntil.IsZero() {
			item.DownUntil = p.items[i].DownUntil
		}
		// A runtime re-register/restart builds a fresh Item without cooldown
		// state; carry the split clocks and their owning kinds forward so
		// the merged DownUntil never outlives the clocks that explain it.
		if item.UpstreamDownUntil.IsZero() {
			item.UpstreamDownUntil = p.items[i].UpstreamDownUntil
		}
		if item.GatewayDownUntil.IsZero() {
			item.GatewayDownUntil = p.items[i].GatewayDownUntil
		}
		if item.UpstreamKind == "" {
			item.UpstreamKind = p.items[i].UpstreamKind
		}
		if item.GatewayKind == "" {
			item.GatewayKind = p.items[i].GatewayKind
		}
		if !item.UpstreamDownUntil.IsZero() || !item.GatewayDownUntil.IsZero() {
			syncAccountDownUntil(&item)
		}
		if item.LastError == "" {
			item.LastError = p.items[i].LastError
		}
		if item.LastKind == "" {
			item.LastKind = p.items[i].LastKind
		}
		if item.BackoffLevel == 0 {
			item.BackoffLevel = p.items[i].BackoffLevel
		}
		if len(item.ModelDownUntil) == 0 && len(p.items[i].ModelDownUntil) > 0 {
			item.ModelDownUntil = p.items[i].ModelDownUntil
		}
		if len(item.ModelUpstreamDownUntil) == 0 && len(p.items[i].ModelUpstreamDownUntil) > 0 {
			item.ModelUpstreamDownUntil = p.items[i].ModelUpstreamDownUntil
		}
		if len(item.ModelGatewayDownUntil) == 0 && len(p.items[i].ModelGatewayDownUntil) > 0 {
			item.ModelGatewayDownUntil = p.items[i].ModelGatewayDownUntil
		}
		if len(item.ModelBackoff) == 0 && len(p.items[i].ModelBackoff) > 0 {
			item.ModelBackoff = p.items[i].ModelBackoff
		}
		if len(item.ModelLastKind) == 0 && len(p.items[i].ModelLastKind) > 0 {
			item.ModelLastKind = p.items[i].ModelLastKind
		}
		if item.StateVersion == 0 {
			item.StateVersion = p.items[i].StateVersion
		}
		if item.Weight == 0 {
			item.Weight = p.items[i].Weight
		}
		if item.MaxInFlight == 0 {
			item.MaxInFlight = p.items[i].MaxInFlight
		}
		if item.RuntimeState == "" {
			item.RuntimeState = p.items[i].RuntimeState
		}
		if item.NextRestartAt.IsZero() {
			item.NextRestartAt = p.items[i].NextRestartAt
		}
		if item.RestartBackoffLevel == 0 {
			item.RestartBackoffLevel = p.items[i].RestartBackoffLevel
		}
		if item.Ready == nil {
			item.Ready = p.items[i].Ready
		}
		if item.Hot == nil {
			item.Hot = p.items[i].Hot
		}
		// InFlight is owned by Acquire/Release on the request path.
		// Runtime Upserts never carry a live counter, so always keep the
		// existing value instead of wiping concurrent requests to zero.
		item.InFlight = p.items[i].InFlight
		if item.Quota == nil {
			item.Quota = p.items[i].Quota
		}
		if item.Models == nil {
			item.Models = p.items[i].Models
			item.ModelsAt = p.items[i].ModelsAt
		}
		// Catalog is the rich L0 snapshot. Runtime Upserts (process
		// registration, probe, restart) never re-fetch models, so wiping it
		// would force display projections onto ID-only stubs until the next
		// catalog refresh. MergeCatalog still replaces a carried snapshot.
		if item.Catalog == nil {
			item.Catalog = p.items[i].Catalog
			item.CatalogClientVersion = p.items[i].CatalogClientVersion
			item.CatalogVersionChannel = p.items[i].CatalogVersionChannel
		}
		// FreeModels is pricing metadata read from the catalog, not request
		// state. A runtime Upsert — process registration, refresh, restart —
		// carries no pricing, so without this carry-forward the free list is
		// wiped and the account drops off free-model routes until the next
		// catalog refresh repopulates it. A refresh that does carry a free
		// list still overrides the carried-forward one.
		if item.FreeModels == nil {
			item.FreeModels = p.items[i].FreeModels
		}
		// Same reasoning for the gateway-key mapping: a runtime Upsert does
		// not re-read the catalog, so losing it would send the public model
		// ID upstream again.
		if item.NativeModels == nil {
			item.NativeModels = p.items[i].NativeModels
		}
		if item.ProvenModels == nil {
			item.ProvenModels = p.items[i].ProvenModels
		}
		if item.EnabledModels == nil && !item.ModelsRestricted {
			item.EnabledModels = p.items[i].EnabledModels
			item.ModelsRestricted = p.items[i].ModelsRestricted
		}
		p.items[i] = item
		p.notifyStateChangedLocked()
		return
	}
	if p.byID == nil {
		p.rebuildByIDLocked()
	}
	p.byID[item.ID] = len(p.items)
	p.items = append(p.items, item)
	p.notifyStateChangedLocked()
}

func (p *Pool) Remove(id string) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.indexLocked(id)
	if i < 0 {
		return
	}
	// The rotation cursor stores the previous pick's ID, so a removed
	// account is skipped naturally; only a cursor pointing at it needs
	// clearing.
	p.items = append(p.items[:i], p.items[i+1:]...)
	// Removing shifts every later index; rebuild is O(n) and Remove is an
	// operator action, not a request-path operation.
	p.rebuildByIDLocked()
	p.dropRotationCursor(id)
	p.notifyStateChangedLocked()
}

// dropRotationCursor clears any route whose cursor points at a removed
// account, so rotation restarts at the head instead of resuming from an ID
// that no longer exists. Must be called with p.mu held.
func (p *Pool) dropRotationCursor(id string) {
	for key, picked := range p.lastPicked {
		if picked == id {
			delete(p.lastPicked, key)
		}
	}
}

func (p *Pool) Items() []Item {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	items := make([]Item, len(p.items))
	for i := range p.items {
		items[i] = p.items[i].clone()
	}
	return items
}

// ForEach calls fn for each live account under the pool lock without cloning.
// Use this on failover / refresh scans that only need ID, provider, region, or
// read-only Models membership — not a detached snapshot. fn must not retain
// the Item (or its maps) after it returns unless those fields are shared
// immutable snapshots (Catalog/Models/ProvenModels/Quota); cooldown maps stay
// live and are unsafe to retain.
func (p *Pool) ForEach(fn func(Item) bool) {
	if p == nil || fn == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if !fn(p.items[i]) {
			return
		}
	}
}

// RoutableItems returns a probe-oriented snapshot of accounts that can
// currently serve the route. Unlike PickRoute it never touches rotation
// cursors, region latches, or weight counters, so diagnostic probes cannot
// skew live scheduling. Matching still consults the live entry under p.mu;
// the returned slice uses cloneProbe (not a full clone) because the probe
// loop retains each Item across upstream I/O after the lock is released.
func (p *Pool) RoutableItems(q RouteQuery) []Item {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	normalizeRouteFilters(&q)
	// Probe/default probe routes have no FEFO batch; keep the gate consistent
	// with the caller while never mutating scheduler state.
	if p.routingStrategy == RoutingStrategyFEFO && q.fefoNow.IsZero() {
		q.fefoNow = time.Now()
	}
	now := time.Now()
	items := make([]Item, 0, len(p.items))
	for _, item := range p.items {
		if !routeMatches(item, q) {
			continue
		}
		if !routeAccountAvailable(item, q, now) || itemModelDown(item, q, now) || itemSaturated(item) || !itemScheduleOpen(item, now) {
			continue
		}
		items = append(items, item.cloneProbe())
	}
	return items
}

// IdleProbeCandidates returns deterministic, currently routable account/model
// pairs for low-cost background self-tests. Confirmed zero-priced models are
// always listed first; paid models are included only when allowPaid is true
// and are ordered by the catalog's numeric credit hint (unknown costs last).
// The pool lock is held only while building probe snapshots; no scheduling
// cursor or cooldown state is mutated.
func (p *Pool) IdleProbeCandidates(allowPaid bool) []IdleProbeCandidate {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	base := RouteQuery{}
	normalizeRouteFilters(&base)
	base.creditFloorDefault = p.defaultCreditFloor
	base.percentFloorDefault = p.defaultPercentFloor
	if p.routingStrategy == RoutingStrategyFEFO {
		base.fefoNow = now
	}
	out := make([]IdleProbeCandidate, 0, len(p.items))
	for _, item := range p.items {
		if !itemReady(item) || !itemScheduleOpen(item, now) || itemSaturated(item) {
			continue
		}
		seen := make(map[string]struct{}, len(item.FreeModels)+len(item.Models))
		add := func(model string, free bool) {
			model = strings.TrimSpace(model)
			if model == "" {
				return
			}
			canonical := CanonicalModelID(model)
			if canonical == "" {
				return
			}
			if _, ok := seen[canonical]; ok {
				return
			}
			q := base
			q.PublicModel = model
			if !routeMatches(item, q) || !routeAccountAvailable(item, q, now) || itemModelDown(item, q, now) {
				return
			}
			seen[canonical] = struct{}{}
			out = append(out, IdleProbeCandidate{
				Key:       itemProvider(item) + "|" + itemRegion(item) + "|" + item.ID + "|" + canonical,
				Model:     model,
				Provider:  itemProvider(item),
				Region:    itemRegion(item),
				AccountID: item.ID,
				Free:      free,
				Credits:   modelCreditsFor(item, model),
				item:      item.cloneProbe(),
			})
		}
		for _, model := range item.FreeModels {
			add(model, true)
		}
		if !allowPaid {
			continue
		}
		if len(item.Models) > 0 {
			for _, model := range item.Models {
				if itemServesFreeModel(item, model) {
					continue
				}
				add(model, false)
			}
			continue
		}
		for _, model := range item.Catalog {
			if itemServesFreeModel(item, model.PublicModel) {
				continue
			}
			add(model.PublicModel, false)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Free != out[j].Free {
			return out[i].Free
		}
		ci, cj := probeCreditCost(out[i].Credits), probeCreditCost(out[j].Credits)
		if ci != cj {
			return ci < cj
		}
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		if out[i].Region != out[j].Region {
			return out[i].Region < out[j].Region
		}
		if out[i].AccountID != out[j].AccountID {
			return out[i].AccountID < out[j].AccountID
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// AnyInFlight reports whether any account currently has an acquired request
// slot. The idle self-test uses it to avoid competing with live traffic.
func (p *Pool) AnyInFlight() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].InFlight > 0 {
			return true
		}
	}
	return false
}

func modelCreditsFor(item Item, model string) string {
	want := CanonicalModelID(model)
	for _, info := range item.Catalog {
		if CanonicalModelID(info.PublicModel) == want {
			return strings.TrimSpace(info.Credits)
		}
	}
	return ""
}

func probeCreditCost(raw string) float64 {
	raw = strings.TrimSpace(raw)
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c < '0' || c > '9') && c != '.' {
			continue
		}
		j := i
		dot := false
		for j < len(raw) {
			c = raw[j]
			if c == '.' {
				if dot {
					break
				}
				dot = true
				j++
				continue
			}
			if c < '0' || c > '9' {
				break
			}
			j++
		}
		if value, err := strconv.ParseFloat(raw[i:j], 64); err == nil {
			return value
		}
	}
	return math.MaxFloat64
}

func (p *Pool) SetObserver(observer PoolObserver) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.observer = observer
	p.mu.Unlock()
}

func (p *Pool) Observer() PoolObserver {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.observer
}
