package executor

import (
	"log"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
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
	Weight    int
	DownUntil time.Time
	LastError string
	LastKind  string
	Ready     *bool
	Hot       *bool
	InFlight  int
	// InFlightSince is when the slot last went from idle to busy
	// (InFlight 0→1). Cleared when InFlight returns to 0. Read-only
	// console projection for /api/live elapsed; no new SM.
	InFlightSince time.Time
	// MaxInFlight caps concurrent requests routed to this account. Zero
	// means unknown and does not block routing.
	MaxInFlight         int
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
	// Models is the last successful per-account catalog snapshot. A nil
	// slice means unknown (fail open); a non-nil slice, including empty,
	// is used to filter PublicModel. Entries keep the provider-native
	// spelling so Trae config_name case is preserved.
	Models   []string
	ModelsAt time.Time
	// NoToolsModels lists catalog IDs whose provider entry explicitly declares
	// that the model cannot call tools. Matching is canonical; nil means the
	// account has no negative catalog fact, so routing fails open.
	NoToolsModels []string
	// NativeModels maps a canonical public model ID onto the provider-native
	// key its own catalog uses for that model. Qoder's catalog carries a
	// distinct mapped_key ("qfmodel") behind a friendly public ID, and its
	// gateway only routes the mapped key; sending the public ID leaves the
	// gateway waiting without answering. A public ID absent from this map
	// keeps its own spelling.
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
	// ModelDownUntil is per-model cooldown. One model hitting a limit must
	// not take the whole account offline for other models.
	ModelDownUntil map[string]time.Time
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
	// modelFeedback is short-lived, process-local model availability state. It
	// keeps explicit model rejections scoped to one canonical model and records
	// a per-model revision so a request selected before rejection cannot report
	// stale success after a catalog refresh. It is deliberately not persisted.
	modelFeedback map[string]modelFeedbackState
	// BackoffLevel climbs on repeated failures of the same kind and resets
	// on success, so a persistently failing account backs off instead of
	// being retried at a fixed interval.
	BackoffLevel int
	// DropSystemPrompt mirrors the stored account flag so the executor can
	// sanitize requests per account without a store lookup per chat.
	DropSystemPrompt bool
	// ModelAliases maps a client-facing name to this account's real catalog
	// model. The public request stays unchanged until this account is picked.
	ModelAliases map[string]string
	// EnabledModels is the catalog models this account may serve when
	// ModelsRestricted is set. An empty restricted list serves nothing.
	EnabledModels    []string
	ModelsRestricted bool
	// StateVersion is a process-local monotonic stamp assigned under p.mu
	// whenever a persistable mutation lands. The persistence observer runs
	// after p.mu is released, so concurrent observers can enqueue snapshots
	// out of production order; the version lets the drainer discard a stale
	// snapshot that arrives after a newer one for the same account. Not
	// persisted: it only orders in-memory snapshots.
	StateVersion uint64
}

// RouteQuery selects candidates for one public model request. Empty fields are
// not filtered; exclusions may target an entire account or one of its models.
type RouteQuery struct {
	PublicModel      string
	PreferAccount    string
	ProviderFilter   string
	RegionFilter     string
	AllowedProviders []string
	Excluded         map[string]struct{}
	ExcludedModels   map[routeModelKey]struct{}
	// preferAffinity is a soft session hint. An unsupported model on this
	// account must not block other candidates in the same route scope.
	preferAffinity bool
	// Eligible, when set, admits only items that can serve the request's
	// protocol (for example native Responses input the chat form cannot
	// carry). Nil admits every item. Like ModelResolver, it must be a pure
	// function and may not call back into the pool.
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
	// creditFloorDefault is the global floor, filled in by the pool from the
	// current configuration. An account's CreditFloor override wins when non-nil.
	creditFloorDefault  float64
	percentFloorDefault float64
}

type routeModelKey struct{ AccountID, Model string }

type modelFeedbackState struct {
	version       uint64
	rejectedUntil time.Time
	updatedAt     time.Time
}

const (
	modelRejectionTTL       = 5 * time.Minute
	maxModelFeedbackPerItem = 512
)

func accountRouteModelKey(item Item, model string) routeModelKey {
	key := cooldownModel(item, model)
	if key == "" {
		key = "auto"
	}
	return routeModelKey{AccountID: item.ID, Model: key}
}

func routeModelExcluded(item Item, model string, q RouteQuery) bool {
	if len(q.ExcludedModels) == 0 {
		return false
	}
	_, excluded := q.ExcludedModels[accountRouteModelKey(item, model)]
	return excluded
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
	return NormalizeRegion(item.Region)
}

func routeModel(model string) string {
	id := NormalizeModelName(model)
	if id == "" || id == "auto" {
		return ""
	}
	return id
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

func modelRejected(item Item, model string, now time.Time) bool {
	key := routeModel(model)
	if key == "" {
		return false
	}
	state, ok := item.modelFeedback[key]
	return ok && now.Before(state.rejectedUntil)
}

func modelFeedbackVersion(item Item, model string) uint64 {
	return item.modelFeedback[routeModel(model)].version
}

func recordModelRejection(item *Item, model string, version uint64, now time.Time) {
	if item == nil {
		return
	}
	if item.modelFeedback == nil {
		item.modelFeedback = make(map[string]modelFeedbackState)
	}
	if _, exists := item.modelFeedback[model]; !exists && len(item.modelFeedback) >= maxModelFeedbackPerItem {
		// Keep the map bounded. Prefer evicting a recovered/expired entry; if
		// every entry is still actively rejected, evict the oldest rejection.
		// The cap is per account and far above a normal provider catalog.
		oldestKey := ""
		oldestActive := false
		var oldest time.Time
		for key, state := range item.modelFeedback {
			active := now.Before(state.rejectedUntil)
			if oldestKey == "" || (oldestActive && !active) || (oldestActive == active && state.updatedAt.Before(oldest)) ||
				(oldestActive == active && state.updatedAt.Equal(oldest) && key < oldestKey) {
				oldestKey, oldestActive, oldest = key, active, state.updatedAt
			}
		}
		delete(item.modelFeedback, oldestKey)
	}
	item.modelFeedback[model] = modelFeedbackState{
		version: version, rejectedUntil: now.Add(modelRejectionTTL), updatedAt: now,
	}
}

func clearModelRejection(item *Item, model string, now time.Time) {
	key := routeModel(model)
	if item == nil || key == "" {
		return
	}
	state, ok := item.modelFeedback[key]
	if !ok || state.rejectedUntil.IsZero() {
		return
	}
	state.rejectedUntil = time.Time{}
	state.updatedAt = now
	item.modelFeedback[key] = state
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
	item.ProvenModels = append(item.ProvenModels, native)
}

func dropProvenModel(item *Item, want string) {
	if item == nil || want == "" || len(item.ProvenModels) == 0 {
		return
	}
	next := item.ProvenModels[:0]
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
	want := routeModel(publicModel)
	if want == "" {
		return true
	}
	if !itemModelAllowed(item, want) {
		return false
	}
	if target := item.ModelAliases[want]; target != "" {
		want = routeModel(target)
	}
	if modelRejected(item, want, time.Now()) {
		return false
	}
	if itemHasCatalogModel(item, want) || itemHasProvenModel(item, want) {
		return true
	}
	return item.Models == nil
}

// itemModelAllowed reports whether the requested public name is one this
// account is permitted to serve. A restricted account matches either the
// real model or an alias whose target is enabled.
func itemModelAllowed(item Item, want string) bool {
	if !item.ModelsRestricted {
		return true
	}
	if target := item.ModelAliases[want]; target != "" {
		want = routeModel(target)
	}
	for _, model := range item.EnabledModels {
		if CanonicalModelID(model) == want {
			return true
		}
	}
	return false
}

// AccountModelID rewrites a client model to this account's real catalog
// model when the account defines that alias. Other accounts keep the name
// the client sent.
func AccountModelID(item Item, publicModel string) string {
	want := routeModel(publicModel)
	target := strings.TrimSpace(item.ModelAliases[want])
	if target == "" {
		return strings.TrimSpace(publicModel)
	}
	return target
}

// ItemHasModel reports whether this account can serve publicModel on a live
// pick. Cooling empty-catalog accounts fail closed here so they do not occupy
// the route just because a catalog fetch failed.
func ItemHasModel(item Item, publicModel string) bool {
	return itemHasModel(item, publicModel)
}

// ItemCouldServeModel reports whether this account belongs on a model route at
// all, including cooling unknown-catalog accounts. Sticky routing uses this so
// a bound cooling account still pins provider/region before PickRoute escapes.
func ItemCouldServeModel(item Item, publicModel string) bool {
	return itemCouldServeModel(item, publicModel)
}

func itemHasModel(item Item, publicModel string) bool {
	want := routeModel(publicModel)
	if want == "" {
		return true
	}
	if !itemModelAllowed(item, want) {
		return false
	}
	if target := item.ModelAliases[want]; target != "" {
		want = routeModel(target)
	}
	if modelRejected(item, want, time.Now()) {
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
	want := routeModel(publicModel)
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
	if q.ProviderFilter != "" && NormalizeProviderFamily(item.Provider) != NormalizeProviderFamily(q.ProviderFilter) {
		return false
	}
	if q.RegionFilter != "" && itemRegion(item) != NormalizeRegion(q.RegionFilter) {
		return false
	}
	if q.Eligible != nil && !q.Eligible(item) {
		return false
	}
	return true
}

// routeBlockedByQuota reports whether an item would match the route except
// that its quota is exceeded. Free-model accounts are never quota-blocked:
// they spend no credits, so an exhausted account can still serve them.
func routeBlockedByQuota(item Item, q RouteQuery) bool {
	return routeQuotaExceeded(item, q) && routeHasModelCandidate(item, q)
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
	if !routeBaseMatches(item, q) {
		return false
	}
	resolved, ok := routeResolvedModel(item, q)
	return ok && !routeModelExcluded(item, resolved, q) && itemHasModel(item, resolved)
}

func routeHintMatches(item Item, q RouteQuery) bool {
	return !routeQuotaExceeded(item, q) && routeHasModelCandidate(item, q)
}

func routeHasModelCandidate(item Item, q RouteQuery) bool {
	if !routeReadyAndScoped(item, q) {
		return false
	}
	resolved, ok := routeResolvedModel(item, q)
	return ok && !routeModelExcluded(item, resolved, q) && itemCouldServeModel(item, resolved)
}

func routeDispatchable(item Item, q RouteQuery, now time.Time) bool {
	return !itemSaturated(item) && routeMatchesNow(item, q, now)
}

func routeMatchesNow(item Item, q RouteQuery, now time.Time) bool {
	return !itemDown(item, now) && routeMatches(item, q) && !itemModelDown(item, q, now)
}

type Pool struct {
	mu    sync.Mutex
	items []Item
	// Removed accounts can be reinserted by a runtime restart before old
	// requests release their slots. Keep those reservations by logical ID
	// until their last release or until Upsert makes the account live again.
	detachedSlots map[string]inFlightSlots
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
	// defaultCreditFloor is the global credit floor applied to accounts that
	// have no per-account override. Zero disables the floor. Guarded by mu.
	defaultCreditFloor  float64
	defaultPercentFloor float64
	// stateCounter allocates monotonic versions for Item.StateVersion and
	// per-model feedback. Persistable mutations stamp Item.StateVersion under
	// p.mu so observer snapshots keep production order; a model rejection can
	// consume a version without invalidating unrelated models account-wide.
	stateCounter uint64
	observer     PoolObserver
}

type inFlightSlots struct {
	count int
	since time.Time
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

// configureRouteLocked takes the routing configuration for a decision made
// under p.mu. Quota and strategy must be evaluated from the same snapshot.
func (p *Pool) configureRouteLocked(q RouteQuery, now time.Time) (RouteQuery, string) {
	strategy := p.effectiveRoutingStrategy(q)
	if strategy == RoutingStrategyFEFO {
		q.fefoNow = now
	}
	q.creditFloorDefault = p.defaultCreditFloor
	q.percentFloorDefault = p.defaultPercentFloor
	return q, strategy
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
	return &Pool{items: items, routingStrategy: RoutingStrategyRoundRobin, defaultCreditFloor: 0, defaultPercentFloor: 0}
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
	for i := range p.items {
		if p.items[i].ID == id {
			p.items[i].CreditFloor = clonePoolValue(floor)
			return
		}
	}
}

// SetPercentFloor sets one account's per-account percent-floor override.
func (p *Pool) SetPercentFloor(id string, floor *float64) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].ID == id {
			p.items[i].PercentFloor = clonePoolValue(floor)
			return
		}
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
		return RoutingStrategyRoundRobin
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return NormalizeRoutingStrategy(p.routingStrategy)
}

func (p *Pool) SetWeight(id string, weight int) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].ID == id {
			p.items[i].Weight = NormalizeWeight(weight)
			return
		}
	}
}

func (p *Pool) Len() int {
	return p.LenRoute(RouteQuery{})
}

// ReadyItems returns ready accounts for a route without moving a cursor.
func (p *Pool) ReadyItems(q RouteQuery) []Item {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	q, _ = p.configureRouteLocked(q, now)
	out := make([]Item, 0)
	for _, item := range p.items {
		if routeDispatchable(item, q, now) {
			out = append(out, item.clone())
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
	start := 0
	if last, ok := p.lastPicked[key]; ok {
		start = rotationStart(ids, last, advance)
	}
	if advance {
		p.ensureRotationKey(key)
		p.lastPicked[key] = ids[start]
	}
	out := make([]string, 0, len(ids))
	out = append(out, ids[start:]...)
	out = append(out, ids[:start]...)
	return out
}

// rotationStart reads an already ordered list without moving its cursor. A
// composite route can scan from here and commit the winning seat only after
// reserving a slot while still holding p.mu.
func rotationStart(ids []string, last string, after bool) int {
	for i, id := range ids {
		if id == last {
			if after {
				return (i + 1) % len(ids)
			}
			return i
		}
	}
	return 0
}

// LenRoute counts the candidate set for one route query, so retry attempts
// match the current pool instead of every registered account.
func (p *Pool) LenRoute(q RouteQuery) int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	q, _ = p.configureRouteLocked(q, time.Now())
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
	now := time.Now()
	q, _ = p.configureRouteLocked(q, now)
	for _, item := range p.items {
		if routeDispatchable(item, q, now) {
			return true
		}
	}
	return false
}

// HasRoute reports whether a ready, in-scope account belongs to the route,
// regardless of quota, cooldown, or slot capacity. Protocol probes use it
// without changing the scheduler or mistaking temporary load for no route.
func (p *Pool) HasRoute(q RouteQuery) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, item := range p.items {
		if routeHasModelCandidate(item, q) {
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
	q, _ = p.configureRouteLocked(q, time.Now())
	for _, item := range p.items {
		if routeBlockedByQuota(item, q) {
			return item.clone(), true
		}
	}
	return Item{}, false
}

func (p *Pool) First() (Item, bool) {
	if p == nil {
		return Item{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.items) == 0 {
		return Item{}, false
	}
	return p.items[0].clone(), true
}

func (p *Pool) ByID(id string) (Item, bool) {
	if p == nil {
		return Item{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, item := range p.items {
		if item.ID == id {
			return item.clone(), true
		}
	}
	return Item{}, false
}

func (p *Pool) Pick(prefer string, excluded map[string]struct{}) (Item, bool) {
	return p.PickRoute(RouteQuery{PreferAccount: prefer, Excluded: excluded})
}

// PickRoute picks one item. Provider filtering, cooldown, pin, exclusion, and
// round-robin are applied in that order. The fallback path returns the item
// with the earliest cooldown so callers can surface a classified error.
func (p *Pool) PickRoute(q RouteQuery) (Item, bool) {
	pick := p.selectRoute(q, false, nil)
	return pick.item, pick.found
}

// ReserveRoute selects and reserves a dispatchable account under the same lock.
// Only reserved=true owns a slot and requires Release(item.ID). When found is
// true but reserved is false, item is a cooldown hint, never a dispatch target.
func (p *Pool) ReserveRoute(q RouteQuery) (item Item, found, reserved bool) {
	item, found, reserved, _ = p.reserveRoute(q)
	return item, found, reserved
}

// reserveRoute also reports whether an otherwise dispatchable account was
// at capacity when there was neither a reservation nor a cooldown hint.
func (p *Pool) reserveRoute(q RouteQuery) (item Item, found, reserved, saturated bool) {
	pick := p.selectRoute(q, true, nil)
	return pick.item, pick.found, pick.reserved, pick.saturated
}

type routeSelection struct {
	item               Item
	found              bool
	reserved           bool
	saturated          bool
	staleAffinityModel bool
	widened            bool
}

func (p *Pool) selectRoute(q RouteQuery, reserve bool, hardScope *RouteQuery) routeSelection {
	if p == nil {
		return routeSelection{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	pick := p.selectRouteLocked(q, reserve, now)
	// Only a proven model miss on the soft preference permits this wider
	// search. Neither a miss nor a cooldown hint has reserved or rotated.
	if reserve && hardScope != nil && !pick.reserved && pick.staleAffinityModel {
		if wide := p.selectRouteLocked(*hardScope, true, now); wide.reserved {
			wide.staleAffinityModel, wide.widened = true, true
			return wide
		}
	}
	return pick
}

func (p *Pool) selectRouteLocked(q RouteQuery, reserve bool, now time.Time) routeSelection {
	q, strategy := p.configureRouteLocked(q, now)
	var staleAffinityModel bool
	if q.PreferAccount != "" {
		for i := range p.items {
			pinned := &p.items[i]
			if pinned.ID != q.PreferAccount {
				continue
			}
			if _, skip := q.Excluded[pinned.ID]; skip {
				break
			}
			model := effectiveModel(*pinned, q)
			if routeModelExcluded(*pinned, model, q) {
				break
			}
			if q.preferAffinity {
				// Repeat the model and alias/protocol eligibility checks from
				// routeScope against the current item under the pool lock.
				if !stickyAccountCanServeModel(*pinned, model) || (q.Eligible != nil && !q.Eligible(*pinned)) {
					staleAffinityModel = true
					break
				}
			} else if routeModel(q.PublicModel) != "" && !itemCouldServeModel(*pinned, model) {
				return routeSelection{}
			}
			if routeDispatchable(*pinned, q, now) {
				if reserve {
					acquireItemLocked(pinned, now)
				}
				return routeSelection{item: pinned.clone(), found: true, reserved: reserve}
			}
			break
		}
		// Historical Qoder clients may pin an unknown account label; fall back
		// to normal scheduling like the pre-provider pool did. A cooling pin
		// sticky-escapes among eligible accounts that still serve the model.
	}
	// Candidates that are ready right now. Sorted by ID so the rotation
	// cursor can resume from the previous pick even as the set changes.
	available := make([]Item, 0, len(p.items))
	saturated := false
	for _, item := range p.items {
		if !routeMatchesNow(item, q, now) {
			continue
		}
		if itemSaturated(item) {
			saturated = true
			continue
		}
		available = append(available, item)
	}
	if len(available) == 0 {
		// Nothing is ready right now. Distinguish the two failure modes so
		// the caller does not dispatch a request that the worker is
		// guaranteed to reject: if every eligible account is only
		// concurrency-saturated (no cooldown in effect), MaxInFlight is the
		// sole bottleneck and the executor should back off rather than send.
		// If any account is cooling, surface the one that frees up soonest so
		// the caller can report a classified retry-after error.
		var best Item
		var bestAt time.Time
		for _, item := range p.items {
			until := resumeAt(item, q)
			if !now.Before(until) || !routeHintMatches(item, q) {
				continue
			}
			if bestAt.IsZero() || until.Before(bestAt) {
				best, bestAt = item, until
			}
		}
		found := !bestAt.IsZero()
		return routeSelection{item: best.clone(), found: found, saturated: !found && saturated, staleAffinityModel: staleAffinityModel}
	}
	key := rotationKey(q)
	priorityReserve := reserve && strategy == AggregationStrategyPriority
	if priorityReserve {
		// Each usable priority tier has its own ID cursor. An interlude in
		// a fallback tier cannot perturb ordering in the preferred tier.
		var tier int
		available, tier = lowestPriorityItems(available, q.PriorityResolver)
		key += "|priority|" + strconv.Itoa(tier)
	}
	if strategy == AggregationStrategyPriority && q.PriorityResolver != nil && !priorityReserve {
		// Compatibility: non-reserving priority picks used a fixed ID tie-break.
		sort.SliceStable(available, func(i, j int) bool {
			pi, pj := q.PriorityResolver(available[i]), q.PriorityResolver(available[j])
			if pi != pj {
				return pi < pj
			}
			return available[i].ID < available[j].ID
		})
	} else {
		sort.Slice(available, func(i, j int) bool { return available[i].ID < available[j].ID })
	}
	lastID, seen := p.lastPicked[key]
	lastRegion := p.lastRegion[key]
	weightCounters := p.weightCounter[key]
	if !seen && len(p.lastPicked) >= rotationLimit {
		// A successful pick here will reset the cursor maps. Rank as if the
		// reset has happened, without mutating them before the reservation.
		lastRegion, weightCounters = "", nil
	}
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
	if !priorityReserve && q.RegionFilter == "" && q.ModelResolver == nil && !crossProviderCandidates(available) && !isQuotaRoutingStrategy(strategy) {
		if subset := inRegion(available, lastRegion); len(subset) > 0 && !regionLatchStale(len(subset), available) {
			available = subset
		} else if preferred := largestRegion(available); preferred != "" {
			available = inRegion(available, preferred)
		}
	}
	if strategy == RoutingStrategyFEFO {
		available = fefoCandidates(available, q.PublicModel, now, q.ModelResolver)
	}
	var picked Item
	var totalWeight int64
	switch strategy {
	case AggregationStrategyPriority:
		if priorityReserve {
			picked = available[successorIndex(available, lastID)]
		} else {
			picked = available[0]
		}
	case RoutingStrategyLeastQuotaFirst, RoutingStrategyMostQuotaFirst:
		picked = pickQuotaStrategy(available, strategy == RoutingStrategyMostQuotaFirst, lastID)
	case RoutingStrategyFillFirst:
		picked = pickFillFirstWithWeight(available, q)
	case RoutingStrategyWeightedRoundRobin:
		picked, totalWeight = pickWeighted(available, weightCounters, q)
		if totalWeight == 0 {
			picked = available[successorIndex(available, lastID)]
		}
	default:
		picked = available[successorIndex(available, lastID)]
	}
	if reserve {
		// The candidate set and p.items cannot change between selection and
		// this write. If a legacy pool was supplied duplicate IDs, keep the
		// first-ID ownership rule used by Acquire and Release.
		i := p.itemIndexLocked(picked.ID)
		if i < 0 || !routeDispatchable(p.items[i], q, now) {
			return routeSelection{saturated: saturated || (i >= 0 && itemSaturated(p.items[i])), staleAffinityModel: staleAffinityModel}
		}
		acquireItemLocked(&p.items[i], now)
		picked = p.items[i]
	}
	p.ensureRotationKey(key)
	if totalWeight != 0 {
		p.commitWeighted(available, key, q, picked.ID, totalWeight)
	}
	p.lastPicked[key] = picked.ID
	p.lastRegion[key] = itemRegion(picked)
	return routeSelection{item: picked.clone(), found: true, reserved: reserve, staleAffinityModel: staleAffinityModel}
}

func lowestPriorityItems(items []Item, priority func(Item) int) ([]Item, int) {
	if priority == nil {
		return items, 0
	}
	tier := priority(items[0])
	best := items[:1]
	for _, item := range items[1:] {
		rank := priority(item)
		if rank < tier {
			tier, best = rank, best[:0]
		}
		if rank == tier {
			best = append(best, item)
		}
	}
	return best, tier
}

func pickFillFirst(available []Item) Item {
	return pickFillFirstWithWeight(available, RouteQuery{})
}

func pickFillFirstWithWeight(available []Item, q RouteQuery) Item {
	picked := available[0]
	for _, item := range available[1:] {
		if routeItemWeight(item, q) > routeItemWeight(picked, q) ||
			(routeItemWeight(item, q) == routeItemWeight(picked, q) && item.ID < picked.ID) {
			picked = item
		}
	}
	return picked
}

func isQuotaRoutingStrategy(strategy string) bool {
	return strategy == RoutingStrategyLeastQuotaFirst || strategy == RoutingStrategyMostQuotaFirst
}

// quotaRemainingRatio returns the account's remaining quota as 0..1. Quota
// units differ across providers, so absolute Remaining values are not
// comparable; remaining/total is used when available, otherwise the used
// Percentage is converted to a remaining ratio. Unknown quota sorts last.
func quotaRemainingRatio(item Item) (float64, bool) {
	q := item.Quota
	if q == nil || q.Exceeded {
		return 0, false
	}
	if q.Total > 0 {
		ratio := q.Remaining / q.Total
		if ratio < 0 {
			ratio = 0
		} else if ratio > 1 {
			ratio = 1
		}
		return ratio, true
	}
	// Percentage is only meaningful when the provider actually reported one.
	// A snapshot with neither Total nor Percentage is unknown (zero value means
	// "unknown" in accounts.QuotaSnapshot), so it must not sort as 100% remaining.
	if q.Percentage > 0 && q.Percentage <= 100 {
		return (100 - q.Percentage) / 100, true
	}
	return 0, false
}

func pickQuotaStrategy(available []Item, most bool, lastID string) Item {
	best := make([]Item, 0, len(available))
	var bestRatio float64
	var bestKnown bool
	started := false
	for _, item := range available {
		ratio, known := quotaRemainingRatio(item)
		if !started {
			best = append(best, item)
			bestRatio, bestKnown, started = ratio, known, true
			continue
		}
		better := false
		switch {
		case known && !bestKnown:
			better = true
		case !known && bestKnown:
			better = false
		case known == bestKnown:
			if most {
				better = ratio > bestRatio
			} else {
				better = ratio < bestRatio
			}
		}
		switch {
		case better:
			best = best[:0]
			best = append(best, item)
			bestRatio, bestKnown = ratio, known
		case known == bestKnown && ratio == bestRatio:
			best = append(best, item)
		}
	}
	// A quota strategy ranks by remaining quota first, but equal (or unknown)
	// quotas must still rotate. Falling back to the lowest ID there pins the
	// route to one account forever and makes a full account look unavailable
	// until its quota snapshot catches up.
	sort.Slice(best, func(i, j int) bool { return best[i].ID < best[j].ID })
	return best[successorIndex(best, lastID)]
}

// pickWeighted ranks a smooth WRR turn without changing its counters. A zero
// total means weights are uniform (or invalid), so the caller uses the plain
// ID cursor, which is stable even as candidates enter or leave the set.
func pickWeighted(available []Item, counters map[string]int64, q RouteQuery) (Item, int64) {
	total := int64(0)
	uniform := true
	first := routeItemWeight(available[0], q)
	best := available[0]
	var bestCurrent int64
	for i, item := range available {
		weight := int64(routeItemWeight(item, q))
		total += weight
		if weight != int64(first) {
			uniform = false
		}
		if current := counters[item.ID] + weight; i == 0 || current > bestCurrent {
			best, bestCurrent = item, current
		}
	}
	if uniform || total <= 0 {
		return Item{}, 0
	}
	return best, total
}

// commitWeighted applies the winning WRR turn under p.mu. Give each current
// candidate its weight, then debit the total from the winner; this spreads
// picks in proportion to their weights without a burst at the start.
func (p *Pool) commitWeighted(available []Item, key string, q RouteQuery, winner string, total int64) {
	if p.weightCounter == nil {
		p.weightCounter = map[string]map[string]int64{}
	}
	counters := p.weightCounter[key]
	if counters == nil {
		counters = map[string]int64{}
		p.weightCounter[key] = counters
	}
	for _, item := range available {
		counters[item.ID] += int64(routeItemWeight(item, q))
	}
	counters[winner] -= total
}

// successorIndex returns the position of the first candidate ordered after
// lastID, wrapping to the head. Candidates are sorted by ID, so this resumes
// rotation at the account following the previous pick even when candidates
// were filtered out in between. An empty lastID starts at the head.
func successorIndex(available []Item, lastID string) int {
	if lastID == "" {
		return 0
	}
	index := sort.Search(len(available), func(i int) bool { return available[i].ID > lastID })
	if index >= len(available) {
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

// largestRegionCount returns how many candidates sit in the biggest region.
func largestRegionCount(items []Item) int {
	counts := map[string]int{}
	for _, item := range items {
		counts[itemRegion(item)]++
	}
	best := 0
	for _, count := range counts {
		if count > best {
			best = count
		}
	}
	return best
}

// regionLatchStale reports whether a route's remembered region has been left
// far behind by the rest of its candidates. The factor-of-two hysteresis keeps
// a roughly balanced pool on its current region instead of thrashing between
// two comparable regions, while a latch left behind by a bulk pool change is
// dropped so the route re-seats on the largest region. Must be called with
// p.mu held.
func regionLatchStale(latchedCount int, available []Item) bool {
	return latchedCount*2 < largestRegionCount(available)
}

// crossProviderCandidates reports whether the candidate set spans more than
// one provider family. A cross-provider route is a shared model route, not a
// regional pool, so it must not latch onto one region.
func crossProviderCandidates(items []Item) bool {
	if len(items) < 2 {
		return false
	}
	first := itemProvider(items[0])
	for _, item := range items[1:] {
		if itemProvider(item) != first {
			return true
		}
	}
	return false
}

// largestRegion returns the region with the most candidates, breaking ties by
// name so the choice is stable across restarts rather than map-order random.
func largestRegion(items []Item) string {
	counts := map[string]int{}
	for _, item := range items {
		counts[itemRegion(item)]++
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

// inRegion narrows candidates to one region. An empty pool means that region
// has nothing available right now and the caller should fall back to all.
func inRegion(items []Item, region string) []Item {
	out := make([]Item, 0, len(items))
	for _, item := range items {
		if itemRegion(item) == region {
			out = append(out, item)
		}
	}
	return out
}

// itemSaturated reports whether the account already serves its configured
// concurrency limit. Only request-path reservations and releases change the
// live count; selection skips accounts already at capacity.
func itemSaturated(item Item) bool {
	if item.MaxInFlight <= 0 {
		return false
	}
	return item.InFlight >= item.MaxInFlight
}

// itemModelDown applies the per-model cooldown: one model hitting a limit
// must not take the whole account offline for other models.
func itemModelDown(item Item, q RouteQuery, now time.Time) bool {
	model := cooldownModel(item, effectiveModel(item, q))
	if model == "" {
		return false
	}
	until, ok := item.ModelDownUntil[model]
	return ok && now.Before(until)
}

func cooldownModel(item Item, publicModel string) string {
	return routeModel(AccountModelID(item, publicModel))
}

// resumeAt is the moment an item becomes usable again for this route,
// considering both account-level and model-level cooldowns.
func resumeAt(item Item, q RouteQuery) time.Time {
	next := item.DownUntil
	model := cooldownModel(item, effectiveModel(item, q))
	if model != "" {
		if until, ok := item.ModelDownUntil[model]; ok && (next.IsZero() || until.After(next)) {
			next = until
		}
	}
	return next
}

// CooldownScope identifies whether the retry hint is caused by the whole
// account or only by the requested model.
func (p *Pool) CooldownScope(item Item, publicModel string) string {
	now := time.Now()
	if itemDown(item, now) {
		return "account"
	}
	if itemModelDown(item, RouteQuery{PublicModel: publicModel}, now) {
		return "model"
	}
	return ""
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
	until := resumeAt(item, q)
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
	p.MarkClassified(id, Classified{Kind: KindUnavailable, Cooldown: d, Message: err})
}

func (p *Pool) MarkClassified(id string, c Classified) {
	if p == nil || id == "" || c.Kind == KindModelNotAvailable {
		return
	}
	var changed *Item
	p.mu.Lock()
	for i := range p.items {
		if p.items[i].ID != id {
			continue
		}
		p.items[i].LastError = c.Message
		// Backoff climbs only on a repeat of the same kind. The previous
		// kind must be captured BEFORE overwriting it, and the comparison
		// must be scoped per model: rate_limit on model-A followed by auth
		// on model-B must not make a later auth on model-A look like a
		// repeat. Account-wide LastKind covers non-model-scoped failures.
		model := routeModel(c.Model)
		if c.Kind != KindRateLimit {
			model = ""
		}
		var prevKind string
		if model != "" {
			if p.items[i].ModelLastKind != nil {
				prevKind = p.items[i].ModelLastKind[model]
			}
		} else {
			prevKind = p.items[i].LastKind
		}
		if c.Kind != KindInvalidRequest {
			if model != "" {
				if p.items[i].ModelLastKind == nil {
					p.items[i].ModelLastKind = map[string]string{}
				}
				p.items[i].ModelLastKind[model] = c.Kind
			} else {
				p.items[i].LastKind = c.Kind
			}
		}
		if c.Cooldown > 0 {
			// Repeated failures of the same kind back off exponentially so a
			// persistently broken account stops consuming attempts at a fixed
			// interval. A new failure kind starts the ladder over. Backoff is
			// tracked per model when the cooldown is model-scoped, so one
			// model's repeat failures don't inflate another model's ladder.
			level := 0
			if prevKind == c.Kind && c.Kind != KindInvalidRequest {
				if model != "" {
					if p.items[i].ModelBackoff == nil {
						p.items[i].ModelBackoff = map[string]int{}
					}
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
					if p.items[i].ModelBackoff == nil {
						p.items[i].ModelBackoff = map[string]int{}
					}
					p.items[i].ModelBackoff[model] = 0
				} else {
					p.items[i].BackoffLevel = 0
				}
			}
			cooldown := c.Cooldown
			if level > 1 {
				cooldown, _ = nextBackoffCooldown(c.Cooldown, level-1)
			}
			until := time.Now().Add(cooldown)
			if model != "" {
				// Scope to one model: a rate limit on glm-5.3 must not take
				// the account offline for deepseek-v4-flash.
				if p.items[i].ModelDownUntil == nil {
					p.items[i].ModelDownUntil = map[string]time.Time{}
				}
				p.items[i].ModelDownUntil[model] = until
			} else {
				p.items[i].DownUntil = until
			}
		}
		// Stamp a monotonic version under the lock so the persistence
		// drainer can discard a stale snapshot that arrives after a newer
		// one for the same account (the observer runs after p.mu is
		// released, so observer-arrival order is not production order).
		p.stateCounter++
		p.items[i].StateVersion = p.stateCounter
		// Deep-copy the mutable reference fields before handing the snapshot
		// to the async persistence drainer, which reads them off the pool
		// lock. A struct copy would alias ModelDownUntil/ModelBackoff/etc.
		snapshot := p.items[i].clone()
		changed = &snapshot
		break
	}
	observer := p.observer
	p.mu.Unlock()
	if changed != nil && observer != nil {
		observer(*changed)
	}
}

// ClearAccountQuotaCooldown drops an account-wide quota cooldown without
// touching model-scoped capacity 429s. Used when a later quota probe shows
// remaining usage, so the account can route again before DownUntil expires.
func (p *Pool) ClearAccountQuotaCooldown(id string) {
	if p == nil || id == "" {
		return
	}
	var changed *Item
	p.mu.Lock()
	for i := range p.items {
		if p.items[i].ID != id {
			continue
		}
		if p.items[i].DownUntil.IsZero() {
			p.mu.Unlock()
			return
		}
		if p.items[i].LastKind != "" && p.items[i].LastKind != KindQuota {
			p.mu.Unlock()
			return
		}
		p.items[i].DownUntil = time.Time{}
		p.items[i].LastError = ""
		p.items[i].LastKind = ""
		p.items[i].BackoffLevel = 0
		p.stateCounter++
		p.items[i].StateVersion = p.stateCounter
		snapshot := p.items[i].clone()
		changed = &snapshot
		break
	}
	observer := p.observer
	p.mu.Unlock()
	if changed != nil && observer != nil {
		observer(*changed)
	}
}

// MarkOK records a success. When model is non-empty, only that model's
// cooldown and backoff ladder are cleared: a success on model-B must not
// un-cool a still-rate-limited model-A, and a streaming 200 (headers only)
// must not discard a mid-stream failure recorded for another model. When
// model is empty the account is treated as fully healthy: account-wide
// cooldown, backoff, and all model-scoped state are cleared.
func (p *Pool) MarkOK(id, model string) {
	p.markOK(id, model, nil)
}

// markRouteOK records a completed dispatch against its concrete cooldown
// key. Unlike the administrative reset, auto is not evidence that all the
// account's models recovered. A late success must not overwrite state that
// changed after the account was selected.
func (p *Pool) markRouteOK(item Item, model string) {
	if routeModel(model) != "" {
		p.markOK(item.ID, model, &item)
	}
}

func (p *Pool) markOK(id, model string, selected *Item) {
	if p == nil || id == "" {
		return
	}
	var changed *Item
	p.mu.Lock()
	for i := range p.items {
		if p.items[i].ID != id {
			continue
		}
		scoped := routeModel(model)
		if selected != nil && (p.items[i].StateVersion != selected.StateVersion ||
			!p.items[i].DownUntil.Equal(selected.DownUntil) ||
			!p.items[i].ModelDownUntil[scoped].Equal(selected.ModelDownUntil[scoped]) ||
			modelFeedbackVersion(p.items[i], scoped) != modelFeedbackVersion(*selected, scoped)) {
			break
		}
		if scoped != "" {
			wasCooling := false
			if until, ok := p.items[i].ModelDownUntil[scoped]; ok && time.Now().Before(until) {
				wasCooling = true
			}
			// Model-scoped success: clear only this model's
			// cooldown/backoff/last-kind.
			if p.items[i].ModelDownUntil != nil {
				delete(p.items[i].ModelDownUntil, scoped)
				if len(p.items[i].ModelDownUntil) == 0 {
					p.items[i].ModelDownUntil = nil
				}
			}
			if p.items[i].ModelBackoff != nil {
				delete(p.items[i].ModelBackoff, scoped)
				if len(p.items[i].ModelBackoff) == 0 {
					p.items[i].ModelBackoff = nil
				}
			}
			if p.items[i].ModelLastKind != nil {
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
				p.items[i].LastError = ""
				p.items[i].LastKind = ""
				p.items[i].BackoffLevel = 0
			}
			clearModelRejection(&p.items[i], scoped, time.Now())
			rememberProvenModel(&p.items[i], model)
		} else {
			// Account-wide success: the account proved it can serve traffic.
			p.items[i].DownUntil = time.Time{}
			p.items[i].LastError = ""
			p.items[i].LastKind = ""
			p.items[i].BackoffLevel = 0
			p.items[i].ModelDownUntil = nil
			p.items[i].ModelBackoff = nil
			p.items[i].ModelLastKind = nil
		}
		p.stateCounter++
		p.items[i].StateVersion = p.stateCounter
		snapshot := p.items[i].clone()
		changed = &snapshot
		break
	}
	observer := p.observer
	p.mu.Unlock()
	if changed != nil && observer != nil {
		observer(*changed)
	}
}

// SetModelRouting replaces the aliases and allowed-model settings for an account.
func (p *Pool) SetModelRouting(id string, aliases map[string]string, enabled []string, restricted bool) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].ID != id {
			continue
		}
		if len(aliases) == 0 {
			p.items[i].ModelAliases = nil
		} else {
			p.items[i].ModelAliases = maps.Clone(aliases)
		}
		if len(enabled) == 0 {
			p.items[i].EnabledModels = nil
		} else {
			p.items[i].EnabledModels = append([]string(nil), enabled...)
		}
		p.items[i].ModelsRestricted = restricted
		return
	}
}

// SetDropSystemPrompt updates the request-sanitization flag without changing
// the account's routing or health state.
func (p *Pool) SetDropSystemPrompt(id string, drop bool) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].ID == id {
			p.items[i].DropSystemPrompt = drop
			return
		}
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
	for i := range p.items {
		if p.items[i].ID != id {
			continue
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
		return
	}
}

// Acquire reserves one in-flight slot for the account. Returns false when the
// id is unknown or MaxInFlight > 0 and the account is already at capacity.
func (p *Pool) Acquire(id string) bool {
	if p == nil || id == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.itemIndexLocked(id)
	if i < 0 || itemSaturated(p.items[i]) {
		return false
	}
	acquireItemLocked(&p.items[i], time.Now())
	return true
}

// acquireItemLocked is shared by all selectors. The caller holds p.mu and
// has already established that the item has room.
func acquireItemLocked(item *Item, now time.Time) {
	if item.InFlight == 0 {
		item.InFlightSince = now
	}
	item.InFlight++
}

func (p *Pool) itemIndexLocked(id string) int {
	for i := range p.items {
		if p.items[i].ID == id {
			return i
		}
	}
	return -1
}

// Release frees one in-flight slot. A removed account may still own slots;
// unknown IDs and already-idle accounts are a no-op.
func (p *Pool) Release(id string) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := p.itemIndexLocked(id); i >= 0 {
		item := &p.items[i]
		if item.InFlight > 0 {
			item.InFlight--
			if item.InFlight == 0 {
				item.InFlightSince = time.Time{}
			}
		}
		return
	}
	if slots, ok := p.detachedSlots[id]; ok {
		if slots.count == 1 {
			delete(p.detachedSlots, id)
		} else {
			slots.count--
			p.detachedSlots[id] = slots
		}
	}
}

func (p *Pool) SetRuntimeState(id, state string, nextRestartAt time.Time, backoffLevel int, lastError string) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].ID != id {
			continue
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
		return
	}
}

func (p *Pool) MergeModels(id string, models []string) {
	p.MergeModelsWithPricing(id, models, nil)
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
	for i := range p.items {
		if p.items[i].ID == id {
			p.items[i].NativeModels = copied
			return
		}
	}
}

// MergeModelsWithPricing replaces an account's cached catalog and records which
// of those models the provider prices at zero. A nil free list means the
// provider reported no pricing, which is treated as "nothing known is free"
// rather than "everything is free".
// MergeModelToolSupport replaces the account's negative tool-capability list
// from a successful catalog refresh. Only models whose catalog entry explicitly
// says tools are unsupported belong here; a nil list means "no negative fact"
// and routing stays fail-open.
func (p *Pool) MergeModelToolSupport(id string, noToolsModels []string) {
	if p == nil || id == "" {
		return
	}
	copied := make([]string, 0, len(noToolsModels))
	seen := map[string]struct{}{}
	for _, model := range noToolsModels {
		native := strings.TrimSpace(model)
		canonical := CanonicalModelID(native)
		if canonical == "" || canonical == "auto" || native == "" {
			continue
		}
		if _, ok := seen[canonical]; ok {
			continue
		}
		seen[canonical] = struct{}{}
		copied = append(copied, native)
	}
	if len(copied) == 0 {
		copied = nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].ID == id {
			p.items[i].NoToolsModels = copied
			return
		}
	}
}

func (p *Pool) MergeModelsWithPricing(id string, models, freeModels []string) {
	if p == nil || id == "" {
		return
	}
	copied := make([]string, 0, len(models))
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
		copied = append(copied, native)
	}
	free := make([]string, 0, len(freeModels))
	freeSeen := map[string]struct{}{}
	for _, model := range freeModels {
		native := strings.TrimSpace(model)
		canonical := CanonicalModelID(native)
		if canonical == "" || canonical == "auto" || native == "" {
			continue
		}
		if _, ok := freeSeen[canonical]; ok {
			continue
		}
		freeSeen[canonical] = struct{}{}
		free = append(free, native)
	}
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].ID == id {
			p.items[i].Models = copied
			p.items[i].FreeModels = free
			p.items[i].ModelsAt = now
			for model := range seen {
				clearModelRejection(&p.items[i], model, now)
			}
			return
		}
	}
}

// RemoveModel drops one public ID from a cached catalog and temporarily marks
// that canonical account/model route unavailable. Unknown catalogs would
// otherwise fail open and immediately reselect the explicitly rejected model.
func (p *Pool) RemoveModel(id, model string) {
	want := routeModel(model)
	if p == nil || id == "" || want == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].ID != id {
			continue
		}
		if p.items[i].Models != nil {
			next := make([]string, 0, len(p.items[i].Models))
			for _, existing := range p.items[i].Models {
				if CanonicalModelID(existing) != want {
					next = append(next, existing)
				}
			}
			p.items[i].Models = next
		}
		if p.items[i].FreeModels != nil {
			nextFree := make([]string, 0, len(p.items[i].FreeModels))
			for _, existing := range p.items[i].FreeModels {
				if CanonicalModelID(existing) != want {
					nextFree = append(nextFree, existing)
				}
			}
			p.items[i].FreeModels = nextFree
		}
		if p.items[i].NativeModels != nil {
			delete(p.items[i].NativeModels, want)
		}
		dropProvenModel(&p.items[i], want)
		// Force the manager to refresh this account's catalog on the next
		// request instead of trusting the now-mutated snapshot for the TTL.
		p.items[i].ModelsAt = time.Time{}
		p.stateCounter++
		recordModelRejection(&p.items[i], want, p.stateCounter, time.Now())
		return
	}
}

func (p *Pool) MergeQuota(id string, quota *QuotaSnapshot) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].ID == id {
			p.items[i].Quota = clonePoolQuota(quota)
			return
		}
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
		ready := !itemDown(item, now)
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

// clone makes a detached snapshot for readers and the persistence observer.
// In particular, cooldown maps and model slices can be changed in place
// under p.mu after the snapshot is returned. Nil catalogs mean unknown; a
// known empty catalog must stay non-nil while copying it.
func (item Item) clone() Item {
	out := item
	out.Ready = clonePoolValue(item.Ready)
	out.Hot = clonePoolValue(item.Hot)
	out.CreditFloor = clonePoolValue(item.CreditFloor)
	out.PercentFloor = clonePoolValue(item.PercentFloor)
	out.Quota = clonePoolQuota(item.Quota)
	out.Models = slices.Clone(item.Models)
	out.NativeModels = maps.Clone(item.NativeModels)
	out.FreeModels = slices.Clone(item.FreeModels)
	out.ProvenModels = slices.Clone(item.ProvenModels)
	out.ModelDownUntil = maps.Clone(item.ModelDownUntil)
	out.ModelBackoff = maps.Clone(item.ModelBackoff)
	out.ModelLastKind = maps.Clone(item.ModelLastKind)
	out.modelFeedback = maps.Clone(item.modelFeedback)
	out.ModelAliases = maps.Clone(item.ModelAliases)
	out.EnabledModels = slices.Clone(item.EnabledModels)
	return out
}

func clonePoolValue[T any](value *T) *T {
	if value == nil {
		return nil
	}
	out := *value
	return &out
}

func clonePoolQuota(quota *QuotaSnapshot) *QuotaSnapshot {
	out := clonePoolValue(quota)
	if out != nil {
		out.Windows = slices.Clone(quota.Windows)
		out.Packages = slices.Clone(quota.Packages)
		out.AddOnAvailable = clonePoolValue(quota.AddOnAvailable)
		out.ResourcePackageAvailable = clonePoolValue(quota.ResourcePackageAvailable)
	}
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
	item.Provider = NormalizeProviderFamily(item.Provider)
	item.Region = NormalizeRegion(item.Region)
	item = item.clone()
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].ID == item.ID {
			// Carry runtime state forward, but only when the caller did not
			// supply a value. Restoring persisted cooldowns needs to write
			// these fields; the old unconditional copy silently discarded
			// them.
			if item.DownUntil.IsZero() {
				item.DownUntil = p.items[i].DownUntil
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
			if len(item.ModelBackoff) == 0 && len(p.items[i].ModelBackoff) > 0 {
				item.ModelBackoff = p.items[i].ModelBackoff
			}
			if len(item.ModelLastKind) == 0 && len(p.items[i].ModelLastKind) > 0 {
				item.ModelLastKind = p.items[i].ModelLastKind
			}
			if len(item.modelFeedback) == 0 && len(p.items[i].modelFeedback) > 0 {
				item.modelFeedback = maps.Clone(p.items[i].modelFeedback)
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
			// In-flight state belongs to the request path, not the runtime
			// snapshot being upserted.
			item.InFlight = p.items[i].InFlight
			item.InFlightSince = p.items[i].InFlightSince
			if item.Quota == nil {
				item.Quota = p.items[i].Quota
			}
			if item.Models == nil {
				item.Models = p.items[i].Models
				item.ModelsAt = p.items[i].ModelsAt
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
			if item.ModelAliases == nil {
				item.ModelAliases = p.items[i].ModelAliases
			}
			if item.EnabledModels == nil && !item.ModelsRestricted {
				item.EnabledModels = p.items[i].EnabledModels
				item.ModelsRestricted = p.items[i].ModelsRestricted
			}
			p.items[i] = item
			return
		}
	}
	if slots, ok := p.detachedSlots[item.ID]; ok {
		item.InFlight, item.InFlightSince = slots.count, slots.since
		delete(p.detachedSlots, item.ID)
	}
	p.items = append(p.items, item)
}

func (p *Pool) Remove(id string) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].ID != id {
			continue
		}
		if item := p.items[i]; item.InFlight > 0 {
			if p.detachedSlots == nil {
				p.detachedSlots = make(map[string]inFlightSlots)
			}
			p.detachedSlots[id] = inFlightSlots{count: item.InFlight, since: item.InFlightSince}
		}
		// The rotation cursor stores the previous pick's ID, so a removed
		// account is skipped naturally; only a cursor pointing at it needs
		// clearing.
		p.items = slices.Delete(p.items, i, i+1)
		p.dropRotationCursor(id)
		return
	}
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

// RoutableItems returns a snapshot of accounts that can currently serve the
// route. Unlike PickRoute it never touches rotation cursors, region latches,
// or weight counters, so diagnostic probes cannot skew live scheduling.
func (p *Pool) RoutableItems(q RouteQuery) []Item {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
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
		if itemDown(item, now) || itemModelDown(item, q, now) || itemSaturated(item) {
			continue
		}
		items = append(items, item.clone())
	}
	return items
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
