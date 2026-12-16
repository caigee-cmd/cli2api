package executor

import (
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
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
	LastError    string
	LastKind     string
	Ready        *bool
	Hot          *bool
	InFlight     int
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
	// DropSystemPrompt mirrors the stored account flag so the executor can
	// sanitize requests per account without a store lookup per chat.
	DropSystemPrompt bool
	// NoCooldown is pool mode: MarkClassified records the failure but does not
	// write a cooldown for transient kinds, so the account stays in rotation.
	NoCooldown bool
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
	return NormalizeRegion(item.Region)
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
// the client's public name. "auto" may expand to the first catalog model when
// the account does not advertise auto itself.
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
	if itemHasCatalogModel(item, "auto") || itemHasProvenModel(item, "auto") {
		return "auto"
	}
	for _, model := range item.Models {
		if native := strings.TrimSpace(model); native != "" {
			return native
		}
	}
	return strings.TrimSpace(publicModel)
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
	if !routeBaseMatches(item, q) {
		return false
	}
	resolved, ok := routeResolvedModel(item, q)
	return ok && itemHasModel(item, resolved)
}

func routeHintMatches(item Item, q RouteQuery) bool {
	if !routeBaseMatches(item, q) {
		return false
	}
	resolved, ok := routeResolvedModel(item, q)
	return ok && itemCouldServeModel(item, resolved)
}

type Pool struct {
	mu    sync.Mutex
	items []Item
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
	// stateCounter is the monotonic source for Item.StateVersion. Bumped
	// under p.mu on every persistable mutation, so the version stamped onto
	// a snapshot reflects its true production order even though the observer
	// runs after the lock is released.
	stateCounter uint64
	observer     PoolObserver
	// catalogGeneration bumps whenever any account's L0 catalog is written or
	// expired. Display projections memoize against this, not a wall-clock TTL.
	catalogGeneration atomic.Uint64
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
			p.items[i].CreditFloor = floor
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
			p.items[i].PercentFloor = floor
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

// LenRoute counts the candidate set for one route query, so retry attempts
// match the current pool instead of every registered account.
// ReadyItems returns ready accounts for a route without moving a cursor.
func (p *Pool) ReadyItems(q RouteQuery) []Item {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if p.effectiveRoutingStrategy(q) == RoutingStrategyFEFO {
		q.fefoNow = now
	}
	q.creditFloorDefault = p.defaultCreditFloor
	q.percentFloorDefault = p.defaultPercentFloor
	out := make([]Item, 0)
	for _, item := range p.items {
		if routeMatches(item, q) && !itemDown(item, now) && !itemModelDown(item, q, now) && !itemSaturated(item) {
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

func (p *Pool) LenRoute(q RouteQuery) int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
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
	now := time.Now()
	if p.effectiveRoutingStrategy(q) == RoutingStrategyFEFO {
		q.fefoNow = now
	}
	q.creditFloorDefault = p.defaultCreditFloor
	q.percentFloorDefault = p.defaultPercentFloor
	for _, item := range p.items {
		if routeMatches(item, q) && !itemDown(item, now) && !itemModelDown(item, q, now) && !itemSaturated(item) {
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
	for i := range p.items {
		if p.items[i].ID == id {
			return cooldownModelKey(AccountModelID(p.items[i], publicModel))
		}
	}
	return publicModel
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
	item, ok := p.pickRouteLocked(q)
	if !ok {
		return Item{}, false
	}
	return item.clone(), true
}

func (p *Pool) pickRouteLocked(q RouteQuery) (Item, bool) {
	now := time.Now()
	strategy := p.effectiveRoutingStrategy(q)
	if strategy == RoutingStrategyFEFO {
		q.fefoNow = now
	}
	q.creditFloorDefault = p.defaultCreditFloor
	q.percentFloorDefault = p.defaultPercentFloor
	// One pass over the pool: routeMatches is the expensive predicate
	// (provider/region/model/quota/cooldown), so do not build an index slice
	// and then walk it again just to test readiness.
	available := make([]Item, 0, len(p.items))
	for _, item := range p.items {
		if !routeMatches(item, q) {
			continue
		}
		if !itemDown(item, now) && !itemModelDown(item, q, now) && !itemSaturated(item) {
			available = append(available, item)
		}
	}
	if q.PreferAccount != "" {
		var pinned *Item
		for i := range p.items {
			if p.items[i].ID != q.PreferAccount {
				continue
			}
			copy := p.items[i]
			pinned = &copy
			break
		}
		if pinned != nil {
			if _, skip := q.Excluded[pinned.ID]; !skip {
				if routeModel(q.PublicModel) != "" && !itemCouldServeModel(*pinned, effectiveModel(*pinned, q)) {
					return Item{}, false
				}
				if routeMatches(*pinned, q) && !itemDown(*pinned, now) &&
					!itemModelDown(*pinned, q, now) && !itemSaturated(*pinned) {
					return *pinned, true
				}
			}
		}
		// Historical Qoder clients may pin an unknown account label; fall back
		// to normal scheduling like the pre-provider pool did. A cooling pin
		// sticky-escapes among eligible accounts that still serve the model.
	}
	// Candidates that are ready right now. Sorted by ID so the rotation
	// cursor can resume from the previous pick even as the set changes.
	if len(available) == 0 {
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
			if !itemDown(item, now) && !itemModelDown(item, q, now) {
				// Saturated only — skip; not a candidate for the retry hint.
				continue
			}
			if !found || resumeAt(item, q).Before(resumeAt(best, q)) {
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
	if strategy == AggregationStrategyPriority && q.PriorityResolver != nil {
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
	if q.RegionFilter == "" && q.ModelResolver == nil && !crossProviderCandidates(available) && !isQuotaRoutingStrategy(strategy) {
		if previous, ok := p.lastRegion[key]; ok {
			// The latch is a hint, not a commitment: the pool can change
			// underneath it. Keep the remembered region only while it still
			// carries a fair share of the route; a latch left far behind by
			// a bulk pool change is dropped so the route re-seats below.
			if subset := inRegion(available, previous); len(subset) > 0 && !regionLatchStale(len(subset), available) {
				available = subset
			} else {
				delete(p.lastRegion, key)
			}
		}
		if _, ok := p.lastRegion[key]; !ok {
			if preferred := largestRegion(available); preferred != "" {
				p.lastRegion[key] = preferred
				if subset := inRegion(available, preferred); len(subset) > 0 {
					available = subset
				}
			}
		}
	} else {
		p.lastRegion[key] = itemRegion(available[0])
	}
	if strategy == RoutingStrategyFEFO {
		available = fefoCandidates(available, q.PublicModel, now, q.ModelResolver)
	}
	// Priority order always uses the highest-priority available member; on
	// failure the route loop excludes it and the next retry takes the next one.
	if strategy == AggregationStrategyPriority {
		picked := available[0]
		p.lastPicked[key] = picked.ID
		p.lastRegion[key] = itemRegion(picked)
		return picked, true
	}
	if strategy == RoutingStrategyLeastQuotaFirst || strategy == RoutingStrategyMostQuotaFirst {
		picked := pickQuotaStrategy(available, strategy == RoutingStrategyMostQuotaFirst, p.lastPicked[key])
		p.lastPicked[key] = picked.ID
		p.lastRegion[key] = itemRegion(picked)
		return picked, true
	}
	if strategy == RoutingStrategyFillFirst {
		picked := pickFillFirstWithWeight(available, q)
		p.lastPicked[key] = picked.ID
		p.lastRegion[key] = itemRegion(picked)
		return picked, true
	}
	if strategy == RoutingStrategyWeightedRoundRobin {
		weighted, ok := p.pickWeighted(available, key, q)
		if !ok {
			picked := available[successorIndex(available, p.lastPicked[key])]
			p.lastPicked[key] = picked.ID
			p.lastRegion[key] = itemRegion(picked)
			return picked, true
		}
		// Differentiated weights: smooth weighted round-robin keeps the load
		// proportional without bursting one high-weight account first.
		p.lastPicked[key] = weighted.ID
		p.lastRegion[key] = itemRegion(weighted)
		return weighted, true
	}
	picked := available[successorIndex(available, p.lastPicked[key])]
	p.lastPicked[key] = picked.ID
	p.lastRegion[key] = itemRegion(picked)
	return picked, true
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

// pickWeighted runs smooth weighted round-robin when candidates have differing
// weights. It reports false when every candidate shares one weight, which
// leaves plain round-robin in charge: with a uniform pool the two are
// equivalent, and the ID cursor is what keeps rotation stable across a
// changing candidate set.
func (p *Pool) pickWeighted(available []Item, key string, q RouteQuery) (Item, bool) {
	total := int64(0)
	uniform := true
	first := routeItemWeight(available[0], q)
	for _, item := range available {
		weight := int64(routeItemWeight(item, q))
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
	for i := range available {
		current := p.weightCounter[key][available[i].ID] + int64(routeItemWeight(available[i], q))
		p.weightCounter[key][available[i].ID] = current
		if best < 0 || current > bestCurrent {
			best = i
			bestCurrent = current
		}
	}
	if best < 0 {
		return Item{}, false
	}
	p.weightCounter[key][available[best].ID] -= total
	return available[best], true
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
func itemModelDown(item Item, q RouteQuery, now time.Time) bool {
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
		// repeat. Account-wide LastKind covers account-scoped failures.
		//
		// Auth, quota, and worker readiness stay account-wide; every other
		// failure that names a model is scoped to that model. A 5xx or timeout
		// on one model must not park the account for the models that still
		// work.
		model := cooldownModelKey(c.Model)
		if !modelScopedCooldown(c.Kind) {
			model = ""
		}
		var prevKind string
		source := normalizeCooldownSource(c.Source)
		if model != "" {
			if p.items[i].ModelLastKind != nil {
				prevKind = p.items[i].ModelLastKind[model]
			}
		} else if source == CooldownSourceGateway {
			prevKind = p.items[i].GatewayKind
		} else {
			prevKind = p.items[i].UpstreamKind
		}
		if prevKind == "" {
			// Items built by older paths / tests only carried LastKind.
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
		if c.Cooldown > 0 && !(p.items[i].NoCooldown && poolModeSkipsCooldown(c.Kind)) {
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
				// Scope to one model: a 5xx or rate limit on glm-5.3 must not
				// take the account offline for deepseek-v4-flash.
				setModelCooldownSource(&p.items[i], model, source, until)
			} else {
				setAccountCooldownSource(&p.items[i], source, until)
				if source == CooldownSourceGateway {
					p.items[i].GatewayKind = c.Kind
				} else {
					p.items[i].UpstreamKind = c.Kind
				}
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

// ClearAccountQuotaCooldown drops an account-wide upstream quota cooldown
// without touching the gateway clock or model-scoped capacity 429s. Used when
// a later quota probe shows remaining usage, so the account can route again
// before the quota deadline expires even if a local gateway timeout or
// not-ready gate is also cooling the account.
func (p *Pool) ClearAccountQuotaCooldown(id string) {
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
		if it.UpstreamDownUntil.IsZero() && it.GatewayDownUntil.IsZero() && it.DownUntil.IsZero() {
			p.mu.Unlock()
			return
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
			return
		}
		kind := it.UpstreamKind
		if kind == "" {
			kind = it.LastKind
		}
		if kind != "" && kind != KindQuota {
			p.mu.Unlock()
			return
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
		snapshot := it.clone()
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
	for i := range p.items {
		if p.items[i].ID != id {
			continue
		}
		if scoped := cooldownModelKey(model); scoped != "" {
			clearModelCooldown(&p.items[i], scoped)
			delete(p.items[i].ModelBackoff, scoped)
			if len(p.items[i].ModelBackoff) == 0 {
				p.items[i].ModelBackoff = nil
			}
			delete(p.items[i].ModelLastKind, scoped)
			if len(p.items[i].ModelLastKind) == 0 {
				p.items[i].ModelLastKind = nil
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
		snapshot := p.items[i].clone()
		changed = &snapshot
		break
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
	for i := range p.items {
		if p.items[i].ID != id {
			continue
		}
		stateChanged := false
		scoped := cooldownModelKey(model)
		if scoped != "" {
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
				delete(p.items[i].ModelBackoff, scoped)
				if len(p.items[i].ModelBackoff) == 0 {
					p.items[i].ModelBackoff = nil
				}
			}
			if _, ok := p.items[i].ModelLastKind[scoped]; ok {
				stateChanged = true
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
			snapshot := p.items[i].clone()
			changed = &snapshot
		}
		break
	}
	observer := p.observer
	p.mu.Unlock()
	if changed != nil && observer != nil {
		observer(*changed)
	}
}

// SetDropSystemPrompt updates only the request-sanitization flag on a live
// item. Routing and runtime state stay untouched so the change applies to the
// next request without disturbing cooldowns or health.
func (p *Pool) SetModelRouting(id string, enabled []string, restricted bool) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].ID != id {
			continue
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
	for i := range p.items {
		if p.items[i].ID == id {
			p.items[i].NoCooldown = noCooldown
			found = true
			break
		}
	}
	p.mu.Unlock()
	if found && noCooldown {
		p.ClearCooldown(id, "")
	}
}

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
	for i := range p.items {
		if p.items[i].ID != id {
			continue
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
	return false
}

// Release frees one in-flight slot. Unknown ids are a no-op; the counter
// never goes below zero.
func (p *Pool) Release(id string) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.items {
		if p.items[i].ID != id {
			continue
		}
		if p.items[i].InFlight > 0 {
			p.items[i].InFlight--
			if p.items[i].InFlight == 0 {
				p.items[i].InFlightSince = time.Time{}
			}
		}
		return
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
	for i := range p.items {
		if p.items[i].ID == id {
			p.items[i].NativeModels = copied
			return
		}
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
		if canonical == "" || canonical == "auto" {
			continue
		}
		model.PublicModel = public
		model.NativeModel = native
		model.DisplayName = display
		copied = append(copied, model)
		for _, spelling := range []string{public, native, display} {
			spelling = strings.TrimSpace(spelling)
			key := CanonicalModelID(spelling)
			if spelling == "" || key == "" || key == "auto" {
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
	for i := range p.items {
		if p.items[i].ID != id {
			continue
		}
		p.items[i].Catalog = copied
		p.items[i].CatalogClientVersion = strings.TrimSpace(clientVersion)
		p.items[i].CatalogVersionChannel = strings.TrimSpace(versionChannel)
		p.items[i].Models = ids
		p.items[i].FreeModels = free
		p.items[i].ModelsAt = time.Now()
		p.catalogGeneration.Add(1)
		return
	}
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
			p.items[i].Quota = quota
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
		delete(item.ModelDownUntil, model)
		if len(item.ModelDownUntil) == 0 {
			item.ModelDownUntil = nil
		}
		return
	}
	if item.ModelDownUntil == nil {
		item.ModelDownUntil = map[string]time.Time{}
	}
	item.ModelDownUntil[model] = until
}

func setModelCooldownSource(item *Item, model, source string, until time.Time) {
	if item == nil || model == "" {
		return
	}
	if source == CooldownSourceGateway {
		if item.ModelGatewayDownUntil == nil {
			item.ModelGatewayDownUntil = map[string]time.Time{}
		}
		item.ModelGatewayDownUntil[model] = until
	} else {
		if item.ModelUpstreamDownUntil == nil {
			item.ModelUpstreamDownUntil = map[string]time.Time{}
		}
		item.ModelUpstreamDownUntil[model] = until
	}
	syncModelDownUntil(item, model)
}

func clearModelCooldown(item *Item, model string) {
	if item == nil || model == "" {
		return
	}
	delete(item.ModelUpstreamDownUntil, model)
	if len(item.ModelUpstreamDownUntil) == 0 {
		item.ModelUpstreamDownUntil = nil
	}
	delete(item.ModelGatewayDownUntil, model)
	if len(item.ModelGatewayDownUntil) == 0 {
		item.ModelGatewayDownUntil = nil
	}
	syncModelDownUntil(item, model)
}

// clone returns a copy of item whose mutable reference fields no longer
// alias the live pool entry. The persistence observer hands the snapshot
// to an async drainer that reads ModelDownUntil/ModelBackoff/Models/Quota
// off the pool lock; without a deep copy those maps and slices race
// against MarkClassified/MergeModels mutations. PickRoute/ByID also return
// clones so callers that inspect an item after the lock is released cannot
// trip a concurrent map read/write.
func (item Item) clone() Item {
	out := item
	if item.ModelDownUntil != nil {
		out.ModelDownUntil = make(map[string]time.Time, len(item.ModelDownUntil))
		for k, v := range item.ModelDownUntil {
			out.ModelDownUntil[k] = v
		}
	}
	if item.ModelUpstreamDownUntil != nil {
		out.ModelUpstreamDownUntil = make(map[string]time.Time, len(item.ModelUpstreamDownUntil))
		for k, v := range item.ModelUpstreamDownUntil {
			out.ModelUpstreamDownUntil[k] = v
		}
	}
	if item.ModelGatewayDownUntil != nil {
		out.ModelGatewayDownUntil = make(map[string]time.Time, len(item.ModelGatewayDownUntil))
		for k, v := range item.ModelGatewayDownUntil {
			out.ModelGatewayDownUntil[k] = v
		}
	}
	if item.ModelBackoff != nil {
		out.ModelBackoff = make(map[string]int, len(item.ModelBackoff))
		for k, v := range item.ModelBackoff {
			out.ModelBackoff[k] = v
		}
	}
	if item.ModelLastKind != nil {
		out.ModelLastKind = make(map[string]string, len(item.ModelLastKind))
		for k, v := range item.ModelLastKind {
			out.ModelLastKind[k] = v
		}
	}
	if item.Models != nil {
		out.Models = append([]string(nil), item.Models...)
	}
	if item.ProvenModels != nil {
		out.ProvenModels = append([]string(nil), item.ProvenModels...)
	}
	if item.NativeModels != nil {
		out.NativeModels = make(map[string]string, len(item.NativeModels))
		for k, v := range item.NativeModels {
			out.NativeModels[k] = v
		}
	}
	if item.FreeModels != nil {
		out.FreeModels = append([]string(nil), item.FreeModels...)
	}
	if item.EnabledModels != nil {
		out.EnabledModels = append([]string(nil), item.EnabledModels...)
	}
	if item.Quota != nil {
		q := *item.Quota
		out.Quota = &q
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
			return
		}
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
		// The rotation cursor stores the previous pick's ID, so a removed
		// account is skipped naturally; only a cursor pointing at it needs
		// clearing.
		p.items = append(p.items[:i], p.items[i+1:]...)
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
