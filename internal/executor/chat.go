package executor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/admission"
	"github.com/caigee-cmd/cli2api/internal/core/engine"
	corestream "github.com/caigee-cmd/cli2api/internal/core/stream"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type providerRegistry = providers.Registry

type AttemptHook func(accounts.RequestAttempt)

type ChatExecutor struct {
	Pool      *Pool
	WorkerKey string
	// WorkerKeySource, when set, supplies the live key shared by executor copies.
	WorkerKeySource func() string
	HTTPClient      *http.Client
	Providers       *providerRegistry
	OnAttempt       AttemptHook
	MaxAttempts     int
	SessionAffinity *SessionAffinity
	// StreamFirstByte and StreamIdle are the cross-provider stream safety
	// envelope. Zero disables the corresponding guard (tests and embedders),
	// while NewChatExecutor fills them from the shared provider defaults.
	StreamFirstByte  time.Duration
	StreamIdle       time.Duration
	NonStreamTimeout time.Duration
	// RetryPolicy caps peer hops per failure kind. Zero fields use DefaultRetryPolicy.
	RetryPolicy RetryPolicy
	// RouteWallClock caps the whole failover walk. Zero derives from StreamFirstByte.
	RouteWallClock time.Duration
	// Reliability, when set, carries the live retry / wall-clock shared by
	// executor copies. App installs one pointer on the constructed executor so
	// console changes reach the value copy the gateway serves from.
	Reliability *ReliabilityState
	// OnInFlightAcquire/Release mirror Pool.Acquire/Release onto RequestRecorder
	// open-request tracking (same plane as recent_completions). Optional.
	OnInFlightAcquire func(requestID, accountID string)
	OnInFlightRelease func(requestID, accountID string)
	// CatalogRefresher, when set, synchronously refreshes the model catalog of
	// the named accounts. The route loop calls it once after an explicit model
	// miss and re-picks, so a model added upstream within the catalog TTL is not
	// reported as model_not_available on the first request.
	CatalogRefresher func(ctx context.Context, accountIDs []string)
	// Admission is retained for source compatibility with older wiring and is
	// intentionally ignored for concurrency. Account MaxInFlight in Pool is the
	// sole request concurrency limit.
	Admission *admission.Controller
}

// lazyCatalogRefresh coordinates one forced catalog refresh per logical model
// across concurrent requests. Without the gate a client retrying a typo'd
// model would make every request probe every account.
var (
	lazyCatalogRefreshMu sync.Mutex
	lazyCatalogRefreshAt = map[string]time.Time{}
)

const lazyCatalogRefreshInterval = 30 * time.Second

func allowLazyCatalogRefresh(model, provider, region string) bool {
	key := model + "\x00" + provider + "\x00" + region
	now := time.Now()
	lazyCatalogRefreshMu.Lock()
	defer lazyCatalogRefreshMu.Unlock()
	if last, ok := lazyCatalogRefreshAt[key]; ok && now.Sub(last) < lazyCatalogRefreshInterval {
		return false
	}
	lazyCatalogRefreshAt[key] = now
	return true
}

type ChatResult struct {
	Model            string
	Content          string
	Refusal          string
	Reasoning        string
	ToolCalls        json.RawMessage
	FinishReason     string
	PromptTokens     int
	CompletionTokens int
	CacheReadTokens  *int
	CacheWriteTokens *int
	CachedTokens     *int
	UsageSource      string
	Credits          *float64
	ConsumedCredits  *float64
	AccountID        string
	Provider         string
	AttemptCount     int
	RawNote          string
	Routing          string
	ReasoningLevel   string
	// NativeAnthropicJSON is the upstream Anthropic message body returned by a
	// native non-streaming attempt. Empty means the normal ChatOutcome path.
	NativeAnthropicJSON json.RawMessage
	// NativeChatJSON is the upstream chat.completion body returned by a native
	// non-streaming OpenAI attempt. Empty means the normal ChatOutcome path.
	NativeChatJSON json.RawMessage
}

type StreamResult struct {
	Response  *http.Response
	AccountID string
	// PoolAccountID is the pool routing key for AccountID. A worker may
	// rewrite the response account label, but session affinity and cooldown
	// bookkeeping must always address the pool item.
	PoolAccountID string
	Provider      string
	// AttemptedModel is the concrete provider model used by the successful
	// attempt. Late stream failures happen after chat dispatch has returned, so
	// gateway bookkeeping cannot recover this from an aggregate public model.
	AttemptedModel string
	// UsageSource labels streamed usage frames that carry accounting but omit
	// source. Empty preserves sourceless (e.g. locally estimated) usage.
	UsageSource      string
	AttemptCount     int
	TTFBMs           int
	Routing          string
	ReasoningLevel   string
	OutputTokenLimit *providers.OutputTokenLimit
	// NativeResponses marks the body as an upstream OpenAI Responses SSE stream
	// that /v1/responses can relay verbatim instead of translating.
	NativeResponses bool
	// NativeAnthropic marks the body as an upstream Anthropic SSE stream that
	// /v1/messages can relay verbatim instead of translating through chat.
	NativeAnthropic bool
	// StreamFormat is the SSE dialect of Response.Body when not using a Native*
	// flag. Empty means OpenAI chat-completions deltas. "anthropic" means the
	// body is already Anthropic Messages SSE (single-hop for /v1/messages;
	// /v1/chat/completions converts once via translate.AnthropicSSEToOpenAIChat).
	StreamFormat string
}

type NativeResponseResult struct {
	Response       json.RawMessage
	AccountID      string
	Provider       string
	AttemptCount   int
	Routing        string
	ReasoningLevel string
	FinishReason   string
	PromptTokens   *int
	OutputTokens   *int
	CachedTokens   *int
}

// WithRequestID stores the request id on ctx for logging and for engine.Select /
// prepare seams (CLI2API_ENGINE_PCT hashing).
func WithRequestID(ctx context.Context, id string) context.Context {
	return engine.WithRequestID(ctx, id)
}

func RequestIDFromContext(ctx context.Context) string {
	return engine.RequestIDFromContext(ctx)
}

type allowedProvidersKey struct{}

func WithAllowedProviders(ctx context.Context, providers []string) context.Context {
	if len(providers) == 0 {
		return ctx
	}
	copied := append([]string{}, providers...)
	return context.WithValue(ctx, allowedProvidersKey{}, copied)
}

func allowedProvidersFrom(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	providers, _ := ctx.Value(allowedProvidersKey{}).([]string)
	return providers
}

type regionFilterKey struct{}

func WithRegionFilter(ctx context.Context, region string) context.Context {
	if strings.TrimSpace(region) == "" {
		return ctx
	}
	return context.WithValue(ctx, regionFilterKey{}, region)
}

func regionFilterFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	region, _ := ctx.Value(regionFilterKey{}).(string)
	return region
}

func requestContextDone(ctx context.Context, err error) bool {
	if ctx == nil || err == nil || ctx.Err() == nil {
		return false
	}
	// Only the caller's own context can turn an error into a cancellation.
	// A bare context.DeadlineExceeded may belong to a per-attempt deadline
	// (head, first event, non-stream total); that is an upstream hang and
	// must fail over rather than be reported as the client giving up.
	return errors.Is(err, ctx.Err())
}

const (
	routingPool         = "pool"
	routingPin          = "pin"
	routingSticky       = "sticky"
	routingStickyEscape = "sticky_escape"
)

// maxWorkerResponseBytes caps a fully buffered worker response. Non-stream
// completions are decoded from a single []byte; without a limit one inflated
// upstream payload could pin unbounded memory per in-flight request. 64 MiB
// matches translate.MaxCollectedResponseBytes used by the other collectors.
const maxWorkerResponseBytes = 64 << 20

type routingPlan struct {
	Source       string
	SessionKey   string
	BoundAccount string
	PublicModel  string
	// ProviderScoped records that the caller explicitly selected one upstream
	// provider. A bare cross-provider model can still carry a provider filter
	// after session affinity is resolved, but that filter is an internal hint
	// and must not stop quota failover to another provider.
	ProviderScoped bool
	// agg is the immutable aggregate plan for this request, used only to label
	// why a sticky pin was overridden by canvas priority. Nil for plain routes.
	agg *AggregatePlan
}

func (e ChatExecutor) bindSession(plan routingPlan, accountID string) {
	if plan.Source == routingPin || plan.SessionKey == "" || e.SessionAffinity == nil {
		return
	}
	e.SessionAffinity.Bind(plan.SessionKey, accountID)
}

func (e ChatExecutor) observeRouting(plan *routingPlan, accountID string) {
	if plan == nil || plan.Source != routingSticky || plan.BoundAccount == "" {
		return
	}
	if strings.TrimSpace(accountID) == plan.BoundAccount {
		return
	}
	plan.Source = routingStickyEscape
	if e.SessionAffinity != nil {
		e.SessionAffinity.RecordEscape(e.stickyEscapeReason(plan, accountID))
	}
}

func (e ChatExecutor) stickyEscapeReason(plan *routingPlan, pickedID string) string {
	if plan == nil || e.Pool == nil {
		return "upstream_failover"
	}
	item, ok := e.Pool.ByID(plan.BoundAccount)
	if !ok {
		return "account_missing"
	}
	if item.Ready != nil && !*item.Ready {
		return "not_ready"
	}
	if !item.DownUntil.IsZero() && time.Now().Before(item.DownUntil) {
		return "account_cooldown"
	}
	model := accounts.CanonicalModelID(plan.PublicModel)
	if model != "auto" {
		if until, ok := item.ModelDownUntil[model]; ok && time.Now().Before(until) {
			return "model_cooldown"
		}
	}
	if item.MaxInFlight > 0 && item.InFlight >= item.MaxInFlight {
		return "concurrency_saturated"
	}
	// The bound account is healthy, so the switch is order enforcement rather
	// than an upstream failure: a higher-priority canvas seat won the pick.
	if reason, ok := e.priorityPreemptReason(plan, pickedID); ok {
		return reason
	}
	return "upstream_failover"
}

// priorityPreemptReason reports whether a sticky pin was overridden because the
// actually picked account belongs to a higher-priority canvas tier than the
// bound account. It returns ("", false) for non-priority routes, missing plan
// data, or when the bound account is itself the higher tier (a normal failover).
func (e ChatExecutor) priorityPreemptReason(plan *routingPlan, pickedID string) (string, bool) {
	if plan == nil || plan.agg == nil || strings.TrimSpace(pickedID) == "" || e.Pool == nil {
		return "", false
	}
	if e.effectivePlanStrategy(plan.agg) != accounts.AggregationPriority {
		return "", false
	}
	bound, okBound := e.Pool.ByID(plan.BoundAccount)
	picked, okPicked := e.Pool.ByID(pickedID)
	if !okBound || !okPicked {
		return "", false
	}
	boundPriority, okBoundP := plan.agg.Priority(bound)
	pickedPriority, okPickedP := plan.agg.Priority(picked)
	if !okBoundP || !okPickedP || pickedPriority >= boundPriority {
		return "", false
	}
	return "priority_preempted", true
}

// CommitSession binds a successfully completed stream. The executor cannot know
// whether an SSE response reached [DONE], so the relay calls this only after it
// has finished without an upstream or client error.
func (e ChatExecutor) CommitSession(ctx context.Context, req translate.ChatRequest, routing, accountID string) {
	if routing == routingPin || e.SessionAffinity == nil {
		return
	}
	e.SessionAffinity.Bind(resolveSessionKey(ctx, req), accountID)
}

func itemProvider(item Item) string {
	return accounts.NormalizeProviderFamily(item.Provider)
}

// stickyAccountCanServeModel keeps a bound cooling empty-catalog account on
// the same model so regional escape still works, but does not let that
// unknown catalog pin a later, different model (Devin → Deepseek compact).
func stickyAccountCanServeModel(item Item, publicModel string) bool {
	if item.Models != nil {
		return ItemCouldServeModel(item, publicModel)
	}
	if strings.TrimSpace(publicModel) == "" {
		return true
	}
	if len(item.ProvenModels) == 0 {
		return true
	}
	probe := item
	probe.Models = []string{}
	return ItemCouldServeModel(probe, publicModel)
}

func (e ChatExecutor) prepareRouting(ctx context.Context, prefer, providerFilter string, req translate.ChatRequest, plan *AggregatePlan) (string, string, string, routingPlan) {
	prefer = strings.TrimSpace(prefer)
	providerFilter = strings.ToLower(strings.TrimSpace(providerFilter))
	providerScoped, scopeKnown := providerScopeFromContext(ctx)
	if !scopeKnown {
		// Direct executor callers have no Prepare context; a non-empty
		// providerFilter is their explicit scope.
		providerScoped = providerFilter != ""
	}
	publicModel := req.Model
	if prefer != "" {
		return prefer, providerFilter, "", routingPlan{Source: routingPin, PublicModel: publicModel, ProviderScoped: providerScoped}
	}

	planRoute := routingPlan{Source: routingPool, SessionKey: resolveSessionKey(ctx, req), PublicModel: publicModel, agg: plan}
	if planRoute.SessionKey == "" || e.SessionAffinity == nil || e.Pool == nil {
		return "", providerFilter, "", planRoute
	}
	accountID, ok := e.SessionAffinity.Get(planRoute.SessionKey)
	if !ok {
		return "", providerFilter, "", planRoute
	}
	item, ok := e.Pool.ByID(accountID)
	if !ok {
		e.SessionAffinity.RecordEscape("account_missing")
		e.SessionAffinity.Forget(planRoute.SessionKey)
		return "", providerFilter, "", planRoute
	}
	if providerFilter != "" && providerFilter != itemProvider(item) {
		e.SessionAffinity.RecordEscape("provider_mismatch")
		return "", providerFilter, "", planRoute
	}
	regionFilter := regionFilterFromContext(ctx)
	if regionFilter == "" && providerFilter != "" {
		if granted, narrowed := keyGrantedSingleRegion(providerFilter, allowedProvidersFrom(ctx)); narrowed {
			regionFilter = granted
		}
	}
	if regionFilter != "" && accounts.NormalizeRegion(item.Region) != regionFilter {
		e.SessionAffinity.RecordEscape("region_mismatch")
		return "", providerFilter, "", planRoute
	}
	if !accounts.ProviderRegionAllowed(itemProvider(item), accounts.NormalizeRegion(item.Region), allowedProvidersFrom(ctx)) {
		e.SessionAffinity.RecordEscape("provider_not_allowed")
		return "", providerFilter, "", planRoute
	}
	if plan != nil {
		if !plan.CanServeAccount(item) {
			e.SessionAffinity.RecordEscape("model_unavailable")
			return "", providerFilter, "", planRoute
		}
	} else if !stickyAccountCanServeModel(item, publicModel) {
		e.SessionAffinity.RecordEscape("model_unavailable")
		return "", providerFilter, "", planRoute
	}
	return item.ID, itemProvider(item), accounts.NormalizeRegion(item.Region), routingPlan{
		Source: routingSticky, SessionKey: planRoute.SessionKey, BoundAccount: item.ID, PublicModel: publicModel,
		ProviderScoped: providerScoped, agg: plan,
	}
}

func NewChatExecutor(pool *Pool, workerKey string) ChatExecutor {
	if pool == nil {
		pool = NewPool(nil, nil)
	}
	return ChatExecutor{
		Pool:      pool,
		WorkerKey: strings.TrimSpace(workerKey),
		// Zero means "every eligible account": the attempt loop is bounded by
		// the candidate set, not by a fixed retry budget. A positive value is an
		// explicit operator cap. Failover still stops early when the error is
		// classified as non-retryable (invalid request, client cancellation).
		MaxAttempts:      0,
		SessionAffinity:  NewSessionAffinity(defaultSessionAffinityTTL, defaultSessionAffinityCapacity),
		StreamFirstByte:  providers.ResolveStreamFirstByteTimeout(),
		StreamIdle:       providers.ResolveStreamIdleTimeout(),
		NonStreamTimeout: providers.ResolveNonStreamTimeout(),
		HTTPClient:       newExecutorHTTPClient(),
	}
}

// newExecutorHTTPClient keeps a warm connection pool for worker and in-process
// upstream hops. Go's default MaxIdleConnsPerHost is 2; a personal multi-account
// gateway otherwise opens a new TCP/TLS session on almost every concurrent turn.
func newExecutorHTTPClient() *http.Client {
	return providers.NewHTTPClient(0)
}

// capacityError reports the pick result for a route whose accounts all sit
// at their concurrency cap.
func capacityError(err error) bool {
	var execution *ExecutionError
	if !errors.As(err, &execution) {
		return false
	}
	return execution.Classified.Code == "rate_limit" && execution.Classified.Message == "all accounts at capacity"
}

type stickyEscapeScope uint8

const (
	stickyEscapeNone stickyEscapeScope = iota
	// Capacity is local to one provider deployment. A busy account may move
	// to a ready sibling, but must not move Qoder global traffic to Qoder CN or
	// silently change provider family.
	stickyEscapeSameProviderRegion
	// Cooling is not a prompt-cache escape: keep the bound region, while a bare
	// cross-provider model may still use another provider's healthy seat there.
	stickyEscapeSameRegion
	// Quota escape is already provider-aware at the call site. Bare models may
	// cross regions because the selected provider has no usable balance left.
	stickyEscapeAny
)

// stickyPinnedProviderExhausted reports the narrowest legitimate scope for a
// sticky first pick that cannot serve under the bound provider/region pin:
// concurrency saturation, cooling with no ready sibling, zero matching
// accounts, or (for a failover-enabled aggregate) an exhausted quota. Plain
// provider-pinned routes keep quota terminal so an explicit provider choice is
// never silently changed.
func stickyPinnedProviderExhausted(err error, allowQuotaEscape bool) (stickyEscapeScope, string) {
	if capacityError(err) {
		return stickyEscapeSameProviderRegion, "concurrency_saturated"
	}
	var execution *ExecutionError
	if !errors.As(err, &execution) || execution == nil {
		return stickyEscapeNone, ""
	}
	c := execution.Classified
	switch {
	case c.Code == "no_accounts":
		return stickyEscapeSameRegion, "provider_exhausted"
	case allowQuotaEscape && (c.Kind == accounts.KindQuota || c.Code == "insufficient_quota"):
		// An exhausted provider account must not pin a cross-provider
		// aggregate forever. The caller verifies that another member has a
		// ready account before dropping the sticky pin.
		return stickyEscapeAny, "provider_quota_exhausted"
	case c.Code == "rate_limit" && (c.Message == "all accounts are cooling down" ||
		strings.Contains(c.Message, "cooling down on all available accounts")):
		return stickyEscapeSameRegion, "account_cooldown"
	default:
		return stickyEscapeNone, ""
	}
}

// scopeHasCapacity reports whether the proposed sticky-escape scope can take
// this model right now. The query is authoritative for provider, region,
// model-scoped cooldown, concurrency capacity, and aggregate member resolution.
func (e ChatExecutor) scopeHasCapacity(providerFilter, regionFilter, publicModel string, allowed []string, eligible func(Item) bool, plan *AggregatePlan) bool {
	if e.Pool == nil {
		return false
	}
	query := e.routeQuery("", providerFilter, regionFilter, publicModel, allowed, nil, eligible, plan)
	return e.Pool.HasCapacity(query)
}

func (e ChatExecutor) routeQuery(prefer, providerFilter, regionFilter, publicModel string, allowed []string, excluded map[string]struct{}, eligible func(Item) bool, plan ...*AggregatePlan) RouteQuery {
	q := RouteQuery{
		PublicModel:      publicModel,
		PreferAccount:    prefer,
		ProviderFilter:   providerFilter,
		RegionFilter:     regionFilter,
		AllowedProviders: allowed,
		Excluded:         excluded,
		Eligible:         eligible,
	}
	if len(plan) > 0 && plan[0] != nil {
		p := plan[0]
		now := time.Now()
		q.ModelResolver = p.resolverAt(now, nil)
		// Member weights always travel with the plan so a global fill-first /
		// weighted strategy can still rank deployments. StrategyOverride is
		// only set when the operator opted into per-model strategies.
		q.WeightResolver = p.weightResolverAt(now, nil)
		strategy := e.effectivePlanStrategy(p)
		if e.Pool != nil && e.Pool.AggregationStrategyOverride() {
			q.StrategyOverride = string(strategy)
		}
		if strategy == accounts.AggregationPriority {
			q.PriorityResolver = p.priorityResolverAt(now, nil)
		}
	}
	return q
}

// routeQueryWithSkip builds an aggregate query whose resolver ignores members
// already attempted by this request on the same account. This is what lets a
// single account fail over from model A to model B without retrying A.
func (e ChatExecutor) routeQueryWithSkip(prefer, providerFilter, regionFilter, publicModel string, allowed []string, excluded map[string]struct{}, eligible func(Item) bool, plan *AggregatePlan, skip aggregateMemberSkip) RouteQuery {
	q := e.routeQuery(prefer, providerFilter, regionFilter, publicModel, allowed, excluded, eligible, plan)
	if plan == nil || skip == nil {
		return q
	}
	now := time.Now()
	q.ModelResolver = plan.resolverAt(now, skip)
	q.WeightResolver = plan.weightResolverAt(now, skip)
	if q.PriorityResolver != nil {
		q.PriorityResolver = plan.priorityResolverAt(now, skip)
	}
	return q
}

// applyFirstSeatLock narrows a flat aggregate route to the first canvas seat
// card when failover is disabled. It wraps the member resolver so accounts
// belonging to a later seat resolve to no model and are filtered out by
// routeMatches, without mutating the pool. The lock is a per-request query
// constraint only; the pool keeps its full candidate set for other requests.
func applyFirstSeatLock(q RouteQuery, plan *AggregatePlan, skips ...aggregateMemberSkip) RouteQuery {
	if plan == nil || plan.lockSeatGroup == 0 {
		return q
	}
	group := plan.lockSeatGroup
	var skip aggregateMemberSkip
	if len(skips) > 0 {
		skip = skips[0]
	}
	now := time.Now()
	q.ModelResolver = func(item Item) string {
		member, ok := plan.matchMemberAt(item, now, skip)
		if !ok || member.SeatGroup != group {
			return ""
		}
		return member.Model
	}
	return q
}

// effectivePlanStrategy is the strategy PickRoute / seat ordering must obey
// for one aggregate request. When the override switch is off, the global pool
// strategy wins and the model's stored Strategy is ignored.
func (e ChatExecutor) effectivePlanStrategy(plan *AggregatePlan) accounts.AggregationStrategy {
	if plan == nil {
		return accounts.AggregationWeightedRoundRobin
	}
	if e.Pool != nil && e.Pool.AggregationStrategyOverride() {
		return accounts.NormalizeAggregationStrategy(string(plan.Strategy))
	}
	if e.Pool == nil {
		return accounts.AggregationWeightedRoundRobin
	}
	return accounts.NormalizeAggregationStrategy(e.Pool.RoutingStrategy())
}

func (e ChatExecutor) pick(requestID, prefer, providerFilter, regionFilter, publicModel string, allowed []string, excluded map[string]struct{}, eligible func(Item) bool, plan *AggregatePlan, skips ...aggregateMemberSkip) (Item, error) {
	var skip aggregateMemberSkip
	if len(skips) > 0 {
		skip = skips[0]
	}
	if plan != nil && len(plan.Seats) > 0 {
		return e.pickSeats(requestID, prefer, providerFilter, regionFilter, publicModel, allowed, excluded, eligible, plan, skip)
	}
	query := e.routeQueryWithSkip(prefer, providerFilter, regionFilter, publicModel, allowed, excluded, eligible, plan, skip)
	if plan != nil && plan.lockSeatGroup > 0 {
		query = applyFirstSeatLock(query, plan, skip)
	}
	if e.Pool != nil {
		if item, ok := e.Pool.PickRoute(query); ok {
			if retryAfter := e.Pool.RetryAfter(item, publicModel, query.ModelResolver); retryAfter > 0 {
				return Item{}, coolingPickError(item, publicModel, retryAfter)
			}
			return item, nil
		}
		// PickRoute returned false with an eligible route: every
		// eligible account is concurrency-saturated (a cooling account
		// would have been surfaced with ok=true for a retry-after hint).
		// Sending the request would just round-trip into the worker's
		// 429 busy, so fail fast with a rate-limit so the client gets a
		// clean Retry-After. This must precede the model_not_available
		// check: saturated means the model IS served, just at capacity.
		if e.Pool.LenRoute(query) > 0 {
			// A known pin whose account cannot serve this model is a model
			// availability failure for that pin, not pool capacity. Returning
			// 429 here would make clients retry a request that can never
			// succeed while the pinned account lacks the model.
			if query.PreferAccount != "" {
				if pinned, ok := e.Pool.ByID(query.PreferAccount); ok &&
					routeModel(query.PublicModel) != "" &&
					!itemCouldServeModel(pinned, effectiveModel(pinned, query)) {
					return Item{}, NewExecutionError(Classified{
						Kind: accounts.KindModelNotAvailable, Status: http.StatusBadRequest,
						Code: "model_not_available", Type: "invalid_request_error", Failover: false,
						Message: fmt.Sprintf("model_not_available: %s is not available on pinned account %s", publicModel, query.PreferAccount),
					}, nil)
				}
			}
			return Item{}, NewExecutionError(Classified{
				Kind: accounts.KindRateLimit, Status: 429, Code: "rate_limit",
				Type: "api_error", Message: "all accounts at capacity",
				Cooldown: 5 * time.Second, RetryAfter: 5 * time.Second, Failover: true,
			}, nil)
		}
		// No eligible account is ready right now. Before blaming the model or
		// reporting "no accounts available", check whether accounts that could
		// serve this model are blocked only by an exhausted quota. A stale or
		// genuinely exhausted snapshot leaves no routing hint, so without this
		// the client sees a generic "no accounts available" instead of a quota
		// error that explains the real cause.
		if _, ok := e.Pool.QuotaBlockedForModel(query); ok {
			retryAfter := NextLocalMidnightCooldown()
			return Item{}, NewExecutionError(Classified{
				Kind: accounts.KindQuota, Status: 429, Code: "insufficient_quota",
				Type: "insufficient_quota", Failover: false,
				Cooldown: retryAfter, RetryAfter: retryAfter,
				Message: quotaBlockedMessage(publicModel),
			}, nil)
		}
		if publicModel != "" && publicModel != "auto" {
			unfiltered := query
			unfiltered.PublicModel = ""
			if e.Pool.LenRoute(unfiltered) > 0 {
				e.logModelRouteMiss(requestID, query)
				return Item{}, NewExecutionError(Classified{
					Kind: accounts.KindModelNotAvailable, Status: http.StatusBadRequest,
					Code: "model_not_available", Type: "invalid_request_error", Failover: false,
					Message: fmt.Sprintf("model_not_available: %s is not available for the selected accounts", publicModel),
				}, nil)
			}
		}
	}
	if len(allowed) > 0 && providerFilter != "" && !accounts.ProviderAllowed(providerFilter, allowed) {
		return Item{}, NewExecutionError(Classified{
			Kind: accounts.KindAuth, Status: http.StatusForbidden, Code: "provider_not_allowed",
			Type: "permission_error", Failover: false,
			Message: fmt.Sprintf("api key cannot use provider %s", providerFilter),
		}, nil)
	}
	if providerFilter != "" && regionFilter != "" {
		return Item{}, noAccountsError(fmt.Sprintf("no %s/%s accounts available", providerFilter, regionFilter))
	}
	if providerFilter != "" {
		// A key whose grant list narrows this family to a single region
		// should fail with that region in the message, even when the
		// request itself did not pin one.
		if regionFilter, narrowed := keyGrantedSingleRegion(providerFilter, allowed); narrowed {
			return Item{}, noAccountsError(fmt.Sprintf("no %s/%s accounts available", providerFilter, regionFilter))
		}
		return Item{}, noAccountsError(fmt.Sprintf("no %s accounts available", providerFilter))
	}
	if len(allowed) > 0 {
		return Item{}, noAccountsError("no accounts available for this api key")
	}
	return Item{}, NewExecutionError(Classified{
		Kind: accounts.KindUnavailable, Status: http.StatusServiceUnavailable,
		Code: "no_accounts_configured", Type: "api_error", Failover: false,
		Message: "no worker accounts configured",
	}, nil)
}

// noAccountsRetryAfter mirrors runtime's workerReconcileInterval: the liveness
// watchdog re-probes an unready worker at most once per this interval, so a
// retry before then cannot observe a recovery and would just repeat the miss.
const noAccountsRetryAfter = 2 * time.Minute

// noAccountsError reports that routing found no account able to serve this
// key/model. It must be a classified error: a bare error reaches the gateway as
// an unclassified failure, which renders it as 502 "upstream_error". That reads
// as an origin outage to every client and to any proxy in front of the gateway
// (Cloudflare replaced it with its own "Bad gateway" page), while the real
// cause is local routing — no enabled account matches the key's provider grant
// or the requested model. 503 matches KindUnavailable; 429 is reserved for
// rate/credit limits in this taxonomy, and SDKs auto-retry it on a fixed
// schedule even though every such retry fails until the account is restored.
// The Retry-After hint lines up with the watchdog's per-account re-probe
// cadence, which is when a self-healing miss can actually clear.
func noAccountsError(message string) error {
	return NewExecutionError(Classified{
		Kind: accounts.KindUnavailable, Status: http.StatusServiceUnavailable,
		Code: "no_accounts", Type: "api_error", Message: message,
		Cooldown: noAccountsRetryAfter, RetryAfter: noAccountsRetryAfter, Failover: false,
	}, nil)
}

func (e ChatExecutor) logModelRouteMiss(requestID string, query RouteQuery) {
	if e.Pool == nil {
		return
	}
	allowed := append([]string(nil), query.AllowedProviders...)
	sort.Strings(allowed)
	excluded := make([]string, 0, len(query.Excluded))
	for id := range query.Excluded {
		excluded = append(excluded, id)
	}
	sort.Strings(excluded)
	summaries := make([]string, 0, e.Pool.Len())
	// Diagnostic only: summarize under the pool lock without Items() clones.
	e.Pool.ForEach(func(item Item) bool {
		summaries = append(summaries, modelRouteAccountSummary(item, query.PublicModel, query.Excluded))
		return true
	})
	log.Printf("model route unavailable request_id=%q model=%q provider=%q region=%q prefer=%q allowed=%q excluded=%q accounts=[%s]",
		requestID, query.PublicModel, query.ProviderFilter, query.RegionFilter, query.PreferAccount,
		strings.Join(allowed, ","), strings.Join(excluded, ","), strings.Join(summaries, " "))
}

func modelRouteAccountSummary(item Item, publicModel string, excluded map[string]struct{}) string {
	ready := item.Ready == nil || *item.Ready
	hot := item.Hot != nil && *item.Hot
	quotaExceeded := item.Quota != nil && item.Quota.Exceeded
	_, isExcluded := excluded[item.ID]
	want := accounts.CanonicalModelID(publicModel)
	catalogHas, provenHas := false, false
	for _, model := range item.Models {
		catalogHas = catalogHas || accounts.CanonicalModelID(model) == want
	}
	for _, model := range item.ProvenModels {
		provenHas = provenHas || accounts.CanonicalModelID(model) == want
	}
	catalog := "unknown"
	if item.Models != nil {
		catalog = fmt.Sprintf("count:%d models:%s", len(item.Models), compactModelList(item.Models, 12))
	}
	catalogAge := "unknown"
	if !item.ModelsAt.IsZero() {
		catalogAge = time.Since(item.ModelsAt).Round(time.Second).String()
	}
	modelDownUntil := time.Time{}
	if item.ModelDownUntil != nil {
		modelDownUntil = item.ModelDownUntil[want]
	}
	return fmt.Sprintf("{id:%q provider:%q region:%q ready:%t hot:%t quota_exceeded:%t down_until:%q model_down_until:%q in_flight:%d/%d excluded:%t catalog_has:%t proven_has:%t catalog_age:%q catalog:%q}",
		item.ID, item.Provider, item.Region, ready, hot, quotaExceeded, logTime(item.DownUntil), logTime(modelDownUntil),
		item.InFlight, item.MaxInFlight, isExcluded, catalogHas, provenHas, catalogAge, catalog)
}

func compactModelList(models []string, limit int) string {
	if len(models) == 0 {
		return "[]"
	}
	if limit <= 0 || limit > len(models) {
		limit = len(models)
	}
	shown := append([]string(nil), models[:limit]...)
	if limit < len(models) {
		return fmt.Sprintf("[%s,+%d]", strings.Join(shown, ","), len(models)-limit)
	}
	return "[" + strings.Join(shown, ",") + "]"
}

func logTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

func quotaBlockedMessage(publicModel string) string {
	if strings.TrimSpace(publicModel) != "" {
		return fmt.Sprintf("all accounts that can serve %s are out of quota", publicModel)
	}
	return "all accounts are out of quota"
}

func coolingPickError(item Item, publicModel string, retryAfter time.Duration) error {
	failover := true
	kind := accounts.KindRateLimit
	code := "rate_limit"
	typ := "api_error"
	message := "all accounts are cooling down"
	if item.AccountUpstreamQuotaCooling(time.Now()) {
		kind = accounts.KindQuota
		code = "insufficient_quota"
		typ = "insufficient_quota"
		// The pool is already out of accounts, so this response is terminal
		// even though a single account's quota error would fail over.
		if strings.TrimSpace(publicModel) != "" {
			message = fmt.Sprintf("all accounts that can serve %s are on quota cooldown", publicModel)
		} else {
			message = "all accounts are on quota cooldown"
		}
	} else if strings.TrimSpace(publicModel) != "" {
		if until, ok := item.ModelDownUntil[cooldownModel(item, publicModel)]; ok && !until.IsZero() {
			message = fmt.Sprintf("model %s is cooling down on all available accounts", publicModel)
		}
	}
	return NewExecutionError(Classified{
		Kind: kind, Status: 429, Code: code, Type: typ, Message: message,
		Cooldown: retryAfter, RetryAfter: retryAfter, Failover: failover,
	}, nil)
}

// attemptsFor returns the number of distinct accounts this request may try.
//
// Zero means exhaustive failover: every eligible account is a
// candidate. A positive MaxAttempts is an explicit operator cap. The upper bound
// only protects the process from a pathological pool; it is not a policy that
// silently drops healthy accounts in normal deployments.
func (e ChatExecutor) attemptsFor(providerFilter, regionFilter, publicModel string, allowed []string, predicate func(Item) bool, resolver ...func(Item) string) int {
	var resolve func(Item) string
	if len(resolver) > 0 {
		resolve = resolver[0]
	}
	maxAttempts := e.MaxAttempts
	if maxAttempts < 0 {
		maxAttempts = 0
	}
	if maxAttempts > maxExhaustiveAttempts {
		maxAttempts = maxExhaustiveAttempts
	}
	if e.Pool != nil {
		query := e.routeQuery("", providerFilter, regionFilter, publicModel, allowed, nil, predicate)
		query.ModelResolver = resolve
		if n := e.Pool.LenRoute(query); n > 0 {
			if maxAttempts <= 0 || n < maxAttempts {
				maxAttempts = n
			}
			// The exhaustive policy is capped too: LenRoute may report an
			// arbitrarily large pool, and one request must never walk it all.
			if maxAttempts > maxExhaustiveAttempts {
				return maxExhaustiveAttempts
			}
			return maxAttempts
		}
	}
	return 1
}

// maxExhaustiveAttempts is a safety ceiling for a single request, not a routing
// budget. Personal deployments are far below it; a pathological pool still
// cannot turn one request into an unbounded loop.
const maxExhaustiveAttempts = 256

func pinRegion(current, next string) string {
	if current != "" {
		return current
	}
	return accounts.NormalizeRegion(next)
}

// keyGrantedSingleRegion inspects an API key allowlist for one provider
// family. It returns the single region the grants narrow the family to, with
// narrowed=true. A bare family entry or an empty allowlist means every region
// (narrowed=false); two or more distinct region grants also stay false — in
// that case region stickiness keeps working exactly as before: the first
// picked account decides the region for the rest of the request.
func keyGrantedSingleRegion(providerFilter string, allowed []string) (string, bool) {
	if providerFilter == "" || len(allowed) == 0 {
		return "", false
	}
	regions, allRegions := accounts.GrantedRegions(providerFilter, allowed)
	if allRegions || len(regions) != 1 {
		return "", false
	}
	return regions[0], true
}

// qoderDirect reports whether this Qoder account chats through the registered
// adapter instead of its login worker. Tests that stub a worker URL and do not
// register the adapter stay on the worker path.
func (e ChatExecutor) qoderDirect(item Item) bool {
	if itemProvider(item) != "qoder" || e.Providers == nil {
		return false
	}
	adapter, ok := e.Providers.Get("qoder")
	return ok && adapter.Chat != nil
}

func isInProcessItem(item Item) bool {
	if item.Runtime == string(providers.RuntimeInProcess) {
		return true
	}
	if itemProvider(item) != "qoder" && item.URL == "" {
		return true
	}
	return false
}

// ObserveStreamFailure applies a post-headers streaming failure to the pool.
// Upstream can answer 200 and then fail inside the SSE body, which happens
// after the executor already returned a successful StreamResult; the relay
// error is the first place the failure is observable. Same-account retry is
// impossible at that point (bytes are on the wire), so this only records the
// classified state for the next request's scheduling. Failover-class failures
// also drop the sticky binding so the next turn rebinds instead of PreferAccount
// thrashing against a cooled account (mirrors routeLoop.failover).
func (e ChatExecutor) ObserveStreamFailure(ctx context.Context, req translate.ChatRequest, accountID string, err error, model string) {
	// Use the request ctx so client cancel/deadline matches requestContextDone;
	// context.Background() here was a no-op (Err always nil) and skipped that gate.
	if e.Pool == nil || accountID == "" || err == nil || requestContextDone(ctx, err) {
		return
	}
	classified := e.classifyInProcessError(err)
	if classified.Kind == "" || classified.Kind == accounts.KindCanceled {
		return
	}
	if classified.Kind == accounts.KindInvalidRequest {
		// The request body was rejected; the account itself is healthy.
		return
	}
	forgetSticky := func() {
		if e.SessionAffinity == nil {
			return
		}
		if key := resolveSessionKey(ctx, req); key != "" {
			e.SessionAffinity.Forget(key)
		}
	}
	if classified.Kind == accounts.KindModelNotAvailable {
		e.handleModelAvailabilityFailure("", "stream_body", accountID, model, classified)
		forgetSticky()
		return
	}
	if classified.Code == "upstream_stream_incomplete" {
		// The client may retry after seeing a syntactically closed but
		// incomplete turn. Quarantine only this concrete account/model briefly
		// so a priority or sticky route can use a peer on the next request.
		// The response is already committed, so this never retries or splices
		// output into the current stream.
		classified.Model = model
		classified.Cooldown = 30 * time.Second
	}
	if classified.Kind == accounts.KindQuota && classified.Cooldown <= 0 {
		// The response already went out with 200, so there is no other account
		// to fail over to. Still cool this one down, or the next request picks
		// it again and fails the same way. This is a post-stream observation,
		// never a failover verdict: the client response is already committed.
		classified.Cooldown = NextLocalMidnightCooldown()
	}
	scope := coolScopeFor(classified)
	if classified.Code == "upstream_stream_incomplete" {
		scope = CoolScopeModel
	}
	plan := AttemptPlan{AllowFallbacks: true, CooldownScope: scope}
	outcome := AttemptOutcome{
		Stage: AttemptStageStream, AccountID: accountID, Model: model,
		ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorSource: classified.Source,
		ErrorMessage: classified.Message, Status: classified.Status, Type: classified.Type,
		FailoverAllowed: false, ClientResponseCommitted: true,
		Cooldown: classified.Cooldown, RetryAfter: classified.RetryAfter,
	}
	decision := DecideAttempt(plan, outcome)
	if decision.Cool && decision.Scope != CoolScopeNone && decision.Duration > 0 {
		e.Pool.MarkClassifiedDecision(accountID, classified, decision)
	} else {
		e.Pool.MarkClassified(accountID, Classified{
			Kind: classified.Kind, Model: classified.Model, Message: classified.Message,
			Source: classified.Source, Code: classified.Code, Status: classified.Status, Type: classified.Type,
		})
	}
	forgetSticky()
}

// errEmptyStream means the upstream answered 200 and then closed the body
// before sending a single SSE line. Historically quota-exhausted accounts did
// this and the executor recorded it as a success.
var (
	errEmptyStream = errors.New("upstream answered 200 but the stream was empty before the first event")
	// errStreamHeadersCommitted is returned when a failover hop would start
	// after the gateway already flushed SSE headers for a prior attempt.
	errStreamHeadersCommitted = errors.New("stream headers already committed; refusing further failover")
)

// replayReadCloser replays the bytes consumed by the probe and then continues
// reading from the live upstream body.
type replayReadCloser struct {
	io.Reader
	io.Closer
}

// probeStreamBody waits for the first event of an upstream stream. Nothing has
// been sent to the client yet at this point, so a stream that dies or reports
// an error before the first event can still fail over to another account.
// Blank lines and comments (: keep-alive) are skipped; the bytes read while
// probing are replayed so the relay sees the stream from the first byte.
// The returned Classified is only meaningful when err != nil. A read that
// fails because the caller's request was canceled returns that context error,
// so the caller can report KindCanceled instead of treating the account as
// healthy. A body that merely wraps a context error while the request is still
// alive is an upstream failure and fails over.
func probeStreamBody(ctx context.Context, body io.ReadCloser, timeout time.Duration) (io.ReadCloser, Classified, error) {
	if timeout <= 0 {
		return probeStreamBodyInline(ctx, body)
	}
	type probeResult struct {
		reader     io.ReadCloser
		classified Classified
		err        error
	}
	done := make(chan probeResult, 1)
	go func() {
		reader, classified, err := probeStreamBodyInline(ctx, body)
		done <- probeResult{reader: reader, classified: classified, err: err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case result := <-done:
		return result.reader, result.classified, result.err
	case <-ctx.Done():
		_ = body.Close()
		return nil, Classified{}, ctx.Err()
	case <-timer.C:
		_ = body.Close()
		err := fmt.Errorf("%w: no first event within %s", providers.ErrFirstByteTimeout, timeout)
		return nil, ClassifyError(err), err
	}
}

// probeStreamBodyInline waits for the first SSE data frame without a wall
// clock. The caller's probeStreamBody adds the shared attempt deadline so a
// provider that sends headers and then stalls cannot hold the request forever.
func probeStreamBodyInline(ctx context.Context, body io.ReadCloser) (io.ReadCloser, Classified, error) {
	if body == nil {
		return nil, Classify(0, errEmptyStream.Error(), "", accounts.KindUnavailable, ""), errEmptyStream
	}
	// 4KiB, not 64KiB: this reader is allocated per streaming request and stays
	// alive for the whole relay, so the buffer is pure per-request footprint.
	// ReadString accumulates across fills, so the size is a performance knob
	// only — a first frame larger than the buffer is still read whole. The
	// upstream body is already buffered by net/http, so extra fills are memory
	// copies, not syscalls. Measured (i5-12500, 300x x3): 2.8-4.4us/op and
	// 5.9KB/op vs 9.8-15.7us/op and 67.5KB/op at 64KiB; on a ~430KB stream
	// 7.0-7.7us/op vs 22.6-28.6us/op.
	reader := bufio.NewReaderSize(body, 4*1024)
	var consumed bytes.Buffer
	frameLines := make([]string, 0, 4)
	finishFrame := func(force bool) (io.ReadCloser, Classified, error, bool) {
		if len(frameLines) == 0 {
			return nil, Classified{}, nil, false
		}
		eventName, data := corestream.ParseFrame(frameLines)
		if data == "" && !force {
			return nil, Classified{}, nil, false
		}
		trimmedData := strings.TrimSpace(data)
		if trimmedData != "" && !force && trimmedData != "[DONE]" && !json.Valid([]byte(data)) {
			switch trimmedData[0] {
			case '{', '[', '"':
				// A data field may be one line of a multi-line JSON event. Wait
				// for the rest instead of classifying the truncated payload.
				return nil, Classified{}, nil, false
			}
		}
		classified, failed, rolePrelude := inspectProbeFrame(eventName, data)
		if failed {
			_ = body.Close()
			return nil, classified, fmt.Errorf("upstream stream failed before the first event: %s", classified.Message), true
		}
		if rolePrelude {
			frameLines = frameLines[:0]
			return nil, Classified{}, nil, false
		}
		if data != "" {
			return &replayReadCloser{Reader: io.MultiReader(&consumed, reader), Closer: body}, Classified{}, nil, true
		}
		frameLines = frameLines[:0]
		return nil, Classified{}, nil, false
	}
	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			consumed.WriteString(line)
			text := strings.TrimSpace(strings.TrimRight(line, "\r\n"))
			switch {
			case text == "":
				// SSE dispatches an event only after the blank-line separator.
				// Parsing here preserves every data line in the frame.
				if probed, classified, probeErr, handled := finishFrame(true); handled {
					return probed, classified, probeErr
				}
			case strings.HasPrefix(text, ":"):
				// Keep-alive comment: keep waiting for a data-bearing frame.
			case strings.HasPrefix(text, "event:"), strings.HasPrefix(text, "id:"), strings.HasPrefix(text, "retry:"):
				frameLines = append(frameLines, text)
			case strings.HasPrefix(text, "data:"):
				frameLines = append(frameLines, text)
				if probed, classified, probeErr, handled := finishFrame(false); handled {
					return probed, classified, probeErr
				}
			case text == "event", text == "id", text == "retry":
				// SSE permits a field name without a colon, meaning an empty value.
				frameLines = append(frameLines, text+":")
			case text == "data":
				frameLines = append(frameLines, "data:")
			default:
				if probed, classified, probeErr, handled := finishFrame(true); handled {
					return probed, classified, probeErr
				}
				// Non-SSE payload: let the relay surface it unchanged.
				return &replayReadCloser{Reader: io.MultiReader(&consumed, reader), Closer: body}, Classified{}, nil
			}
		}
		if err != nil {
			if probed, classified, probeErr, handled := finishFrame(true); handled {
				return probed, classified, probeErr
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				// A context error is not an account failure. Hand back what was
				// already read and let the relay decide: a canceled request is
				// reported as a cancellation, and a body that wrapped
				// context.Canceled while the request is still alive replays
				// through the relay, which fails over without a pre-stream 502.
				return &replayReadCloser{Reader: io.MultiReader(&consumed, reader), Closer: body}, Classified{}, nil
			}
			body.Close()
			if errors.Is(err, io.EOF) {
				return nil, Classify(0, errEmptyStream.Error(), "", accounts.KindUnavailable, ""), errEmptyStream
			}
			return nil, Classify(0, err.Error(), "", accounts.KindUnavailable, ""), err
		}
	}
}

// probeFrameFailure recognizes an SSE error frame, such as the structured
// "event: error" the worker emits when the upstream dies before streaming any
// token. Content frames (the ones carrying choices) are not failures.
func probeFrameFailure(eventName, data string) (Classified, bool) {
	classified, failed, _ := inspectProbeFrame(eventName, data)
	return classified, failed
}

// inspectProbeFrame identifies empty OpenAI role announcements so the probe
// can keep waiting for content or an error, with the original bytes retained.
func inspectProbeFrame(eventName, data string) (Classified, bool, bool) {
	data = strings.TrimSpace(data)
	if data == "" {
		if strings.EqualFold(eventName, "error") || strings.EqualFold(eventName, "response.failed") {
			return Classify(0, "upstream stream error", "", "", ""), true, false
		}
		return Classified{}, false, false
	}
	var payload map[string]any
	if json.Unmarshal([]byte(data), &payload) != nil {
		// Some workers/adapters encode the frame as a JSON string. Recursively
		// inspect that form too, then fall back to the event name for plain-text
		// error envelopes.
		var nested string
		if json.Unmarshal([]byte(data), &nested) == nil {
			return inspectProbeFrame(eventName, nested)
		}
		if strings.EqualFold(eventName, "error") || strings.EqualFold(eventName, "response.failed") {
			return Classify(0, data, "", "", ""), true, false
		}
		return Classified{}, false, false
	}
	_, hasChoices := payload["choices"]
	status := 0
	if value, ok := payload["status"].(float64); ok {
		status = int(value)
	}
	errorValuePresent := func(value any) bool {
		switch typed := value.(type) {
		case nil:
			return false
		case string:
			return strings.TrimSpace(typed) != ""
		case map[string]any:
			return len(typed) > 0
		default:
			return true
		}
	}
	eventError := strings.EqualFold(eventName, "error") || strings.EqualFold(eventName, "response.failed")
	typeName, _ := payload["type"].(string)
	typeError := strings.EqualFold(strings.TrimSpace(typeName), "error") ||
		strings.EqualFold(strings.TrimSpace(typeName), "response.failed")
	topLevelError := errorValuePresent(payload["error"])
	responseError := false
	if response, ok := payload["response"].(map[string]any); ok {
		responseError = errorValuePresent(response["error"])
	}
	hasCode := errorValuePresent(payload["code"])
	hasMsgCode := errorValuePresent(payload["msgCode"])
	hasKind := errorValuePresent(payload["kind"])
	message, _ := payload["message"].(string)
	statusError := status >= 400
	if eventError || typeError || topLevelError || responseError || statusError || hasCode || hasMsgCode || hasKind {
		return Classify(status, data, "", "", ""), true, false
	}
	// A chunk may legitimately contain a nested content field named message.
	// Treat the weak top-level message signal as an error only when choices do
	// not already establish that this is a content frame. Strong error markers
	// above still win when a nonconforming upstream includes both.
	if !hasChoices && strings.TrimSpace(message) != "" && !strings.EqualFold(strings.TrimSpace(typeName), "message") {
		return Classify(status, data, "", "", ""), true, false
	}
	choices, ok := payload["choices"].([]any)
	if !ok || len(choices) == 0 {
		return Classified{}, false, false
	}
	for _, value := range choices {
		choice, _ := value.(map[string]any)
		delta, _ := choice["delta"].(map[string]any)
		if delta["role"] != "assistant" || errorValuePresent(choice["finish_reason"]) {
			return Classified{}, false, false
		}
		for key, value := range delta {
			if key != "role" && !(key == "content" && (value == nil || value == "")) {
				return Classified{}, false, false
			}
		}
	}
	return Classified{}, false, true
}

func (e ChatExecutor) handleModelAvailabilityFailure(requestID, source, accountID, model string, classified Classified) {
	if e.Pool == nil || accountID == "" {
		return
	}
	item, _ := e.Pool.ByID(accountID)
	action := "preserve_catalog"
	if shouldEvictUnavailableModel(classified) {
		e.Pool.RemoveModel(accountID, model)
		// Some providers keep advertising a model that their chat endpoint
		// rejects as unconfigured (WorkBuddy 11102). Hold the model briefly so
		// the immediate stale-catalog refresh cannot put it back and make every
		// subsequent request probe the same dead deployment again.
		e.Pool.HoldModel(accountID, model, modelUnavailableHoldoff)
		action = "evict_model"
	}
	// This is a routing decision, not a terminal request error: the request
	// continues on the next account/member. Keep the line actionable without
	// making a successful failover look like a gateway failure in the console.
	log.Printf("model route account unavailable request_id=%q source=%q account=%q provider=%q region=%q model=%q kind=%q code=%q status=%d action=%q message=%q account_state=%s",
		requestID, source, accountID, item.Provider, item.Region, model, classified.Kind, classified.Code,
		classified.Status, action, truncateLogValue(classified.Message, 300), modelRouteAccountSummary(item, model, nil))
}

const modelUnavailableHoldoff = 15 * time.Minute

func shouldEvictUnavailableModel(classified Classified) bool {
	if classified.Kind != accounts.KindModelNotAvailable {
		return false
	}
	searchable := strings.ToLower(strings.Join([]string{classified.Code, classified.Message}, " "))
	return !strings.Contains(searchable, "model_catalog_unavailable") &&
		!strings.Contains(searchable, "dynamic model catalog is unavailable") &&
		!strings.Contains(searchable, "model catalog unavailable")
}

func truncateLogValue(value string, limit int) string {
	value = strings.TrimSpace(value)
	if limit <= 0 || len(value) <= limit {
		return value
	}
	return value[:limit] + "..."
}

// markClassified records a classified failure. model scopes the cooldown to
// the requested public model so one broken or rate-limited model does not take
// the whole account offline; pass "" for an account-wide cooldown. The pool
// still keeps auth/quota/readiness account-wide regardless of what is attached
// here.
func (e ChatExecutor) markClassified(id string, c Classified, model string) {
	if e.Pool == nil || id == "" {
		return
	}
	if c.Model == "" && modelScopedCooldown(c.Kind) {
		c.Model = e.cooldownModel(id, model)
	}
	// Every executor failure passes through the unified reliability decision
	// before the pool is mutated. The decision is the sole authority for scope
	// and cooldown; Pool.MarkClassifiedDecision writes exactly that verdict.
	plan := AttemptPlan{AllowFallbacks: true, CooldownScope: coolScopeFor(c)}
	provider := ""
	if current, ok := e.Pool.ByID(id); ok {
		provider = current.Provider
	}
	outcome := AttemptOutcome{
		Stage: AttemptStageDispatch, AccountID: id, Provider: provider,
		Model: firstNonEmpty(c.Model, model), ErrorKind: c.Kind, ErrorCode: c.Code,
		ErrorSource: c.Source, ErrorMessage: c.Message, Status: c.Status, Type: c.Type,
		FailoverAllowed: c.Failover, Cooldown: c.Cooldown, RetryAfter: c.RetryAfter,
	}
	decision := DecideAttempt(plan, outcome)
	if !decision.Cool || decision.Scope == CoolScopeNone || decision.Duration <= 0 {
		// Still record the terminal diagnosis for console visibility, but do not
		// write any cooldown clock when the unified decision says not to cool.
		e.Pool.MarkClassified(id, Classified{
			Kind: c.Kind, Model: c.Model, Message: c.Message, Source: c.Source,
			Code: c.Code, Status: c.Status, Type: c.Type,
		})
		return
	}
	e.Pool.MarkClassifiedDecision(id, c, decision)
}
func (e ChatExecutor) markOKLatency(id, model string, ttfbMs int) {
	if e.Pool == nil {
		return
	}
	scoped := e.cooldownModel(id, model)
	e.Pool.MarkOK(id, scoped)
	if ttfbMs > 0 {
		e.Pool.ObserveAdaptiveLatency(id, scoped, ttfbMs)
	}
}

// cooldownModel records the account's real catalog model when the client
// used that account's alias, so the alias and the real name share one cooldown.
func (e ChatExecutor) cooldownModel(id, model string) string {
	if e.Pool == nil || id == "" || strings.TrimSpace(model) == "" {
		return model
	}
	return e.Pool.CooldownModelID(id, model)
}

func (e ChatExecutor) recordAttempt(ctx context.Context, attempt accounts.RequestAttempt) {
	if e.OnAttempt == nil {
		return
	}
	if attempt.ID == "" {
		attempt.ID = accounts.NewAttemptID()
	}
	if attempt.RequestID == "" {
		attempt.RequestID = RequestIDFromContext(ctx)
	}
	if attempt.RequestID == "" {
		return
	}
	e.OnAttempt(attempt)
}

// buildWorkerChatPayload is the OpenAI-shaped body a non-Qoder worker stub
// still accepts. Qoder production chat does not use it.
func buildWorkerChatPayload(req translate.ChatRequest, stream bool) map[string]any {
	payload := map[string]any{
		"model":    req.Model,
		"messages": req.Messages,
		"stream":   stream,
	}
	if len(req.MaxCompletionTokens) > 0 {
		payload["max_tokens"] = json.RawMessage(req.MaxCompletionTokens)
	} else if len(req.MaxTokens) > 0 {
		payload["max_tokens"] = json.RawMessage(req.MaxTokens)
	}
	if len(req.Temperature) > 0 {
		payload["temperature"] = json.RawMessage(req.Temperature)
	}
	if len(req.Tools) > 0 {
		payload["tools"] = json.RawMessage(req.Tools)
	}
	if len(req.ToolChoice) > 0 {
		payload["tool_choice"] = json.RawMessage(req.ToolChoice)
	}
	if len(req.ReasoningEffort) > 0 {
		payload["reasoning_effort"] = json.RawMessage(req.ReasoningEffort)
	}
	return payload
}

func (e ChatExecutor) newWorkerRequest(ctx context.Context, item Item, payload []byte, prefer string) (*http.Request, error) {
	account := prefer
	if account == "" {
		account = item.ID
	}
	key := e.WorkerKey
	if e.WorkerKeySource != nil {
		key = e.WorkerKeySource()
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(item.URL, "/")+"/v1/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if key != "" {
		httpReq.Header.Set("Authorization", "Bearer "+key)
	}
	if account != "" {
		httpReq.Header.Set("X-Qoder-Account", account)
	}
	if requestID := RequestIDFromContext(ctx); requestID != "" {
		httpReq.Header.Set("X-Request-Id", requestID)
	}
	return httpReq, nil
}

func classifyWorkerErr(resp *http.Response, body string) Classified {
	status := 0
	retryAfter := ""
	kind := ""
	failover := ""
	if resp != nil {
		status = resp.StatusCode
		retryAfter = resp.Header.Get("Retry-After")
		kind = resp.Header.Get("X-Qoder-Error-Kind")
		failover = resp.Header.Get("X-Qoder-Failover")
	}
	return Classify(status, body, retryAfter, kind, failover)
}

type routeLoop struct {
	requestID      string
	prefer         string
	providerFilter string
	regionFilter   string
	routing        routingPlan
	excluded       map[string]struct{}
	lastErr        error
	allowed        []string
	attempts       int
	pinned         string
	index          int
	// attemptPlan freezes the routing/reliability policy for this logical
	// request. Every failover decision (non-stream, stream, native bridge,
	// embeddings and Gemini) consults it through canFailover instead of
	// re-deriving policy from mutable loop fields.
	attemptPlan AttemptPlan
	// regionPinned records that this request chose its region implicitly from
	// the first picked account (not from a model prefix, grant, or explicit
	// pin). A later failure releases that pin so failover can cross regions.
	regionPinned bool
	// pendingEscapeReason is committed only when a selected candidate wins the
	// Pool.Acquire race. Losing that race is not a routing escape and must not
	// publish affinity statistics or consume an attempt.
	pendingEscapeReason string
	// eligible narrows candidates to one protocol capability; nil admits all.
	eligible func(Item) bool
	// resolver maps an item to its concrete aggregated model. Nil for normal
	// (non-aggregated) requests. Pure and read-only; safe under Pool.mu.
	resolver func(Item) string
	// plan is the immutable per-request aggregate plan; nil for normal routes.
	// It carries the per-model strategy/weights used by Pool.PickRoute.
	plan *AggregatePlan
	// attempted remembers concrete (account, model) pairs already tried by
	// this request. A failed member stays skipped even when a soft circuit did
	// not write a cooldown, while another member on the same account can still
	// be selected.
	attempted map[string]map[string]struct{}
	// currentItemID/currentModel/currentTier snapshot the member actually
	// picked for the current attempt. Failure accounting must use this snapshot
	// instead of re-resolving after the failed model enters cooldown.
	currentItemID string
	currentModel  string
	currentTier   int
	currentTierOK bool
	// tierAttempts and tierBudget apply only to priority aggregation. Each
	// priority tier gets its own budget, so sibling accounts of the first
	// provider cannot consume every retry before a lower-priority provider is
	// reached. When a tier is exhausted its remaining accounts are added to
	// excluded.
	tierAttempts map[int]int
	tierBudget   int
	// ctx and refreshed support one lazy catalog refresh after a model miss.
	// The zero-value routeLoop has no context, and pickNext leaves the refresh
	// path disabled in that case.
	ctx       context.Context
	refreshed bool
	// kindBudget is the per-kind peer-hop budget (LiteLLM retry_policy).
	kindBudget *KindBudget
	// deadline is the wall-clock budget for the whole failover walk. Zero means
	// no wall-clock cap (tests / zero-value loops).
	deadline time.Time
}

// aggregateAttemptBudget counts concrete member attempts, not just accounts.
// One account can expose several members of a logical model, and each member
// failure consumes a distinct attempt before the loop gives up.
func (e ChatExecutor) aggregateAttemptBudget(plan *AggregatePlan, providerFilter, regionFilter, publicModel string, allowed []string, excluded map[string]struct{}, eligible func(Item) bool) (int, int) {
	if plan == nil {
		return 0, 0
	}
	if !plan.AllowFallbacks {
		return 1, 0
	}
	pairs := 0
	if e.Pool != nil {
		query := e.routeQuery("", providerFilter, regionFilter, publicModel, allowed, excluded, eligible, plan)
		pairs = e.Pool.AggregateCandidateCount(query, plan)
	}
	maxAttempts := plan.MaxAttempts
	strategy := e.effectivePlanStrategy(plan)
	if maxAttempts <= 0 {
		attempts := pairs
		if attempts < 1 {
			attempts = 1
		}
		if strategy == accounts.AggregationPriority {
			return attempts, attempts
		}
		return attempts, 0
	}
	attempts := maxAttempts
	tierBudget := 0
	if strategy == accounts.AggregationPriority {
		// LiteLLM-style ordered fallback: each order tier gets its own retry
		// budget before escalating to the next tier.
		tierBudget = maxAttempts
		attempts = maxAttempts * plan.PriorityTierCount()
	}
	if pairs > 0 && pairs < attempts {
		attempts = pairs
	}
	if attempts < 1 {
		attempts = 1
	}
	if tierBudget > attempts {
		tierBudget = attempts
	}
	return attempts, tierBudget
}

func (e ChatExecutor) applyAggregateAttemptBudget(loop *routeLoop, publicModel string) {
	if loop == nil || loop.plan == nil {
		return
	}
	loop.attempts, loop.tierBudget = e.aggregateAttemptBudget(
		loop.plan, loop.providerFilter, loop.regionFilter, publicModel, loop.allowed, loop.excluded, loop.eligible,
	)
	if loop.attempts > maxExhaustiveAttempts {
		loop.attempts = maxExhaustiveAttempts
	}
	if loop.tierBudget > loop.attempts {
		loop.tierBudget = loop.attempts
	}
	if loop.tierBudget > 0 {
		loop.tierAttempts = make(map[int]int)
	} else {
		loop.tierAttempts = nil
	}
}

func (e ChatExecutor) newRouteLoop(ctx context.Context, prefer, providerFilter string, req translate.ChatRequest) routeLoop {
	aggPlan := aggregatePlanFrom(ctx)
	prefer, providerFilter, regionFilter, routing := e.prepareRouting(ctx, prefer, providerFilter, req, aggPlan)
	allowed := allowedProvidersFrom(ctx)
	// Capture the aggregate resolver once from the immutable per-request plan.
	// If a plan exists, the public model is virtual and must not be pinned by a
	// provider prefix; the plan's members already carry provider/region.
	var resolver func(Item) string
	if aggPlan != nil {
		resolver = aggPlan.resolver()
		providerFilter, regionFilter = "", ""
		switch routing.Source {
		case routingSticky:
			// Keep the cache-affine binding. The public ID is virtual, so the
			// account was already validated against the plan's members in
			// prepareRouting; prefer selects it without re-imposing a provider.
			prefer = routing.BoundAccount
		case routingPin:
			// An explicit pin is useful only when the pinned account can serve
			// a member of this logical model.
			if e.Pool != nil {
				if pinned, ok := e.Pool.ByID(prefer); ok && aggPlan.CanServeAccount(pinned) {
					break
				}
			}
			prefer = ""
			routing = routingPlan{Source: routingPool, SessionKey: routing.SessionKey, PublicModel: req.Model}
		default:
			prefer = ""
			routing = routingPlan{Source: routingPool, SessionKey: routing.SessionKey, PublicModel: req.Model}
		}
	}
	// A model-name region prefix (e.g. "workbuddy-cn/model") sets an explicit
	// region that overrides sticky-session and pin-derived regions. It
	// coexists with key grants: routeBaseMatches enforces both filters
	// independently, so a prefix that conflicts with a grant yields no
	// candidates and a clean error.
	if modelRegion := regionFilterFromContext(ctx); modelRegion != "" {
		regionFilter = modelRegion
	} else if providerFilter != "" {
		// A key whose grants narrow the selected family to exactly one region
		// pre-seeds the region filter: scheduling never even considers accounts
		// of other regions — including a pin to an out-of-grant account (the
		// grant overrides the pinned account's region, so the pin falls back
		// into the granted region) and every failover hop.
		if granted, narrowed := keyGrantedSingleRegion(providerFilter, allowed); narrowed {
			regionFilter = granted
		}
	}
	if aggPlan == nil && regionFilter == "" && prefer != "" && e.Pool != nil {
		if pinnedItem, ok := e.Pool.ByID(prefer); ok {
			regionFilter = pinRegion("", pinnedItem.Region)
		}
	}
	// Per-model failover settings win over the executor global attempt budget.
	// Aggregated routes count concrete (account, member) pairs because one
	// account may expose multiple models behind one logical ID.
	var attempts int
	var tierBudget int
	if aggPlan != nil {
		attempts, tierBudget = e.aggregateAttemptBudget(aggPlan, providerFilter, regionFilter, req.Model, allowed, nil, nil)
	} else {
		attempts = e.attemptsFor(providerFilter, regionFilter, req.Model, allowed, nil)
	} // Applies to aggregated routes as well: exhaustive (MaxAttempts=0) and
	// priority-tier multiplication both walk candidates, so they share the
	// same per-request cap as plain routes.
	if attempts > maxExhaustiveAttempts {
		attempts = maxExhaustiveAttempts
	}
	if tierBudget > attempts {
		tierBudget = attempts
	}
	loop := routeLoop{
		requestID:      RequestIDFromContext(ctx),
		prefer:         prefer,
		providerFilter: providerFilter,
		regionFilter:   regionFilter,
		routing:        routing,
		excluded:       map[string]struct{}{},
		allowed:        allowed,
		resolver:       resolver,
		plan:           aggPlan,
		attempted:      map[string]map[string]struct{}{},
		attempts:       attempts,
		ctx:            ctx,
		kindBudget:     NewKindBudget(e.effectiveRetryPolicy()),
		deadline:       time.Now().Add(e.routeWallClockBudget()),
	}
	if tierBudget > 0 {
		loop.tierAttempts = make(map[int]int)
		loop.tierBudget = tierBudget
	}
	if routing.Source == routingPin {
		loop.pinned = prefer
	}
	// Freeze the candidate snapshot, protocol requirement and budgets before
	// the first attempt. Later picks may consume candidates, but they must not
	// rewrite the policy under which an in-flight attempt is judged.
	var frozenCandidates []AttemptCandidate
	if e.Pool != nil {
		limit := attempts
		if limit < 1 {
			limit = e.Pool.Len()
		}
		query := e.routeQuery(prefer, providerFilter, regionFilter, req.Model, allowed, nil, nil, aggPlan)
		if aggPlan == nil {
			for _, candidate := range e.Pool.ReadyItems(query) {
				if len(frozenCandidates) >= limit {
					break
				}
				frozenCandidates = append(frozenCandidates, AttemptCandidate{
					AccountID: candidate.ID, Provider: candidate.Provider, Region: candidate.Region,
					Model: req.Model,
				})
			}
		} else {
			// An aggregate logical model is virtual: freeze each reachable
			// concrete member/model pair, not the virtual ID, so failure
			// accounting and cooldown decisions keep the member identity.
			members := aggPlan.routingMembers()
			for _, candidate := range e.Pool.ReadyItems(query) {
				for _, member := range members {
					if len(frozenCandidates) >= limit {
						break
					}
					if member.AccountID != "" && member.AccountID != candidate.ID {
						continue
					}
					if member.Region != "" && NormalizeRegion(member.Region) != NormalizeRegion(candidate.Region) {
						continue
					}
					if aggregateMemberProvider(member.Provider) != aggregateMemberProvider(candidate.Provider) {
						continue
					}
					if !itemHasModel(candidate, member.Model) {
						continue
					}
					memberQuery := query
					memberQuery.PublicModel = member.Model
					memberQuery.ModelResolver = nil
					memberQuery.PriorityResolver = nil
					memberQuery.WeightResolver = nil
					if !routeMatches(candidate, memberQuery) {
						continue
					}
					memberID := member.Model
					if member.ID != 0 {
						memberID = strconv.FormatInt(member.ID, 10)
					} else if member.AccountID != "" {
						memberID = member.AccountID + ":" + member.Model
					}
					frozenCandidates = append(frozenCandidates, AttemptCandidate{
						AccountID: candidate.ID, Provider: candidate.Provider, Region: candidate.Region,
						Model: member.Model, Member: memberID,
					})
				}
			}
		}
	}
	allowFallbacks := true
	if aggPlan != nil {
		allowFallbacks = aggPlan.AllowFallbacks
	}
	loop.attemptPlan = AttemptPlan{
		RequestID:      loop.requestID,
		Deadline:       loop.deadline,
		Candidates:     frozenCandidates,
		Protocol:       rawProtocolFromContext(ctx),
		Capability:     rawCapabilityFromContext(ctx),
		AllowFallbacks: allowFallbacks,
		MemberBudget:   loop.attempts,
		AccountBudget:  loop.attempts,
		RetryBudget:    e.effectiveRetryPolicy(),
		SessionKey:     loop.routing.SessionKey,
		PinFirstSeat:   loop.routing.Source == routingPin || loop.routing.Source == routingSticky,
		CooldownScope:  CoolScopeAccount,
	}
	// Keep legacy fields in sync with the frozen plan.
	loop.attemptPlan.KindBudgetLeft = 1
	return loop
}

// tryLazyCatalogRefresh reports whether it forced a catalog refresh for this
// attempt. It only runs for a model miss, never for an exhausted quota or a
// saturated pool: those are real routing failures, not stale catalogs.
func (l *routeLoop) tryLazyCatalogRefresh(e ChatExecutor, publicModel string, pickErr error) bool {
	if l.refreshed || e.CatalogRefresher == nil || e.Pool == nil || l.ctx == nil {
		return false
	}
	var executionErr *ExecutionError
	if !errors.As(pickErr, &executionErr) || executionErr.Classified.Kind != accounts.KindModelNotAvailable {
		return false
	}
	if !allowLazyCatalogRefresh(publicModel, l.providerFilter, l.regionFilter) {
		return false
	}
	l.refreshed = true
	ids := make([]string, 0, 8)
	// Failover refresh only needs identity filters — avoid Items() clones.
	e.Pool.ForEach(func(item Item) bool {
		if _, skip := l.excluded[item.ID]; skip {
			return true
		}
		if l.providerFilter != "" && itemProvider(item) != l.providerFilter {
			return true
		}
		if l.regionFilter != "" && accounts.NormalizeRegion(item.Region) != l.regionFilter {
			return true
		}
		if !providerAllowed(itemProvider(item), item.Region, l.allowed) {
			return true
		}
		if l.eligible != nil && !l.eligible(item) {
			return true
		}
		ids = append(ids, item.ID)
		return true
	})
	if len(ids) == 0 {
		return false
	}
	// The refresh is bound to this attempt but must not outlive the caller's
	// request. A dead upstream gets 12s; a healthy catalog returns in one
	// provider round trip.
	refreshCtx, cancel := context.WithTimeout(l.ctx, 12*time.Second)
	defer cancel()
	e.CatalogRefresher(refreshCtx, ids)
	return true
}

// selectNext chooses a candidate without consuming an attempt. MaxInFlight is
// an account scheduling constraint, not a gateway rate limiter: when every
// eligible account is saturated, the request waits for a pool slot/state
// change and re-picks instead of returning a synthetic local 429.
func (l *routeLoop) selectNext(e ChatExecutor, publicModel string) (Item, error) {
	waitCtx := l.ctx
	if waitCtx == nil {
		waitCtx = context.Background()
	}
	for {
		// Snapshot before scanning: a release between PickRoute and the wait
		// closes this channel and turns the wait into an immediate re-pick.
		var changed <-chan struct{}
		if e.Pool != nil {
			changed = e.Pool.StateChanged()
		}
		item, err := l.selectNextAttempt(e, publicModel)
		if err == nil || !capacityError(err) || changed == nil {
			return item, err
		}
		// Streaming routes keep their client context for the response body.
		// Apply the routing deadline locally once the request has to queue.
		if deadline, ok := waitCtx.Deadline(); !l.deadline.IsZero() && (!ok || l.deadline.Before(deadline)) {
			var cancel context.CancelFunc
			waitCtx, cancel = context.WithDeadline(waitCtx, l.deadline)
			defer cancel()
		}
		select {
		case <-changed:
			continue
		case <-waitCtx.Done():
			return Item{}, NewExecutionError(routeDeadlineClassified(), waitCtx.Err())
		}
	}
}

// selectNextAttempt performs one candidate scan, including lazy catalog
// refresh and the sticky-session escape scope. It never sleeps.
func (l *routeLoop) selectNextAttempt(e ChatExecutor, publicModel string) (Item, error) {
	if l.wallClockExpired() {
		return Item{}, NewExecutionError(routeDeadlineClassified(), nil)
	}
	item, err := e.pick(l.requestID, l.prefer, l.providerFilter, l.regionFilter, publicModel, l.allowed, l.excluded, l.eligible, l.plan, l.skipAttempted)
	// A model that appeared upstream after the last catalog snapshot looks
	// exactly like a permanently missing model. Refresh the candidate accounts
	// once, then re-pick against the new snapshots. The gate keeps a stream of
	// typo'd requests from probing every account on every attempt.
	if err != nil && l.tryLazyCatalogRefresh(e, publicModel, err) {
		item, err = e.pick(l.requestID, l.prefer, l.providerFilter, l.regionFilter, publicModel, l.allowed, l.excluded, l.eligible, l.plan, l.skipAttempted)
	}
	if err != nil {
		// Sticky routing pins the bound provider and region before this pick.
		// When that pin has no ready seat, widen only as far as the failure
		// permits: capacity stays inside the same provider deployment, cooling
		// stays inside the same region, and a bare-model quota escape may cross
		// both. The widened scope is provisional until Pool.Acquire succeeds.
		if l.routing.Source == routingSticky && l.index == 0 && l.pinned == "" && (l.plan == nil || l.plan.AllowFallbacks) {
			pinnedProvider, pinnedRegion := l.providerFilter, l.regionFilter
			if pinnedProvider == "" && l.plan != nil && l.routing.BoundAccount != "" && e.Pool != nil {
				if pinned, ok := e.Pool.ByID(l.routing.BoundAccount); ok {
					pinnedProvider = itemProvider(pinned)
					pinnedRegion = accounts.NormalizeRegion(pinned.Region)
				}
			}
			allowQuotaEscape := (l.plan != nil && l.plan.AllowFallbacks) || (l.plan == nil && !l.routing.ProviderScoped)
			scope, escapeReason := stickyPinnedProviderExhausted(err, allowQuotaEscape)
			if scope == stickyEscapeSameRegion && l.routing.ProviderScoped {
				scope = stickyEscapeSameProviderRegion
			}
			if scope == stickyEscapeSameProviderRegion && pinnedProvider == "" {
				scope = stickyEscapeNone
			}
			providerFilter, regionFilter := "", ""
			switch scope {
			case stickyEscapeSameProviderRegion:
				providerFilter = pinnedProvider
				regionFilter = pinnedRegion
			case stickyEscapeSameRegion:
				regionFilter = pinnedRegion
			case stickyEscapeAny:
				// Leave both filters empty.
			}
			if scope != stickyEscapeNone &&
				e.scopeHasCapacity(providerFilter, regionFilter, publicModel, l.allowed, l.eligible, l.plan) {
				// Commit the escape reason only after a slot is acquired. A
				// concurrent loser must not look like it actually left the pin.
				l.pendingEscapeReason = escapeReason
				l.prefer = ""
				l.providerFilter = providerFilter
				l.regionFilter = regionFilter
				l.regionPinned = false
				if l.plan != nil {
					e.applyAggregateAttemptBudget(l, publicModel)
				} else {
					l.attempts = e.attemptsFor(l.providerFilter, l.regionFilter, publicModel, l.allowed, l.eligible, l.resolver)
				}
				item, err = e.pick(l.requestID, l.prefer, l.providerFilter, l.regionFilter, publicModel, l.allowed, l.excluded, l.eligible, l.plan, l.skipAttempted)
			}
		}
		if err != nil {
			return Item{}, err
		}
	}
	return item, nil
}

// beginAttempt commits a selected candidate after its in-flight slot was
// acquired. Attempt indexes, routing observations, region pinning, and escape
// statistics all move here so a lost Acquire race consumes none of them.
func (l *routeLoop) beginAttempt(e ChatExecutor, item Item, publicModel string) int {
	if l.pendingEscapeReason != "" {
		l.routing.Source = routingPool
		if e.SessionAffinity != nil {
			e.SessionAffinity.RecordEscape(l.pendingEscapeReason)
		}
		l.pendingEscapeReason = ""
	}
	l.rememberPickedAttempt(item, publicModel)
	attemptIndex := l.index
	e.observeRouting(&l.routing, item.ID)
	l.prefer = ""
	// Pin the first pick's region so a mixed-region pool does not flip regions
	// while rotating within one request. The attempt budget was computed over
	// every eligible candidate before this pick and must not shrink here:
	// shrinking it to the pinned region's account count can leave a failed
	// request with no failover hop at all, even though another provider or
	// region is healthy. A failure releases the pin in exclude/failover.
	if l.plan == nil && l.regionFilter == "" {
		l.regionFilter = pinRegion(l.regionFilter, item.Region)
		l.regionPinned = true
	}
	l.index++
	return attemptIndex
}

// pickNext preserves the synchronous select+begin contract used by route tests
// and direct callers that do not reserve a Pool slot themselves. Production
// request loops use selectNext, Acquire, then beginAttempt.
func (l *routeLoop) pickNext(e ChatExecutor, publicModel string) (Item, int, error) {
	item, err := l.selectNext(e, publicModel)
	if err != nil {
		return Item{}, l.index, err
	}
	return item, l.beginAttempt(e, item, publicModel), nil
}

func (l *routeLoop) skipAttempted(item Item, model string) bool {
	if l == nil || len(l.attempted) == 0 || strings.TrimSpace(model) == "" {
		return false
	}
	_, ok := l.attempted[item.ID][CanonicalModelID(model)]
	return ok
}

func (l *routeLoop) rememberPickedAttempt(item Item, fallbackModel string) {
	if l == nil || l.plan == nil {
		return
	}
	model := fallbackModel
	if resolved := l.plan.resolverAt(time.Now(), l.skipAttempted)(item); resolved != "" {
		model = resolved
	}
	l.currentItemID = item.ID
	l.currentModel = model
	l.currentTier, l.currentTierOK = l.plan.PriorityForModel(item, model)
}

func (l *routeLoop) rememberFailedAttempt(item Item) {
	if l == nil || l.plan == nil {
		return
	}
	model := ""
	if l.currentItemID == item.ID {
		model = l.currentModel
	}
	if model == "" && l.resolver != nil {
		model = l.resolver(item)
	}
	if model == "" {
		return
	}
	if l.attempted == nil {
		l.attempted = map[string]map[string]struct{}{}
	}
	if l.attempted[item.ID] == nil {
		l.attempted[item.ID] = map[string]struct{}{}
	}
	l.attempted[item.ID][CanonicalModelID(model)] = struct{}{}
}

// attemptModel returns the concrete model used for this item. It snapshots
// the member chosen before dispatch so a post-failure resolver cannot report
// a different live member as the one that failed.
func (l routeLoop) attemptModel(item Item, req translate.ChatRequest) string {
	if l.currentModel != "" && (l.currentItemID == "" || l.currentItemID == item.ID) {
		return l.currentModel
	}
	if l.resolver != nil {
		if model := l.resolver(item); model != "" {
			return model
		}
	}
	return req.Model
}

// dispatchRequest returns the request for this attempt with an aggregated
// virtual model resolved to the concrete model chosen for this item. It only
// touches the local copy of the request; the shared Item is never modified.
func (l routeLoop) dispatchRequest(item Item, req translate.ChatRequest) translate.ChatRequest {
	req.Model = l.attemptModel(item, req)
	return req
}

func (l *routeLoop) attemptIdentity(classified Classified) AttemptCandidate {
	if l == nil {
		return AttemptCandidate{}
	}
	itemID := strings.TrimSpace(l.currentItemID)
	provider := strings.TrimSpace(l.providerFilter)
	if candidate, ok := l.attemptPlan.CandidateFor(itemID); ok {
		if candidate.Provider != "" {
			provider = candidate.Provider
		}
	}
	model := strings.TrimSpace(classified.Model)
	if model == "" {
		model = strings.TrimSpace(l.currentModel)
	}
	return AttemptCandidate{
		AccountID: itemID, Provider: provider, Region: l.regionFilter,
		Model: model, Member: strings.TrimSpace(l.currentModel),
	}
}

func (l *routeLoop) canFailover(classified Classified) bool {
	if l == nil || !classified.Failover || l.index >= l.attempts {
		return false
	}
	if l.wallClockExpired() {
		return false
	}
	plan := l.attemptPlan
	if plan.RequestID == "" && plan.Deadline.IsZero() && plan.CandidateCount() == 0 && plan.AccountBudget == 0 {
		// Direct routeLoop tests construct a minimal loop without newRouteLoop.
		plan = AttemptPlan{
			AllowFallbacks: true, Deadline: l.deadline, AccountBudget: l.attempts,
			RetryBudget: DefaultRetryPolicy(), CooldownScope: coolScopeFor(classified),
		}
	}
	key := budgetKey(classified)
	kindLeft := 1
	if l.kindBudget != nil {
		kindLeft = l.kindBudget.remaining(key)
	}
	identity := l.attemptIdentity(classified)
	committed := streamHeadersCommitted(l.ctx)
	plan = plan.WithAttemptState(AttemptState{
		HasPeer: l.index < l.attempts, KindBudgetLeft: kindLeft,
		StreamHeadersCommitted: committed, CooldownScope: coolScopeFor(classified),
	})
	outcome := AttemptOutcome{
		Stage: AttemptStageDispatch, AccountID: identity.AccountID, Provider: identity.Provider,
		Model: firstNonEmpty(classified.Model, identity.Model), Member: identity.Member,
		ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorSource: classified.Source,
		ErrorMessage: classified.Message, Status: classified.Status, Type: classified.Type,
		FailoverAllowed: classified.Failover, Cooldown: classified.Cooldown,
		RetryAfter: classified.RetryAfter, ClientResponseCommitted: committed,
	}
	decision := DecideAttempt(plan, outcome)
	if decision.Action == ActionTerminal {
		return false
	}
	// Consume the kind budget only when we will actually hop.
	if l.kindBudget != nil && !l.kindBudget.Consume(key) {
		return false
	}
	return true
}

func (l *routeLoop) wallClockExpired() bool {
	return l != nil && !l.deadline.IsZero() && time.Now().After(l.deadline)
}

func routeDeadlineClassified() Classified {
	return Classified{
		Kind: accounts.KindUnavailable, Status: http.StatusGatewayTimeout,
		Code: "route_deadline", Type: "api_error", Message: "route wall-clock budget exhausted",
	}
}

// routeWallClockBudget caps the entire failover walk so stacked first-byte
// timeouts cannot hold a personal client for many minutes. An explicit
// RouteWallClock wins; otherwise derive 3× first-byte (floor 2m, cap 5m).
func (e ChatExecutor) routeWallClockBudget() time.Duration {
	wall := e.RouteWallClock
	if _, live, ok := e.reliabilitySnapshot(); ok {
		wall = live
	}
	if wall > 0 {
		return wall
	}
	fb := e.StreamFirstByte
	if fb <= 0 {
		fb = 90 * time.Second
	}
	budget := 3 * fb
	if budget < 2*time.Minute {
		budget = 2 * time.Minute
	}
	if budget > 5*time.Minute {
		budget = 5 * time.Minute
	}
	return budget
}

func (e ChatExecutor) reliabilitySnapshot() (RetryPolicy, time.Duration, bool) {
	if e.Reliability == nil {
		return RetryPolicy{}, 0, false
	}
	return e.Reliability.Snapshot()
}

func (e ChatExecutor) effectiveRetryPolicy() RetryPolicy {
	policy := e.RetryPolicy
	if live, _, ok := e.reliabilitySnapshot(); ok {
		policy = live
	}
	normalized, err := NormalizeReliabilitySettings(ReliabilitySettings{Retry: policy})
	if err != nil {
		return DefaultRetryPolicy()
	}
	return normalized.Retry
}

// ApplyReliabilitySettings installs circuit / retry / wall-clock onto the
// live pool and executor.
func (e *ChatExecutor) ApplyReliabilitySettings(settings ReliabilitySettings) {
	if e == nil {
		return
	}
	normalized, err := NormalizeReliabilitySettings(settings)
	if err != nil {
		normalized = PersonalReliabilitySettings()
	}
	if e.Pool != nil {
		e.Pool.SetCircuitPolicy(normalized.Circuit)
	}
	e.RetryPolicy = normalized.Retry
	if normalized.WallClockSeconds > 0 {
		e.RouteWallClock = time.Duration(normalized.WallClockSeconds) * time.Second
	} else {
		e.RouteWallClock = 0
	}
	// Copies of this executor (gateway handler, console snapshot) read the
	// shared pointer, so publish there as well.
	e.Reliability.Set(normalized.Retry, e.RouteWallClock)
}

// RoutingHealth builds a console snapshot of reliability + adaptive state.
func (e ChatExecutor) RoutingHealth() RoutingHealth {
	settings := PersonalReliabilitySettings()
	settings.Retry = e.effectiveRetryPolicy()
	wall := e.RouteWallClock
	if _, live, ok := e.reliabilitySnapshot(); ok {
		wall = live
	}
	if wall > 0 {
		settings.WallClockSeconds = int(wall / time.Second)
	}
	health := RoutingHealth{
		RetryPolicy:  settings.Retry,
		WallClockSec: settings.WallClockSeconds,
	}
	if e.Pool != nil {
		circuit := e.Pool.CircuitPolicySnapshot()
		health.CircuitPolicy = CircuitPolicyView{
			Auth: circuit.Auth, Quota: circuit.Quota, NotReady: circuit.NotReady,
			RateLimit: circuit.RateLimit, Unavailable: circuit.Unavailable, Default: circuit.Default,
			WindowSeconds: int(circuit.Window / time.Second),
		}
		health.Adaptive = e.Pool.AdaptiveViews()
		health.Circuits = e.Pool.CircuitCountViews()
	}
	return health
}

func (l *routeLoop) exclude(item Item) {
	l.excluded[item.ID] = struct{}{}
	// A cross-provider route (no explicit provider filter) must be able to
	// leave the region its first pick happened to choose; otherwise a bare
	// model shared by several providers stays pinned to one supplier.
	//
	// A provider-scoped route keeps its region pin: Qoder global and CN are
	// isolated upstreams (different catalogs/quota pools), and existing
	// behavior explicitly forbids global -> CN failover. Aggregated routes
	// carry their own provider/region per member and never pin here.
	if l.regionPinned && l.providerFilter == "" {
		l.regionFilter = ""
		l.regionPinned = false
	}
}

// failover records an upstream failure and excludes the account. On a
// cross-provider route exclude also releases the implicit region pin, so the
// next pick can leave the first supplier's region. Provider-scoped routes keep
// their region pin.
//
// A sticky binding is invalidated on failover (401/429/5xx and other
// failover-classified failures), including after a sticky escape. The next
// request then rebinds to a healthy account instead of retrying the dead one
// first; a successfully retried request rebinds through bindSession. This
// mirrors mature gateways' session affinity: sticky on the cache-hit path,
// failover invalidates the binding.
func (l *routeLoop) failover(e ChatExecutor, item Item) {
	l.rememberFailedAttempt(item)
	l.noteTierFailure(e, item)
	// For an aggregate route, the failed unit is a concrete member, not the
	// whole account. If another member on the same account is still live,
	// leave the account eligible so the next pick can resolve that member.
	if _, alreadyExcluded := l.excluded[item.ID]; !alreadyExcluded && l.canServeAnotherMember(e, item) {
		return
	}
	l.exclude(item)
	// Any non-pin route that already carries a session key can have a stale
	// binding (including a sticky-escape that started on another account).
	// Invalidate it so the next turn does not retry the failed account first.
	if l.routing.Source != routingPin && l.routing.SessionKey != "" && e.SessionAffinity != nil {
		e.SessionAffinity.Forget(l.routing.SessionKey)
	}
}

func (l *routeLoop) canServeAnotherMember(e ChatExecutor, item Item) bool {
	if l == nil || l.plan == nil || e.Pool == nil {
		return false
	}
	current, ok := e.Pool.ByID(item.ID)
	return ok && l.plan.CanServeAccountAt(current, time.Now(), l.skipAttempted)
}

// noteTierFailure gives each priority tier its own retry budget. Once the
// budget is consumed, the remaining accounts in that tier are excluded so the
// next pick can reach a lower-priority provider instead of retrying every
// sibling account of the same provider.
func (l *routeLoop) noteTierFailure(e ChatExecutor, item Item) {
	if l.plan == nil || e.effectivePlanStrategy(l.plan) != accounts.AggregationPriority || l.tierAttempts == nil || e.Pool == nil {
		return
	}
	tier, ok := 0, false
	if l.currentTierOK && (l.currentItemID == "" || l.currentItemID == item.ID) {
		tier, ok = l.currentTier, true
	}
	if !ok {
		tier, ok = l.plan.Priority(item)
	}
	if !ok {
		return
	}
	l.tierAttempts[tier]++
	if l.tierAttempts[tier] < l.tierBudget {
		return
	}
	// Priority only reads provider/region/Models membership; skip Items() clones.
	e.Pool.ForEach(func(candidate Item) bool {
		if candidateTier, ok := l.plan.Priority(candidate); ok && candidateTier == tier {
			l.excluded[candidate.ID] = struct{}{}
		}
		return true
	})
}

func (l routeLoop) headerAccount(item Item, attemptIndex int) string {
	if attemptIndex == 0 && l.pinned != "" {
		return l.pinned
	}
	return item.ID
}

func (l routeLoop) resultProvider(item Item) string {
	return firstNonEmpty(item.Provider, "qoder")
}

func (l routeLoop) pickFailure(err error) (int, string, string, error) {
	if l.lastErr != nil {
		return l.index, lastAccountID(l.excluded), l.providerFilter, l.lastErr
	}
	return 0, "", "", err
}

// releaseCloser runs release exactly once when the body is closed, so a
// successful stream keeps its Acquire until the caller finishes reading.
type releaseCloser struct {
	io.ReadCloser
	once    sync.Once
	release func()
}

func (c *releaseCloser) Close() error {
	err := c.ReadCloser.Close()
	if c.release != nil {
		c.once.Do(c.release)
	}
	return err
}

func (e ChatExecutor) acquireInFlight(requestID, id string) bool {
	if e.Pool == nil {
		if e.OnInFlightAcquire != nil && requestID != "" && id != "" {
			e.OnInFlightAcquire(requestID, id)
		}
		return true
	}
	if !e.Pool.Acquire(id) {
		return false
	}
	if e.OnInFlightAcquire != nil && requestID != "" {
		e.OnInFlightAcquire(requestID, id)
	}
	return true
}

func (e ChatExecutor) releaseInFlight(requestID, id string) {
	if e.Pool != nil {
		e.Pool.Release(id)
	}
	if e.OnInFlightRelease != nil && requestID != "" {
		e.OnInFlightRelease(requestID, id)
	}
}

// acquireAttemptSlot acquires the pool account slot for one concrete attempt.
// The returned release function is idempotent. admitted=false with err=nil
// means the account lost a pre-dispatch race or is at its MaxInFlight limit;
// the caller should re-pick without consuming an attempt.
func (e ChatExecutor) acquireAttemptSlot(ctx context.Context, requestID, poolID, provider string) (release func(), admitted bool, err error) {
	_ = ctx
	_ = provider
	if !e.acquireInFlight(requestID, poolID) {
		return func() {}, false, nil
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			e.releaseInFlight(requestID, poolID)
		})
	}, true, nil
}

// excludeProvider removes every account of a saturated provider from this
// request's candidate set so a later provider can still serve it.
func (l *routeLoop) excludeProvider(e ChatExecutor, provider string) {
	if l == nil || e.Pool == nil || strings.TrimSpace(provider) == "" {
		return
	}
	e.Pool.ForEach(func(candidate Item) bool {
		if itemProvider(candidate) == provider {
			l.excluded[candidate.ID] = struct{}{}
		}
		return true
	})
}

// attachInFlightRelease transfers an acquired slot to the response body.
// Close releases the pool id that was Acquired (not a rewritten account id).
func (e ChatExecutor) attachInFlightRelease(resp *http.Response, requestID, poolID string) *http.Response {
	if resp == nil || resp.Body == nil {
		e.releaseInFlight(requestID, poolID)
		return resp
	}
	resp.Body = &releaseCloser{ReadCloser: resp.Body, release: func() { e.releaseInFlight(requestID, poolID) }}
	return resp
}

func (e ChatExecutor) ChatNonStream(ctx context.Context, req translate.ChatRequest, prefer, providerFilter string) (result ChatResult, returnErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	requestCtx := ctx
	routeDeadline := time.Now().Add(e.routeWallClockBudget())
	routeCtx, cancelRoute := context.WithDeadline(ctx, routeDeadline)
	defer cancelRoute()
	loop := e.newRouteLoop(routeCtx, prefer, providerFilter, req)
	loop.deadline = routeDeadline
	defer func() { result.Routing = loop.routing.Source }()
	for loop.index < loop.attempts {
		item, err := loop.selectNext(e, req.Model)
		if err != nil {
			attempts, accountID, provider, pickErr := loop.pickFailure(err)
			if loop.lastErr != nil {
				return ChatResult{AttemptCount: attempts, AccountID: accountID, Provider: provider}, pickErr
			}
			return ChatResult{}, pickErr
		}
		// Acquire with the pool id before any rewrite of item.ID (X-Qoder-Account).
		// A stale selection that loses this race has not consumed an upstream
		// attempt; re-pick so the full account is skipped naturally or capacity
		// 429 is surfaced when no eligible seat remains.
		poolID := item.ID
		release, admitted, admissionErr := e.acquireAttemptSlot(loop.ctx, loop.requestID, poolID, item.Provider)
		if admissionErr != nil {
			loop.lastErr = NewExecutionError(ClassifyError(admissionErr), admissionErr)
			loop.excludeProvider(e, item.Provider)
			continue
		}
		if !admitted {
			// Lost a pre-dispatch race: InFlight already reflects the winner.
			// Do not exclude or consume an attempt. The next pick skips the
			// now-full account and either tries a sibling or returns 429 when the
			// whole eligible scope is saturated.
			continue
		}
		i := loop.beginAttempt(e, item, req.Model)
		if isInProcessItem(item) || e.qoderDirect(item) {
			failedOver := false
			result, _, err := e.chatInProcessNonStreamAttempt(routeCtx, requestCtx, item, loop.dispatchRequest(item, req), i, loop.canFailover, &failedOver)
			if err == nil {
				result.AttemptCount = i + 1
				e.observeRouting(&loop.routing, poolID)
				// Bind the pool account, not the upstream-reported label. A
				// worker response may rewrite X-Qoder-Account, but session
				// affinity and future Pool.ByID lookups are keyed by the pool ID.
				e.bindSession(loop.routing, poolID)
				release()
				return result, nil
			}
			loop.lastErr = err
			if requestContextDone(ctx, err) {
				release()
				return ChatResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, err
			}
			if failedOver {
				release()
				loop.failover(e, item)
				continue
			}
			release()
			return ChatResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, err
		}
		payload, err := json.Marshal(buildWorkerChatPayload(sanitizeForItem(item, loop.dispatchRequest(item, req)), false))
		if err != nil {
			release()
			return ChatResult{}, err
		}
		headerAccount := loop.headerAccount(item, i)
		httpReq, err := e.newWorkerRequest(routeCtx, item, payload, headerAccount)
		if err != nil {
			release()
			return ChatResult{}, err
		}
		started := time.Now()
		attemptCtx := routeCtx
		cancelAttempt := func() {}
		if e.NonStreamTimeout > 0 {
			attemptCtx, cancelAttempt = context.WithTimeout(routeCtx, e.NonStreamTimeout)
		}
		httpReq = httpReq.WithContext(attemptCtx)
		resp, err := e.HTTPClient.Do(httpReq)
		if err != nil && routeCtx.Err() == nil && attemptCtx.Err() != nil &&
			(errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
			err = fmt.Errorf("%w: worker did not finish within %s", providers.ErrNonStreamTimeout, e.NonStreamTimeout)
		}
		if err != nil {
			cancelAttempt()
			finished := time.Now().UTC()
			latency := int(finished.Sub(started).Milliseconds())
			if requestCtx.Err() == nil && errors.Is(routeCtx.Err(), context.DeadlineExceeded) {
				classified := routeDeadlineClassified()
				e.recordAttempt(ctx, accounts.RequestAttempt{
					AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
					Status: accounts.AttemptStatusError, ErrorKind: classified.Kind, ErrorCode: classified.Code,
					ErrorMessage: classified.Message, LatencyMs: &latency,
				})
				release()
				return ChatResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, NewExecutionError(classified, routeCtx.Err())
			}
			if requestContextDone(ctx, err) {
				classified := ClassifyError(err)
				e.recordAttempt(ctx, accounts.RequestAttempt{
					AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
					Status: accounts.AttemptStatusError, ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: truncateErr(err.Error()), LatencyMs: &latency,
				})
				release()
				return ChatResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, err
			}
			classified := ClassifyError(err)
			if classified.Kind == "" {
				classified = Classify(0, err.Error(), "", accounts.KindUnavailable, "")
			}
			loop.lastErr = NewExecutionError(classified, fmt.Errorf("worker %s request failed: %w", item.ID, err))
			e.markClassified(item.ID, classified, loop.attemptModel(item, req))
			if !loop.canFailover(classified) {
				e.recordAttempt(ctx, accounts.RequestAttempt{
					AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
					Status: accounts.AttemptStatusError, ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: truncateErr(loop.lastErr.Error()), LatencyMs: &latency,
				})
				release()
				return ChatResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, loop.lastErr
			}
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
				Status: accounts.AttemptStatusFailover, ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: truncateErr(loop.lastErr.Error()), LatencyMs: &latency,
			})
			release()
			loop.failover(e, item)
			continue
		}
		// Non-stream worker responses are buffered whole; cap them so a
		// pathological upstream cannot pin unbounded memory per request. The
		// idle guard also bounds a body that sends headers and then stalls.
		resp.Body = providers.NewIdleBody(resp.Body, e.StreamIdle)
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxWorkerResponseBytes))
		resp.Body.Close()
		cancelAttempt()
		if readErr != nil {
			finished := time.Now().UTC()
			latency := int(finished.Sub(started).Milliseconds())
			if requestCtx.Err() == nil && errors.Is(routeCtx.Err(), context.DeadlineExceeded) {
				classified := routeDeadlineClassified()
				e.recordAttempt(ctx, accounts.RequestAttempt{
					AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
					Status: accounts.AttemptStatusError, ErrorKind: classified.Kind, ErrorCode: classified.Code,
					ErrorMessage: classified.Message, LatencyMs: &latency,
				})
				release()
				return ChatResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, NewExecutionError(classified, routeCtx.Err())
			}
			if requestContextDone(ctx, readErr) {
				classified := ClassifyError(readErr)
				e.recordAttempt(ctx, accounts.RequestAttempt{
					AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
					Status: accounts.AttemptStatusError, ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: truncateErr(readErr.Error()), LatencyMs: &latency,
				})
				release()
				return ChatResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, NewExecutionError(classified, readErr)
			}
			classified := ClassifyError(readErr)
			if classified.Kind == "" {
				classified = Classify(0, readErr.Error(), "", accounts.KindUnavailable, "")
			}
			loop.lastErr = NewExecutionError(classified, fmt.Errorf("worker %s response read failed: %w", item.ID, readErr))
			e.markClassified(item.ID, classified, loop.attemptModel(item, req))
			if !loop.canFailover(classified) {
				e.recordAttempt(ctx, accounts.RequestAttempt{
					AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
					Status: accounts.AttemptStatusError, ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: truncateErr(readErr.Error()), LatencyMs: &latency,
				})
				release()
				return ChatResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, loop.lastErr
			}
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
				Status: accounts.AttemptStatusFailover, ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: truncateErr(readErr.Error()), LatencyMs: &latency,
			})
			release()
			loop.failover(e, item)
			continue
		}
		finished := time.Now().UTC()
		latency := int(finished.Sub(started).Milliseconds())
		if account := resp.Header.Get("X-Qoder-Account"); account != "" {
			item.ID = account
		}
		poolItem := item
		poolItem.ID = poolID
		if resp.StatusCode >= 300 {
			msg := strings.TrimSpace(string(body))
			classified := classifyWorkerErr(resp, msg)
			loop.lastErr = NewExecutionError(classified, nil)
			if classified.Kind == accounts.KindModelNotAvailable {
				e.handleModelAvailabilityFailure(RequestIDFromContext(ctx), "worker_non_stream", poolID, loop.attemptModel(item, req), classified)
			}
			e.markClassified(poolID, classified, loop.attemptModel(item, req))
			status := accounts.AttemptStatusError
			if loop.canFailover(classified) {
				status = accounts.AttemptStatusFailover
				loop.failover(e, poolItem)
				e.recordAttempt(ctx, accounts.RequestAttempt{
					AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
					Status: status, HTTPStatus: ptrInt(resp.StatusCode), ErrorKind: classified.Kind, ErrorCode: classified.Code,
					ErrorMessage: truncateErr(msg), LatencyMs: &latency,
				})
				release()
				continue
			}
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
				Status: status, HTTPStatus: ptrInt(resp.StatusCode), ErrorKind: classified.Kind, ErrorCode: classified.Code,
				ErrorMessage: truncateErr(msg), LatencyMs: &latency,
			})
			release()
			return ChatResult{AttemptCount: i + 1, AccountID: item.ID, Provider: loop.resultProvider(item)}, loop.lastErr
		}
		result, err := decodeChatResult(req, body)
		if err != nil {
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
				Status: accounts.AttemptStatusError, HTTPStatus: ptrInt(resp.StatusCode),
				ErrorKind: accounts.KindUnavailable, ErrorMessage: truncateErr(err.Error()), LatencyMs: &latency,
			})
			release()
			return ChatResult{AttemptCount: i + 1, AccountID: item.ID, Provider: loop.resultProvider(item)}, err
		}
		result.AccountID = item.ID
		result.Provider = loop.resultProvider(item)
		result.AttemptCount = i + 1
		result.ReasoningLevel = RequestedReasoningLevel(req)
		if result.ReasoningLevel != "" {
			logResolvedReasoning(ctx, "chat_non_stream", item, req.Model, result.ReasoningLevel)
		}
		e.observeRouting(&loop.routing, poolID)
		e.bindSession(loop.routing, poolID)
		e.markOKLatency(poolID, loop.attemptModel(item, req), latency)
		e.recordAttempt(ctx, accounts.RequestAttempt{
			AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
			Status: accounts.AttemptStatusOK, HTTPStatus: ptrInt(resp.StatusCode), LatencyMs: &latency,
			PromptTokens: ptrInt(result.PromptTokens), CompletionTokens: ptrInt(result.CompletionTokens),
			UsageSource: result.UsageSource,
		})
		release()
		return result, nil
	}
	if loop.lastErr == nil {
		loop.lastErr = fmt.Errorf("no worker accounts available")
	}
	return ChatResult{AttemptCount: loop.attempts}, loop.lastErr
}

// sanitizeForItem applies the account-level system-prompt policy. Provider
// families with upstream content screening (WorkBuddy) strip caller system
// prompts. caller/harness system text always
// passes through. WorkBuddy still needs a leading system slot when the body
// has none (code 11128); that placeholder is added in the adapter, not here.
func sanitizeForItem(item Item, req translate.ChatRequest) translate.ChatRequest {
	req.Model = AccountModelID(item, req.Model)
	if native := NativeModelID(item, req.Model); native != "" {
		req.Model = native
	}
	return req
}

func (e ChatExecutor) chatInProcessNonStreamAttempt(ctx, requestCtx context.Context, item Item, req translate.ChatRequest, attemptIndex int, canFailover func(Classified) bool, failedOver *bool) (out ChatResult, class Classified, returnErr error) {
	// A provider adapter is third-party-facing code. A panic there must become
	// one failed account attempt, not a broken HTTP handler that the client
	// experiences as a silent hang. The route loop can then fail over to the
	// next account.
	defer func() {
		if recovered := recover(); recovered != nil {
			class = Classified{
				Kind: accounts.KindUnavailable, Status: http.StatusBadGateway,
				Code: "provider_panic", Type: "api_error",
				Message:  fmt.Sprintf("provider %s panicked: %v", item.Provider, recovered),
				Failover: true, Cooldown: 5 * time.Second,
			}
			returnErr = NewExecutionError(class, fmt.Errorf("provider %s panic: %v", item.Provider, recovered))
			out = ChatResult{AccountID: item.ID, Provider: item.Provider}
			if canFailover != nil && canFailover(class) && failedOver != nil {
				*failedOver = true
			}
		}
	}()
	adapter, _ := e.Providers.Get(itemProvider(item))
	if adapter.Chat == nil && adapter.NativeAnthropicNonStream == nil && adapter.NativeChatNonStream == nil {
		return ChatResult{}, Classified{}, fmt.Errorf("provider %s does not implement chat", item.Provider)
	}
	parent := ctx
	attemptCtx := ctx
	if e.NonStreamTimeout > 0 {
		var cancel context.CancelFunc
		attemptCtx, cancel = context.WithTimeout(parent, e.NonStreamTimeout)
		defer cancel()
	}
	started := time.Now()
	var outcome providers.ChatOutcome
	var nativeJSON json.RawMessage
	var nativeProtocol string
	var resolved providers.ResolvedChat
	var err error
	if req.Protocol == translate.ClientProtocolAnthropic && adapter.NativeAnthropicNonStream != nil {
		if raw := rawAnthropicBodyFromContext(ctx); len(raw) > 0 {
			options := providers.RequestOptions{
				Model: NativeModelID(item, AccountModelID(item, req.Model)),
			}
			nativeJSON, resolved, err = adapter.NativeAnthropicNonStream.MessagesNonStreamRaw(attemptCtx, item.ID, raw, req, options)
			if errors.Is(err, providers.ErrUnsupported) {
				nativeJSON = nil
				// PreferNativeAnthropic + non-custom: capability miss, no ChatRequest rebuild.
				// custom keeps fallback for multi-protocol accounts.
				if !(adapter.PreferNativeAnthropic() && adapter.ID != "custom") {
					outcome, err = chatNonStreamFallback(attemptCtx, adapter, item, req)
				}
			} else if err == nil {
				nativeProtocol = translate.ClientProtocolAnthropic
			}
		} else {
			outcome, err = chatNonStreamFallback(attemptCtx, adapter, item, req)
		}
	} else if adapter.PreferNativeChatNonStream() {
		if raw := rawChatBodyFromContext(ctx); len(raw) > 0 {
			options := providers.RequestOptions{
				Model: NativeModelID(item, AccountModelID(item, req.Model)),
			}
			nativeJSON, resolved, err = adapter.NativeChatNonStream.ChatNonStreamRaw(attemptCtx, item.ID, raw, req, options)
			if errors.Is(err, providers.ErrUnsupported) {
				nativeJSON = nil
				if adapter.ID == "custom" {
					outcome, err = chatNonStreamFallback(attemptCtx, adapter, item, req)
				}
			} else if err == nil {
				nativeProtocol = translate.ClientProtocolChat
			}
		} else {
			outcome, err = chatNonStreamFallback(attemptCtx, adapter, item, req)
		}
	} else {
		outcome, err = chatNonStreamFallback(attemptCtx, adapter, item, req)
	}
	if err != nil && parent.Err() == nil && attemptCtx.Err() != nil &&
		(errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
		err = fmt.Errorf("%w: upstream did not finish within %s", providers.ErrNonStreamTimeout, e.NonStreamTimeout)
	}
	finished := time.Now().UTC()
	latency := int(finished.Sub(started).Milliseconds())
	if err == nil && len(nativeJSON) == 0 {
		logResolvedReasoning(ctx, "chat_non_stream", item, req.Model, outcome.ReasoningLevel)
	}
	if err != nil {
		if requestCtx.Err() == nil && errors.Is(parent.Err(), context.DeadlineExceeded) {
			classified := routeDeadlineClassified()
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: attemptIndex, AccountID: item.ID, StartedAt: started, FinishedAt: ptrTime(time.Now().UTC()), RouteModel: req.Model,
				Status: accounts.AttemptStatusError, ErrorKind: classified.Kind, ErrorCode: classified.Code,
				ErrorMessage: classified.Message,
			})
			return ChatResult{AccountID: item.ID, Provider: item.Provider}, classified, NewExecutionError(classified, parent.Err())
		}
		if requestContextDone(ctx, err) {
			classified := ClassifyError(err)
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: attemptIndex, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: req.Model,
				Status: accounts.AttemptStatusError, ErrorKind: classified.Kind, ErrorCode: classified.Code,
				ErrorMessage: truncateErr(err.Error()), LatencyMs: &latency,
			})
			return ChatResult{AccountID: item.ID, Provider: item.Provider}, Classified{Kind: accounts.KindCanceled, Message: err.Error()}, err
		}
		classified := e.classifyInProcessError(err)
		if classified.Kind == accounts.KindCanceled {
			// Upstream 499/canceled is not account health; record the attempt
			// for observability but never cool, demote, or rotate the account.
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: attemptIndex, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: req.Model,
				Status: accounts.AttemptStatusError, ErrorKind: accounts.KindCanceled, ErrorCode: classified.Code,
				ErrorMessage: truncateErr(err.Error()), LatencyMs: &latency,
			})
			return ChatResult{AccountID: item.ID, Provider: item.Provider}, classified, NewExecutionError(classified, err)
		}
		if classified.Kind == accounts.KindModelNotAvailable {
			e.handleModelAvailabilityFailure(RequestIDFromContext(ctx), "provider_non_stream", item.ID, req.Model, classified)
		}
		e.markClassified(item.ID, classified, req.Model)
		status := accounts.AttemptStatusError
		if canFailover != nil && canFailover(classified) {
			status = accounts.AttemptStatusFailover
			if failedOver != nil {
				*failedOver = true
			}
		}
		e.recordAttempt(ctx, accounts.RequestAttempt{
			AttemptIndex: attemptIndex, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: req.Model,
			Status: status, ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: truncateErr(err.Error()), LatencyMs: &latency,
		})
		return ChatResult{AccountID: item.ID, Provider: item.Provider}, classified, NewExecutionError(classified, err)
	}
	e.markOKLatency(item.ID, req.Model, latency)
	e.recordAttempt(ctx, accounts.RequestAttempt{
		AttemptIndex: attemptIndex, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: req.Model,
		Status: accounts.AttemptStatusOK, LatencyMs: &latency,
		PromptTokens: ptrInt(outcome.PromptTokens), CompletionTokens: ptrInt(outcome.CompletionTokens),
		UsageSource: outcome.UsageSource,
	})
	if len(nativeJSON) > 0 {
		result := ChatResult{
			Model: req.Model, AccountID: item.ID, Provider: item.Provider, ReasoningLevel: resolved.ReasoningLevel,
		}
		switch nativeProtocol {
		case translate.ClientProtocolAnthropic:
			result.NativeAnthropicJSON = nativeJSON
		case translate.ClientProtocolChat:
			result.NativeChatJSON = nativeJSON
		}
		return result, Classified{}, nil
	}
	return ChatResult{
		Model:            outcome.Model,
		Content:          outcome.Content,
		Refusal:          outcome.Refusal,
		Reasoning:        outcome.Reasoning,
		ToolCalls:        outcome.ToolCalls,
		FinishReason:     outcome.FinishReason,
		PromptTokens:     outcome.PromptTokens,
		CompletionTokens: outcome.CompletionTokens,
		CacheReadTokens:  outcome.CacheReadTokens,
		CacheWriteTokens: outcome.CacheWriteTokens,
		CachedTokens:     outcome.CacheReadTokens,
		UsageSource:      outcome.UsageSource,
		ConsumedCredits:  outcome.Credits,
		AccountID:        item.ID,
		Provider:         item.Provider,
		ReasoningLevel:   outcome.ReasoningLevel,
	}, Classified{}, nil
}

func (e ChatExecutor) chatInProcessStreamAttempt(ctx context.Context, item Item, req translate.ChatRequest, native *translate.NativeResponsesRequest, attemptIndex int, nativeMode nativeResponsesMode, canFailover func(Classified) bool, failedOver *bool) (out StreamResult, class Classified, returnErr error) {
	// Keep a provider panic inside one attempt so it is classified and failed
	// over instead of escaping the handler mid-stream.
	defer func() {
		if recovered := recover(); recovered != nil {
			class = Classified{
				Kind: accounts.KindUnavailable, Status: http.StatusBadGateway,
				Code: "provider_panic", Type: "api_error",
				Message:  fmt.Sprintf("provider %s panicked: %v", item.Provider, recovered),
				Failover: true, Cooldown: 5 * time.Second,
			}
			returnErr = NewExecutionError(class, fmt.Errorf("provider %s panic: %v", item.Provider, recovered))
			if out.Response != nil && out.Response.Body != nil {
				_ = out.Response.Body.Close()
			}
			out = StreamResult{AccountID: item.ID, Provider: item.Provider}
			if canFailover != nil && canFailover(class) && failedOver != nil {
				*failedOver = true
			}
		}
	}()
	adapter, ok := e.Providers.Get(itemProvider(item))
	if !ok {
		return StreamResult{}, Classified{}, fmt.Errorf("provider %s is not registered", item.Provider)
	}
	// Native Responses is a transport capability negotiated per attempt, never
	// a routing eligibility filter. In preferred mode an adapter without the
	// native surface simply uses the regular chat dispatch chain below; in
	// required mode (non-translatable Responses request) it is a hard miss.
	if nativeMode == nativeResponsesPreferred && native != nil && adapter.NativeResponses == nil {
		nativeMode = nativeResponsesOff
	}
	if nativeMode == nativeResponsesRequired && native != nil && adapter.NativeResponses == nil {
		return StreamResult{}, Classified{}, providers.ErrUnsupported
	}
	if nativeMode == nativeResponsesPreferredNonStream && native != nil && adapter.NativeResponses == nil {
		// The non-stream native path must not generate a chat stream it would
		// discard; the gateway serves this request through ChatNonStream.
		return StreamResult{AccountID: item.ID, Provider: item.Provider}, Classified{}, providers.ErrUnsupported
	}
	if nativeMode == nativeResponsesOff && adapter.Chat == nil && adapter.NativeAnthropic == nil {
		return StreamResult{}, Classified{}, fmt.Errorf("provider %s does not implement chat", item.Provider)
	}
	// One head deadline covers the whole attempt, including a capability miss
	// and its translated fallback. The same guard maps a timer race to
	// ErrFirstByteTimeout instead of leaking context.Canceled into routing.
	headGuard, headCtx := providers.NewHeadDeadline(ctx, e.StreamFirstByte)
	started := time.Now()
	var resp *http.Response
	var resolved providers.ResolvedChat
	var err error
	nativeResponses := false
	nativeAnthropic := false
	useChatDispatch := true
	if nativeMode != nativeResponsesOff && native != nil && adapter.NativeResponses != nil {
		options := providers.RequestOptions{
			Model: NativeModelID(item, AccountModelID(item, req.Model)),
		}
		resp, resolved, err = adapter.NativeResponses.ResponsesStream(headCtx, item.ID, native, options)
		if err == nil {
			nativeResponses = true
			useChatDispatch = false
		} else if errors.Is(err, providers.ErrUnsupported) && nativeMode == nativeResponsesPreferred && adapter.Chat != nil {
			// Multi-protocol adapters (custom openai/anthropic credentials or a
			// partial native surface) cannot speak Responses for this account.
			// Keep the picked account and fall through to the regular chat
			// dispatch chain in this same attempt; routing is never re-decided.
			resp, resolved, err = nil, providers.ResolvedChat{}, nil
		} else {
			useChatDispatch = false
		}
	}
	if useChatDispatch {
		if req.Protocol == translate.ClientProtocolAnthropic && adapter.NativeAnthropic != nil {
			if raw := rawAnthropicBodyFromContext(ctx); len(raw) > 0 {
				options := providers.RequestOptions{
					Model: NativeModelID(item, AccountModelID(item, req.Model)),
				}
				resp, resolved, err = adapter.NativeAnthropic.MessagesStreamRaw(headCtx, item.ID, raw, req, options)
				if errors.Is(err, providers.ErrUnsupported) {
					// PreferNativeAnthropic + non-custom: capability miss, no ChatRequest rebuild.
					// custom keeps fallback for multi-protocol accounts.
					if !(adapter.PreferNativeAnthropic() && adapter.ID != "custom") {
						resp, resolved, err = chatStreamFallback(headCtx, adapter, item, req)
					}
				} else {
					nativeAnthropic = err == nil
				}
			} else {
				resp, resolved, err = chatStreamFallback(headCtx, adapter, item, req)
			}
		} else if adapter.PreferNativeChat() {
			// Prefer native OpenAI chat passthrough when dialect matches. ErrUnsupported
			// with a raw body is a hard miss except for custom (multi-protocol).
			if raw := rawChatBodyFromContext(ctx); len(raw) > 0 {
				options := providers.RequestOptions{
					Model: NativeModelID(item, AccountModelID(item, req.Model)),
				}
				resp, resolved, err = adapter.NativeChat.ChatStreamRaw(headCtx, item.ID, raw, req, options)
				if errors.Is(err, providers.ErrUnsupported) && adapter.ID == "custom" {
					resp, resolved, err = chatStreamFallback(headCtx, adapter, item, req)
				}
			} else {
				resp, resolved, err = chatStreamFallback(headCtx, adapter, item, req)
			}
		} else if adapter.NativeChat != nil && adapter.IsProprietaryRebuild() {
			// Proprietary raw-ish rebuild (Solo/COSY/private): map on the client
			// JSON when available so top_p/stop/unknown members survive. ErrUnsupported
			// falls back to the slim ChatRequest path.
			if raw := rawChatBodyFromContext(ctx); len(raw) > 0 {
				options := providers.RequestOptions{
					Model: NativeModelID(item, AccountModelID(item, req.Model)),
				}
				resp, resolved, err = adapter.NativeChat.ChatStreamRaw(headCtx, item.ID, raw, req, options)
				if errors.Is(err, providers.ErrUnsupported) {
					resp, resolved, err = chatStreamFallback(headCtx, adapter, item, req)
				}
			} else {
				resp, resolved, err = chatStreamFallback(headCtx, adapter, item, req)
			}
		} else {
			resp, resolved, err = chatStreamFallback(headCtx, adapter, item, req)
		}
	}
	resp, err = headGuard.Complete(resp, err)
	if err == nil {
		logResolvedReasoning(ctx, "chat_stream", item, req.Model, resolved.ReasoningLevel)
		resp.Body = providers.NewIdleBody(resp.Body, e.StreamIdle)
	}
	if err != nil {
		finished := time.Now().UTC()
		latency := int(finished.Sub(started).Milliseconds())
		if errors.Is(err, providers.ErrUnsupported) {
			return StreamResult{AccountID: item.ID, Provider: item.Provider}, Classified{Kind: accounts.KindInvalidRequest, Message: err.Error()}, err
		}
		if requestContextDone(ctx, err) {
			classified := ClassifyError(err)
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: attemptIndex, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: req.Model,
				Status: accounts.AttemptStatusError, ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: truncateErr(err.Error()), LatencyMs: &latency,
			})
			return StreamResult{AccountID: item.ID, Provider: item.Provider}, classified, err
		}
		classified := e.classifyInProcessError(err)
		if classified.Kind == accounts.KindCanceled {
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: attemptIndex, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: req.Model,
				Status: accounts.AttemptStatusError, ErrorKind: accounts.KindCanceled, ErrorCode: classified.Code, ErrorMessage: truncateErr(err.Error()), LatencyMs: &latency,
			})
			return StreamResult{AccountID: item.ID, Provider: item.Provider}, classified, NewExecutionError(classified, err)
		}
		if classified.Kind == accounts.KindModelNotAvailable {
			e.handleModelAvailabilityFailure(RequestIDFromContext(ctx), "provider_stream", item.ID, req.Model, classified)
		}
		e.markClassified(item.ID, classified, req.Model)
		status := accounts.AttemptStatusError
		if canFailover != nil && canFailover(classified) {
			status = accounts.AttemptStatusFailover
			if failedOver != nil {
				*failedOver = true
			}
		}
		e.recordAttempt(ctx, accounts.RequestAttempt{
			AttemptIndex: attemptIndex, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: req.Model,
			Status: status, ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: truncateErr(err.Error()), LatencyMs: &latency,
		})
		return StreamResult{AccountID: item.ID, Provider: item.Provider}, classified, NewExecutionError(classified, err)
	}
	probed, probeClassified, probeErr := probeStreamBody(ctx, resp.Body, remainingFirstByte(started, e.StreamFirstByte))
	if probeErr != nil {
		finished := time.Now().UTC()
		latency := int(finished.Sub(started).Milliseconds())
		if requestContextDone(ctx, probeErr) {
			// The client went away before the first event. Report the
			// cancellation and leave the account's cooldown untouched.
			classified := ClassifyError(probeErr)
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: attemptIndex, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: req.Model,
				Status: accounts.AttemptStatusError, ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: truncateErr(probeErr.Error()), LatencyMs: &latency,
			})
			return StreamResult{AccountID: item.ID, Provider: item.Provider}, classified, NewExecutionError(classified, probeErr)
		}
		classified := probeClassified
		if classified.Kind == "" {
			classified = Classify(0, probeErr.Error(), "", accounts.KindUnavailable, "")
		}
		if classified.Kind == accounts.KindModelNotAvailable {
			e.handleModelAvailabilityFailure(RequestIDFromContext(ctx), "provider_stream_probe", item.ID, req.Model, classified)
		}
		if classified.Kind != accounts.KindCanceled {
			e.markClassified(item.ID, classified, req.Model)
		}
		status := accounts.AttemptStatusError
		if canFailover != nil && canFailover(classified) {
			status = accounts.AttemptStatusFailover
			if failedOver != nil {
				*failedOver = true
			}
		}
		e.recordAttempt(ctx, accounts.RequestAttempt{
			AttemptIndex: attemptIndex, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: req.Model,
			Status: status, ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: truncateErr(probeErr.Error()), LatencyMs: &latency,
		})
		return StreamResult{AccountID: item.ID, Provider: item.Provider}, classified, NewExecutionError(classified, probeErr)
	}
	resp.Body = probed
	ttfb := int(time.Since(started).Milliseconds())
	e.markOKLatency(item.ID, req.Model, ttfb)
	headerAt := time.Now().UTC()
	e.recordAttempt(ctx, accounts.RequestAttempt{
		AttemptIndex: attemptIndex, AccountID: item.ID, StartedAt: started, FinishedAt: &headerAt, RouteModel: req.Model,
		Status: accounts.AttemptStatusOK, HTTPStatus: ptrInt(http.StatusOK), LatencyMs: &ttfb,
	})
	// Prefer the per-response header: multi-protocol adapters (and Anthropic
	// dialect providers that still emit OpenAI deltas for chat clients) only
	// mark Anthropic SSE when the body really is Messages events.
	streamFormat := ""
	if resp != nil {
		streamFormat = strings.TrimSpace(resp.Header.Get(translate.HeaderStreamFormat))
	}
	if streamFormat == "" && !nativeAnthropic && !nativeResponses {
		streamFormat = adapter.StreamFormat
	}
	return StreamResult{
		Response: resp, AccountID: item.ID, PoolAccountID: item.ID, Provider: item.Provider,
		AttemptedModel: req.Model, UsageSource: adapter.DefaultStreamUsageSource(),
		TTFBMs: ttfb, ReasoningLevel: resolved.ReasoningLevel,
		OutputTokenLimit: resolved.OutputTokenLimit,
		NativeResponses:  nativeResponses, NativeAnthropic: nativeAnthropic,
		StreamFormat: streamFormat,
	}, Classified{}, nil
}

func (e ChatExecutor) classifyInProcessError(err error) Classified { return ClassifyError(err) }

// remainingFirstByte keeps the head and first-event deadlines inside one
// attempt budget. A provider-local 60s head timeout should not be followed by
// another full 90s wait for the first token.
func remainingFirstByte(started time.Time, budget time.Duration) time.Duration {
	if budget <= 0 {
		return 0
	}
	remaining := budget - time.Since(started)
	if remaining < 5*time.Second {
		return 5 * time.Second
	}
	return remaining
}

func chatStreamFallback(ctx context.Context, adapter providers.Adapter, item Item, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	if adapter.Chat == nil {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	return adapter.Chat.ChatStream(ctx, item.ID, sanitizeForItem(item, req))
}

func chatNonStreamFallback(ctx context.Context, adapter providers.Adapter, item Item, req translate.ChatRequest) (providers.ChatOutcome, error) {
	if adapter.Chat == nil {
		return providers.ChatOutcome{}, providers.ErrUnsupported
	}
	return adapter.Chat.ChatNonStream(ctx, item.ID, sanitizeForItem(item, req))
}

func lastAccountID(excluded map[string]struct{}) string {
	for id := range excluded {
		return id
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func firstIntPtr(vals ...*int) *int {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

func decodeChatResult(req translate.ChatRequest, body []byte) (ChatResult, error) {
	var parsed struct {
		Model string `json:"model"`
		Usage struct {
			PromptTokens             int      `json:"prompt_tokens"`
			CompletionTokens         int      `json:"completion_tokens"`
			CacheReadTokens          *int     `json:"cache_read_tokens"`
			CacheReadInputTokens     *int     `json:"cache_read_input_tokens"`
			CachedTokens             *int     `json:"cached_tokens"`
			CachedContentTokenCount  *int     `json:"cached_content_token_count"`
			CacheWriteTokens         *int     `json:"cache_write_tokens"`
			CacheCreationInputTokens *int     `json:"cache_creation_input_tokens"`
			PromptCacheHitTokens     *int     `json:"prompt_cache_hit_tokens"`
			Source                   string   `json:"source"`
			Credits                  *float64 `json:"credits"`
			PromptDetails            struct {
				CachedTokens *int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			InputDetails struct {
				CachedTokens     *int `json:"cached_tokens"`
				CacheWriteTokens *int `json:"cache_write_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content          string          `json:"content"`
				Refusal          string          `json:"refusal"`
				ReasoningContent string          `json:"reasoning_content"`
				ToolCalls        json.RawMessage `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ChatResult{}, fmt.Errorf("decode worker response: %w; body=%s", err, truncateErr(string(body)))
	}
	content := ""
	refusal := ""
	reasoning := ""
	var toolCalls json.RawMessage
	// Pass-through: do not invent finish_reason "stop" when upstream omits it.
	// tool_calls is derived only when the payload already carries tool calls.
	finishReason := ""
	if len(parsed.Choices) > 0 {
		content = parsed.Choices[0].Message.Content
		refusal = parsed.Choices[0].Message.Refusal
		reasoning = parsed.Choices[0].Message.ReasoningContent
		toolCalls = parsed.Choices[0].Message.ToolCalls
		if parsed.Choices[0].FinishReason != "" {
			finishReason = parsed.Choices[0].FinishReason
		} else if len(toolCalls) > 0 && string(toolCalls) != "null" {
			finishReason = "tool_calls"
		}
	}
	model := parsed.Model
	if model == "" {
		model = req.Model
	}
	// Pass-through: do not invent usage source "estimate" when upstream omits it.
	source := parsed.Usage.Source
	cacheRead := firstIntPtr(
		parsed.Usage.CacheReadTokens,
		parsed.Usage.CacheReadInputTokens,
		parsed.Usage.PromptDetails.CachedTokens,
		parsed.Usage.InputDetails.CachedTokens,
		parsed.Usage.PromptCacheHitTokens,
		parsed.Usage.CachedTokens,
		parsed.Usage.CachedContentTokenCount,
	)
	cacheWrite := firstIntPtr(
		parsed.Usage.CacheWriteTokens,
		parsed.Usage.CacheCreationInputTokens,
		parsed.Usage.InputDetails.CacheWriteTokens,
	)
	cachedTokens := firstIntPtr(parsed.Usage.PromptDetails.CachedTokens, parsed.Usage.InputDetails.CachedTokens, cacheRead)
	return ChatResult{
		Model:            model,
		Content:          content,
		Refusal:          refusal,
		Reasoning:        reasoning,
		ToolCalls:        toolCalls,
		FinishReason:     finishReason,
		PromptTokens:     parsed.Usage.PromptTokens,
		CompletionTokens: parsed.Usage.CompletionTokens,
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: cacheWrite,
		CachedTokens:     cachedTokens,
		UsageSource:      source,
		Credits:          parsed.Usage.Credits,
	}, nil
}

func (e ChatExecutor) streamHTTPClient() *http.Client {
	client := e.HTTPClient
	if client == nil {
		return providers.DefaultHTTPClient()
	}
	if client.Timeout > 0 {
		streamClient := *client
		streamClient.Timeout = 0
		return &streamClient
	}
	return client
}

// nativeResponsesMode separates routing from transport negotiation.
//
//   - off: regular chat entry.
//   - preferred: Responses requests that can be expressed as ChatRequest. Native
//     Responses is tried on the selected account when its adapter supports it;
//     otherwise the same picked account uses the regular chat dispatch chain.
//     Routing candidates and retry budgets are never filtered by this mode.
//   - required: Responses requests that the chat form cannot carry. Only
//     native-capable in-process accounts are candidates, still ordered by the
//     plan's strategy and seat priority.
//   - preferredNonStream: preferred mode for a non-stream Responses request. An
//     account that cannot serve native Responses returns ErrUnsupported before
//     any upstream call, because the gateway answers such a request through
//     ChatNonStream. Spending a chat stream here would generate the answer
//     twice and bind the session to an account that never served it.
type nativeResponsesMode uint8

const (
	nativeResponsesOff nativeResponsesMode = iota
	nativeResponsesPreferred
	nativeResponsesRequired
	nativeResponsesPreferredNonStream
)

// nativeResponsesCapable reports whether one pool item can speak native
// Responses in the current process. Legacy worker items only relay chat.
func (e ChatExecutor) nativeResponsesCapable(ctx context.Context, item Item, model string) bool {
	if e.Providers == nil || !isInProcessItem(item) {
		return false
	}
	adapter, ok := e.Providers.Get(itemProvider(item))
	if !ok || adapter.NativeResponses == nil {
		return false
	}
	return nativeGateAllows(ctx, item.ID, providers.NativeEntryResponses, model, adapter.NativeResponses)
}

func (e ChatExecutor) ChatStreamProxy(ctx context.Context, req translate.ChatRequest, prefer, providerFilter string) (result StreamResult, returnErr error) {
	return e.chatStreamProxy(ctx, req, nil, prefer, providerFilter, nativeResponsesOff)
}

// ChatStreamProxyNativeResponses negotiates native Responses per attempt for
// Responses requests that are translatable to ChatRequest. It never narrows
// routing candidates: a seat without a native adapter falls back to the regular
// chat dispatch chain so priority order and session affinity stay intact.
func (e ChatExecutor) ChatStreamProxyNativeResponses(ctx context.Context, req translate.ChatRequest, native *translate.NativeResponsesRequest, prefer, providerFilter string) (result StreamResult, returnErr error) {
	return e.chatStreamProxy(ctx, req, native, prefer, providerFilter, nativeResponsesPreferred)
}

// ChatStreamProxyNativeOnly is the strict native path for Responses requests
// that the chat form cannot carry. Candidates are restricted to native-capable
// in-process accounts, still ordered by the plan's strategy and priorities.
func (e ChatExecutor) ChatStreamProxyNativeOnly(ctx context.Context, req translate.ChatRequest, native *translate.NativeResponsesRequest, prefer, providerFilter string) (result StreamResult, returnErr error) {
	return e.chatStreamProxy(ctx, req, native, prefer, providerFilter, nativeResponsesRequired)
}

func (e ChatExecutor) NativeResponsesNonStream(ctx context.Context, req translate.ChatRequest, native *translate.NativeResponsesRequest, prefer, providerFilter string) (result NativeResponseResult, returnErr error) {
	return e.nativeResponsesNonStream(ctx, req, native, prefer, providerFilter, nativeResponsesPreferredNonStream)
}

// NativeResponsesNonStreamOnly is the strict non-stream companion of
// ChatStreamProxyNativeOnly for non-translatable Responses requests.
func (e ChatExecutor) NativeResponsesNonStreamOnly(ctx context.Context, req translate.ChatRequest, native *translate.NativeResponsesRequest, prefer, providerFilter string) (result NativeResponseResult, returnErr error) {
	return e.nativeResponsesNonStream(ctx, req, native, prefer, providerFilter, nativeResponsesRequired)
}

func (e ChatExecutor) nativeResponsesNonStream(ctx context.Context, req translate.ChatRequest, native *translate.NativeResponsesRequest, prefer, providerFilter string, nativeMode nativeResponsesMode) (result NativeResponseResult, returnErr error) {
	upstream, err := e.chatStreamProxy(ctx, req, native, prefer, providerFilter, nativeMode)
	if err != nil {
		return NativeResponseResult{AccountID: upstream.AccountID, Provider: upstream.Provider, AttemptCount: upstream.AttemptCount, Routing: upstream.Routing, ReasoningLevel: upstream.ReasoningLevel}, err
	}
	if upstream.Response == nil || upstream.Response.Body == nil {
		return NativeResponseResult{AccountID: upstream.AccountID, Provider: upstream.Provider, AttemptCount: upstream.AttemptCount, Routing: upstream.Routing, ReasoningLevel: upstream.ReasoningLevel}, fmt.Errorf("native responses upstream returned no body")
	}
	if !upstream.NativeResponses {
		// The picked account used the translated chat fallback. Close and signal
		// the gateway to use the ChatNonStream translate path instead of parsing
		// Responses events from a chat body.
		_ = upstream.Response.Body.Close()
		return NativeResponseResult{AccountID: upstream.AccountID, Provider: upstream.Provider, AttemptCount: upstream.AttemptCount, Routing: upstream.Routing, ReasoningLevel: upstream.ReasoningLevel}, providers.ErrUnsupported
	}
	defer upstream.Response.Body.Close()
	collected, err := translate.CollectResponses(upstream.Response.Body)
	result = NativeResponseResult{
		Response: collected.Response, AccountID: upstream.AccountID, Provider: upstream.Provider,
		AttemptCount: upstream.AttemptCount, Routing: upstream.Routing, ReasoningLevel: upstream.ReasoningLevel,
		FinishReason: collected.FinishReason, PromptTokens: collected.InputTokens,
		OutputTokens: collected.OutputTokens, CachedTokens: collected.CachedTokens,
	}
	if err != nil {
		e.ObserveStreamFailure(ctx, req, poolAccountID(upstream), err, firstNonEmpty(upstream.AttemptedModel, req.Model))
		return result, err
	}
	e.CommitSession(ctx, req, upstream.Routing, poolAccountID(upstream))
	return result, nil
}

func poolAccountID(result StreamResult) string {
	if strings.TrimSpace(result.PoolAccountID) != "" {
		return result.PoolAccountID
	}
	return result.AccountID
}

// HasNativeResponsesRoute reports whether any ready native-capable account can
// serve a non-translatable Responses request. It is only used for the strict
// required path; routable translated Responses traffic must never consult it.
func (e ChatExecutor) HasNativeResponsesRoute(ctx context.Context, req translate.ChatRequest, prefer, providerFilter string) bool {
	if e.Providers == nil || e.Pool == nil {
		return false
	}
	loop := e.newRouteLoop(ctx, prefer, providerFilter, req)
	loop.eligible = func(item Item) bool { return e.nativeResponsesCapable(ctx, item, loop.attemptModel(item, req)) }
	query := e.routeQuery(loop.prefer, loop.providerFilter, loop.regionFilter, req.Model, loop.allowed, nil, loop.eligible, loop.plan)
	if loop.plan != nil && loop.plan.lockSeatGroup > 0 {
		query = applyFirstSeatLock(query, loop.plan)
	}
	return e.Pool.LenRoute(query) > 0
}

// PrefersNativeResponses is a non-stream optimization hint for translatable
// Responses requests: true when the current top priority tier has a
// native-capable ready account. A wrong hint can only cost one extra attempt;
// it never decides routing, because the preferred executor path re-negotiates
// transport per picked account and falls back to ChatNonStream on ErrUnsupported.
func (e ChatExecutor) PrefersNativeResponses(ctx context.Context, req translate.ChatRequest, prefer, providerFilter string) bool {
	return e.ResponsesRouteHints(ctx, req, prefer, providerFilter).Native
}

func (e ChatExecutor) chatStreamProxy(ctx context.Context, req translate.ChatRequest, native *translate.NativeResponsesRequest, prefer, providerFilter string, nativeMode nativeResponsesMode) (result StreamResult, returnErr error) {
	loop := e.newRouteLoop(ctx, prefer, providerFilter, req)
	// Native transport only needs a native request body. A missing provider
	// registry is not fatal here: preferred mode still lets legacy worker
	// accounts serve the request through the regular chat dispatch chain, and
	// required mode filters every account out through nativeResponsesCapable.
	if nativeMode != nativeResponsesOff && native == nil {
		return StreamResult{}, providers.ErrUnsupported
	}
	// Only a hard native requirement may restrict candidates. Translatable
	// Responses requests keep the full strategy-ordered candidate set so a
	// native-capable lower seat (typically custom) can never displace an
	// earlier seat that can serve the request through the chat path.
	if nativeMode == nativeResponsesRequired {
		loop.eligible = func(item Item) bool { return e.nativeResponsesCapable(ctx, item, loop.attemptModel(item, req)) }
		if loop.plan != nil {
			e.applyAggregateAttemptBudget(&loop, req.Model)
		} else {
			loop.attempts = e.attemptsFor(loop.providerFilter, loop.regionFilter, req.Model, loop.allowed, loop.eligible, loop.resolver)
		}
	}
	defer func() { result.Routing = loop.routing.Source }()
	startedAll := time.Now()
	for loop.index < loop.attempts {
		item, err := loop.selectNext(e, req.Model)
		if err != nil {
			attempts, accountID, provider, pickErr := loop.pickFailure(err)
			if loop.lastErr != nil {
				return StreamResult{AttemptCount: attempts, AccountID: accountID, Provider: provider}, pickErr
			}
			return StreamResult{}, pickErr
		}
		// A non-stream Responses request answers an account without native
		// Responses through the gateway's ChatNonStream fallback. Report the
		// capability miss before acquiring a slot or starting an attempt, so the
		// answer is generated exactly once and no account is charged for a
		// response that is thrown away.
		if nativeMode == nativeResponsesPreferredNonStream && !e.nativeResponsesCapable(ctx, item, loop.attemptModel(item, req)) {
			return StreamResult{AccountID: item.ID, Provider: loop.resultProvider(item)}, providers.ErrUnsupported
		}
		// Re-check after selection: the heartbeat can MarkHeadersCommitted in
		// the window between a prior failover continue and this new attempt.
		// Starting account B under account A's already-flushed headers is
		// forbidden. A stale selection that loses Acquire has not begun an
		// attempt and therefore does not advance this index.
		if loop.index > 0 && streamHeadersCommitted(ctx) {
			if loop.lastErr != nil {
				return StreamResult{AttemptCount: loop.index, AccountID: item.ID, Provider: loop.resultProvider(item)}, loop.lastErr
			}
			return StreamResult{AttemptCount: loop.index, AccountID: item.ID, Provider: loop.resultProvider(item)}, errStreamHeadersCommitted
		}
		poolID := item.ID
		release, admitted, admissionErr := e.acquireAttemptSlot(ctx, loop.requestID, poolID, item.Provider)
		if admissionErr != nil {
			loop.lastErr = NewExecutionError(ClassifyError(admissionErr), admissionErr)
			loop.excludeProvider(e, item.Provider)
			continue
		}
		if !admitted {
			// Lost a pre-dispatch race: InFlight already reflects the winner.
			// Do not exclude or consume an attempt. The next pick skips the
			// now-full account and either tries a sibling or returns 429 when the
			// whole eligible scope is saturated.
			continue
		}
		i := loop.beginAttempt(e, item, req.Model)
		noteStreamRoute(ctx, item.ID, loop.resultProvider(item))
		if isInProcessItem(item) || e.qoderDirect(item) {
			failedOver := false
			result, _, err := e.chatInProcessStreamAttempt(ctx, item, loop.dispatchRequest(item, req), native, i, nativeMode, loop.canFailover, &failedOver)

			if err == nil {
				result.AttemptCount = i + 1
				result.TTFBMs = int(time.Since(startedAll).Milliseconds())
				e.observeRouting(&loop.routing, poolID)
				// Bind at response headers, not after the stream body ends. A
				// follow-up turn can start while the first stream is still
				// running; waiting for [DONE] would let it select another
				// account and lose the prompt cache. Bind the pool ID because
				// the upstream-reported label is not a Pool routing key.
				e.bindSession(loop.routing, poolID)
				result.Response = e.attachInFlightRelease(result.Response, loop.requestID, poolID)
				return result, nil
			}
			loop.lastErr = err
			if requestContextDone(ctx, err) {
				release()
				return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, err
			}
			if failedOver {
				if streamHeadersCommitted(ctx) {
					// Heartbeat already flushed 200 to the client; a fresh
					// account attempt would be a from-scratch retry on a
					// committed SSE response.
					loop.failover(e, item)
					release()
					return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, err
				}
				release()
				loop.failover(e, item)
				continue
			}
			release()
			return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, err
		}
		payload, err := json.Marshal(buildWorkerChatPayload(sanitizeForItem(item, loop.dispatchRequest(item, req)), true))
		if err != nil {
			release()
			return StreamResult{}, err
		}
		headerAccount := loop.headerAccount(item, i)
		httpReq, err := e.newWorkerRequest(ctx, item, payload, headerAccount)
		if err != nil {
			release()
			return StreamResult{}, err
		}
		started := time.Now()
		headGuard, headCtx := providers.NewHeadDeadline(ctx, e.StreamFirstByte)
		httpReq = httpReq.WithContext(headCtx)
		resp, err := e.streamHTTPClient().Do(httpReq)
		resp, err = headGuard.Complete(resp, err)
		if err == nil {
			resp.Body = providers.NewIdleBody(resp.Body, e.StreamIdle)
		}
		if err != nil {
			finished := time.Now().UTC()
			latency := int(finished.Sub(started).Milliseconds())
			if requestContextDone(ctx, err) {
				classified := ClassifyError(err)
				e.recordAttempt(ctx, accounts.RequestAttempt{
					AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
					Status: accounts.AttemptStatusError, ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: truncateErr(err.Error()), LatencyMs: &latency,
				})
				release()
				return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, err
			}
			classified := ClassifyError(err)
			if classified.Kind == "" {
				classified = Classify(0, err.Error(), "", accounts.KindUnavailable, "")
			}
			loop.lastErr = NewExecutionError(classified, fmt.Errorf("worker %s stream request failed: %w", item.ID, err))
			e.markClassified(item.ID, classified, loop.attemptModel(item, req))
			if !loop.canFailover(classified) {
				e.recordAttempt(ctx, accounts.RequestAttempt{
					AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
					Status: accounts.AttemptStatusError, ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: truncateErr(loop.lastErr.Error()), LatencyMs: &latency,
				})
				release()
				return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, loop.lastErr
			}
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
				Status: accounts.AttemptStatusFailover, ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: truncateErr(loop.lastErr.Error()), LatencyMs: &latency,
			})
			loop.failover(e, item)
			release()
			if streamHeadersCommitted(ctx) {
				return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, loop.lastErr
			}
			continue
		}
		if account := resp.Header.Get("X-Qoder-Account"); account != "" {
			item.ID = account
			noteStreamRoute(ctx, item.ID, loop.resultProvider(item))
		}
		poolItem := item
		poolItem.ID = poolID
		if resp.StatusCode >= 300 {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, maxWorkerResponseBytes))
			resp.Body.Close()
			msg := strings.TrimSpace(string(body))
			classified := classifyWorkerErr(resp, msg)
			loop.lastErr = NewExecutionError(classified, nil)
			if classified.Kind == accounts.KindModelNotAvailable {
				e.handleModelAvailabilityFailure(RequestIDFromContext(ctx), "worker_stream", poolID, loop.attemptModel(item, req), classified)
			}
			e.markClassified(poolID, classified, loop.attemptModel(item, req))
			finished := time.Now().UTC()
			latency := int(finished.Sub(started).Milliseconds())
			status := accounts.AttemptStatusError
			if loop.canFailover(classified) {
				status = accounts.AttemptStatusFailover
				loop.failover(e, poolItem)
				e.recordAttempt(ctx, accounts.RequestAttempt{
					AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
					Status: status, HTTPStatus: ptrInt(resp.StatusCode), ErrorKind: classified.Kind, ErrorCode: classified.Code,
					ErrorMessage: truncateErr(msg), LatencyMs: &latency,
				})
				release()
				if streamHeadersCommitted(ctx) {
					return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: loop.resultProvider(item)}, loop.lastErr
				}
				continue
			}
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
				Status: status, HTTPStatus: ptrInt(resp.StatusCode), ErrorKind: classified.Kind, ErrorCode: classified.Code,
				ErrorMessage: truncateErr(msg), LatencyMs: &latency,
			})
			release()
			return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: loop.resultProvider(item)}, loop.lastErr
		}
		probed, probeClassified, probeErr := probeStreamBody(ctx, resp.Body, remainingFirstByte(started, e.StreamFirstByte))
		if probeErr != nil {
			if requestContextDone(ctx, probeErr) {
				// The client went away before the first event. Record the
				// cancellation without cooling the account or failing over.
				classified := ClassifyError(probeErr)
				latency := int(time.Since(started).Milliseconds())
				e.recordAttempt(ctx, accounts.RequestAttempt{
					AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: ptrTime(time.Now().UTC()), RouteModel: loop.attemptModel(item, req),
					Status: accounts.AttemptStatusError, ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: truncateErr(probeErr.Error()), LatencyMs: &latency,
				})
				release()
				return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, NewExecutionError(classified, probeErr)
			}
			classified := probeClassified
			if classified.Kind == "" {
				classified = Classify(0, probeErr.Error(), "", accounts.KindUnavailable, "")
			}
			loop.lastErr = NewExecutionError(classified, fmt.Errorf("worker %s stream failed before the first event: %w", item.ID, probeErr))
			e.markClassified(poolID, classified, loop.attemptModel(item, req))
			finished := time.Now().UTC()
			latency := int(finished.Sub(started).Milliseconds())
			status := accounts.AttemptStatusError
			if loop.canFailover(classified) {
				status = accounts.AttemptStatusFailover
				e.recordAttempt(ctx, accounts.RequestAttempt{
					AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
					Status: status, HTTPStatus: ptrInt(resp.StatusCode), ErrorKind: classified.Kind, ErrorCode: classified.Code,
					ErrorMessage: truncateErr(probeErr.Error()), LatencyMs: &latency,
				})
				loop.failover(e, poolItem)
				release()
				if streamHeadersCommitted(ctx) {
					return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: loop.resultProvider(item)}, loop.lastErr
				}
				continue
			}
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished, RouteModel: loop.attemptModel(item, req),
				Status: status, HTTPStatus: ptrInt(resp.StatusCode), ErrorKind: classified.Kind, ErrorCode: classified.Code,
				ErrorMessage: truncateErr(probeErr.Error()), LatencyMs: &latency,
			})
			release()
			return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: loop.resultProvider(item)}, loop.lastErr
		}
		resp.Body = probed
		attemptLatency := int(time.Since(started).Milliseconds())
		ttfb := int(time.Since(startedAll).Milliseconds())
		e.markOKLatency(poolID, loop.attemptModel(item, req), attemptLatency)
		headerAt := time.Now().UTC()
		e.recordAttempt(ctx, accounts.RequestAttempt{
			AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &headerAt, RouteModel: loop.attemptModel(item, req),
			Status: accounts.AttemptStatusOK, HTTPStatus: ptrInt(resp.StatusCode), LatencyMs: &attemptLatency,
		})
		e.observeRouting(&loop.routing, poolID)
		e.bindSession(loop.routing, poolID)
		resolved := RequestedReasoningLevel(req)
		if resolved != "" {
			logResolvedReasoning(ctx, "chat_stream", item, req.Model, resolved)
		}
		resp = e.attachInFlightRelease(resp, loop.requestID, poolID)
		return StreamResult{
			Response:       resp,
			AccountID:      item.ID,
			PoolAccountID:  poolID,
			Provider:       loop.resultProvider(item),
			AttemptedModel: loop.attemptModel(item, req),
			UsageSource:    "upstream",
			AttemptCount:   i + 1,
			TTFBMs:         ttfb,
			ReasoningLevel: resolved,
		}, nil
	}
	if loop.lastErr == nil {
		loop.lastErr = fmt.Errorf("no worker accounts available")
	}
	return StreamResult{AttemptCount: loop.attempts}, loop.lastErr
}

func ptrInt(value int) *int { return &value }

func ptrTime(value time.Time) *time.Time { return &value }

func truncateErr(msg string) string {
	// Redact credential shapes before truncating so attempt logs never keep a
	// Bearer/sk-/pat_/JWT prefix that happened to sit in the first 500 bytes.
	return providers.RedactUpstreamBody(msg, 500)
}

// logResolvedReasoning emits one line per successful chat attempt showing the
// reasoning level actually sent upstream. Empty levels are omitted to keep
// noise down for providers that do not accept a reasoning knob, and the line is
// opt-in because the resolved level is already recorded in the request log.
func logResolvedReasoning(ctx context.Context, source string, item Item, model, level string) {
	if level == "" || !reasoningDebugOn() {
		return
	}
	log.Printf("chat reasoning resolved request_id=%q source=%q account=%q provider=%q model=%q level=%q",
		RequestIDFromContext(ctx), source, item.ID, item.Provider, model, level)
}
