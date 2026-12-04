package executor

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/toolcall"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// dispatchTarget describes one reserved attempt. It is built from the exact
// account snapshot and member returned by the pool, never from response
// headers or a later view of the pool/catalog.
type dispatchTarget struct {
	item          Item
	memberModel   string
	upstreamModel string
	cooldownKey   string
	aggregateFEFO bool
	// These flags describe a locked recheck of a planned session preference.
	staleAffinityModel   bool
	widenedAffinityScope bool
}

func targetFor(item Item, model string) dispatchTarget {
	accountModel := AccountModelID(item, model)
	return dispatchTarget{
		item: item, memberModel: model, upstreamModel: NativeModelID(item, accountModel),
		cooldownKey: routeModel(accountModel),
	}
}

func (t dispatchTarget) request(req translate.ChatRequest) translate.ChatRequest {
	req.Model = t.upstreamModel
	return sanitizeChatForItem(t.item, req)
}

func (t dispatchTarget) provider() string { return itemProvider(t.item) }

// routeLoop holds request-local scheduling state. hard is never changed by
// affinity or by failover; working may narrow it but can only widen to hard.
type routeLoop struct {
	requestID         string
	plan              *AggregatePlan
	hard              RouteQuery
	working           RouteQuery
	routing           routingPlan
	sticky            bool
	implicitRegion    bool
	legacyWorkerLabel string
	affinityEscape    string
	missingBinding    uint64
	attempts          int
	index             int
	lastErr           error
	lastTarget        dispatchTarget
	lastLabel         string
}

// routeScope returns only hard constraints and a provisional affinity hint.
// Even executions look up affinity read-only here: a miss at the pool must
// not mutate the session cache. Probe callers never commit the hint.
func (e ChatExecutor) routeScope(route RouteInput, model string, eligible func(Item) bool) routeLoop {
	if route.RouteModel != "" {
		model = route.RouteModel
	}
	if route.RequireModelAlias {
		protocolEligible := eligible
		eligible = func(item Item) bool {
			return definesModelAlias(item, model) && (protocolEligible == nil || protocolEligible(item))
		}
	}
	provider := strings.TrimSpace(route.ProviderFilter)
	if provider != "" {
		provider = NormalizeProviderFamily(provider)
	}
	region := strings.TrimSpace(route.RegionFilter)
	if region != "" {
		region = NormalizeRegion(region)
	} else if granted, ok := keyGrantedSingleRegion(provider, route.AllowedProviders); ok {
		region = granted
	}
	q := e.routeQuery("", provider, region, model, route.AllowedProviders, make(map[string]struct{}), eligible, route.AggregatePlan)
	if route.AggregatePlan != nil {
		q.ExcludedModels = make(map[routeModelKey]struct{})
	}
	l := routeLoop{requestID: route.RequestID, plan: route.AggregatePlan, hard: q, working: q, routing: routingPlan{Source: routingPool, SessionKey: strings.TrimSpace(route.SessionKey), PublicModel: model}}
	if prefer := strings.TrimSpace(route.Prefer); prefer != "" {
		l.routing.Source = routingPin
		l.routing.SessionKey = ""
		pinned, found := e.Pool.ByID(prefer)
		if found && matchesRouteScope(pinned, q) && (l.plan == nil || l.plan.CanServeAccount(pinned)) {
			l.working.PreferAccount = prefer
			if l.plan == nil && region == "" {
				l.hard.RegionFilter = itemRegion(pinned)
				l.working.RegionFilter = l.hard.RegionFilter
			}
		} else if !found && l.plan == nil && provider == "" && region == "" && len(q.AllowedProviders) == 0 {
			// Narrow compatibility for a legacy Qoder label not registered in
			// the pool; never forward a known, out-of-scope account ID.
			l.legacyWorkerLabel = prefer
		} else if l.plan != nil {
			l.routing.Source = routingPool
		}
		return l
	}
	accountID, version, ok := e.SessionAffinity.peekVersion(l.routing.SessionKey)
	if !ok {
		return l
	}
	item, found := e.Pool.ByID(accountID)
	switch {
	case !found:
		l.affinityEscape, l.missingBinding = "account_missing", version
	case q.ProviderFilter != "" && itemProvider(item) != q.ProviderFilter:
		l.affinityEscape = "provider_mismatch"
	case q.RegionFilter != "" && itemRegion(item) != q.RegionFilter:
		l.affinityEscape = "region_mismatch"
	case !accounts.ProviderRegionAllowed(itemProvider(item), itemRegion(item), q.AllowedProviders):
		l.affinityEscape = "provider_not_allowed"
	case eligible != nil && !eligible(item):
		l.affinityEscape = "protocol_unavailable"
	case l.plan != nil && !l.plan.CanServeAccount(item), l.plan == nil && !stickyAccountCanServeModel(item, model):
		l.affinityEscape = "model_unavailable"
	default:
		l.working.PreferAccount = accountID
		l.routing.Source, l.routing.BoundAccount = routingSticky, accountID
		l.routing.BoundVersion = version
		if l.plan == nil {
			l.working.preferAffinity = true
			l.working.ProviderFilter, l.working.RegionFilter = itemProvider(item), itemRegion(item)
			l.sticky = l.working.ProviderFilter != l.hard.ProviderFilter || l.working.RegionFilter != l.hard.RegionFilter
		}
	}
	return l
}

func matchesRouteScope(item Item, q RouteQuery) bool {
	return (q.ProviderFilter == "" || q.ProviderFilter == itemProvider(item)) &&
		(q.RegionFilter == "" || q.RegionFilter == itemRegion(item)) &&
		accounts.ProviderRegionAllowed(itemProvider(item), itemRegion(item), q.AllowedProviders) &&
		(q.Eligible == nil || q.Eligible(item))
}

func (e ChatExecutor) newRouteLoop(route RouteInput, model string, eligible func(Item) bool) routeLoop {
	tooling := route.Tooling
	originalEligible := eligible
	if tooling.HasTools() {
		previous := eligible
		eligible = func(item Item) bool {
			if previous != nil && !previous(item) {
				return false
			}
			return e.itemSupportsTooling(item, routeModel(model), tooling)
		}
	}
	l := e.routeScope(route, model, eligible)
	if l.plan == nil {
		l.attempts = e.attemptsFor(l.hard.ProviderFilter, l.hard.RegionFilter, l.hard.PublicModel, l.hard.AllowedProviders, l.hard.Eligible)
	} else if !l.plan.AllowFallbacks || l.plan.MaxAttempts < 1 {
		l.attempts = 1
	} else {
		l.attempts = l.plan.MaxAttempts
	}
	if tooling.HasTools() && !e.routeAvailable(l) {
		base := route
		base.Tooling = toolcall.Request{}
		baseLoop := e.routeScope(base, model, originalEligible)
		if e.routeAvailable(baseLoop) {
			l.lastErr = toolCapabilityError(baseLoop.hard.ProviderFilter, model, tooling)
			l.attempts = 0
		}
	}
	return l
}

func (e ChatExecutor) routeAvailable(l routeLoop) bool {
	if e.Pool == nil {
		return false
	}
	if l.plan != nil {
		return e.Pool.HasAggregateRoute(l.plan, l.hard)
	}
	return e.Pool.HasRoute(l.hard)
}

// pickNextReserved is the sole commit point for an attempt. A saturated
// candidate is never picked, and a cooldown hint is never given a slot.
func (l *routeLoop) pickNextReserved(e ChatExecutor) (dispatchTarget, int, error) {
	var hardScope *RouteQuery
	if l.index == 0 && l.sticky && l.working.preferAffinity {
		hardScope = &l.hard
	}
	target, err := e.reserveTargetWithFallback(l.requestID, l.working, l.plan, hardScope)
	// A bare cross-provider request can leave its sticky scope after a real
	// upstream failure. A provider-scoped route keeps the usual region pin
	// on upstream failure. The pool has already handled a stale model; a
	// pre-dispatch capacity miss may also drop a valid but contended pin.
	if err != nil && l.sticky && ((l.index == 0 && !target.staleAffinityModel && capacityError(err)) || (l.index > 0 && l.hard.ProviderFilter == "")) {
		// Try the wider, authorized route directly rather than check capacity
		// in a different snapshot. Commit the escape only if it took a slot.
		if alternate, wideErr := e.reserveTarget(l.requestID, l.hard, l.plan); wideErr == nil {
			if l.index == 0 {
				l.routing.Source = routingPool
				l.affinityEscape = "concurrency_saturated"
			}
			l.working, l.sticky = l.hard, false
			target, err = alternate, nil
		}
	}
	if err != nil {
		return dispatchTarget{}, l.index, err
	}
	if target.widenedAffinityScope {
		l.working, l.sticky = l.hard, false
	}
	if target.staleAffinityModel && target.item.ID != l.routing.BoundAccount {
		l.routing.Source = routingStickyEscape
		l.affinityEscape = "model_unavailable"
	}
	if l.index == 0 && l.routing.SessionKey != "" && e.SessionAffinity != nil {
		e.SessionAffinity.Get(l.routing.SessionKey) // commit hit/miss and LRU only after reservation
		if l.affinityEscape != "" {
			e.SessionAffinity.RecordEscape(l.affinityEscape)
		}
		if l.missingBinding != 0 {
			e.SessionAffinity.forgetVersion(l.routing.SessionKey, l.missingBinding)
		}
	}
	e.observeRouting(&l.routing, target.item.ID)
	l.working.PreferAccount = ""
	l.working.preferAffinity = false
	if l.plan == nil && l.working.RegionFilter == "" {
		l.working.RegionFilter = itemRegion(target.item)
		l.implicitRegion = true
	}
	index := l.index
	l.index++
	if e.OnInFlightAcquire != nil && l.requestID != "" {
		e.OnInFlightAcquire(l.requestID, target.item.ID)
	}
	return target, index, nil
}

func (l *routeLoop) failover(e ChatExecutor, target dispatchTarget, label string, classified Classified, err error) bool {
	l.lastTarget, l.lastLabel, l.lastErr = target, label, err
	if !classified.Failover {
		return false
	}
	if l.plan != nil {
		l.hard.ExcludedModels[accountRouteModelKey(target.item, target.memberModel)] = struct{}{}
	} else {
		l.hard.Excluded[target.item.ID] = struct{}{}
		if l.implicitRegion && l.hard.ProviderFilter == "" {
			l.working.RegionFilter = l.hard.RegionFilter
			l.implicitRegion = false
		}
	}
	if target.item.ID == l.routing.BoundAccount {
		e.SessionAffinity.forgetVersion(l.routing.SessionKey, l.routing.BoundVersion)
	}
	return l.index < l.attempts
}

func (l routeLoop) headerAccount(target dispatchTarget, attempt int) string {
	if attempt == 0 && l.legacyWorkerLabel != "" && target.provider() == "qoder" {
		return l.legacyWorkerLabel
	}
	return target.item.ID
}

func (l routeLoop) chatError(err error) (ChatResult, error) {
	if l.lastErr != nil {
		return ChatResult{AttemptCount: l.index, AccountID: l.lastLabel, PoolAccountID: l.lastTarget.item.ID, Provider: l.lastTarget.provider(), CooldownModel: l.lastTarget.cooldownKey, AggregateFEFO: l.lastTarget.aggregateFEFO}, l.lastErr
	}
	return ChatResult{}, err
}

func (l routeLoop) streamError(err error) (StreamResult, error) {
	if l.lastErr != nil {
		return StreamResult{AttemptCount: l.index, AccountID: l.lastLabel, PoolAccountID: l.lastTarget.item.ID, Provider: l.lastTarget.provider(), CooldownModel: l.lastTarget.cooldownKey, AggregateFEFO: l.lastTarget.aggregateFEFO}, l.lastErr
	}
	return StreamResult{}, err
}

func (e ChatExecutor) nativeResponsesEligible(item Item) bool {
	adapter, ok := e.Providers.Get(itemProvider(item))
	return ok && adapter.NativeResponses != nil
}

func (e ChatExecutor) HasNativeResponsesRoute(ctx context.Context, req translate.ChatRequest, prefer, providerFilter string) bool {
	return e.HasNativeResponsesRoutePrepared(ctx, req, routeInputFromContext(ctx, req, prefer, providerFilter))
}

// HasNativeResponsesRoutePrepared is a capability probe, not a dispatch
// attempt. Temporarily busy or cooling accounts still advertise capability.
func (e ChatExecutor) HasNativeResponsesRoutePrepared(_ context.Context, req translate.ChatRequest, route RouteInput) bool {
	if e.Pool == nil || e.Providers == nil {
		return false
	}
	l := e.routeScope(route, req.Model, e.nativeResponsesEligible)
	if l.plan != nil {
		return e.Pool.HasAggregateRoute(l.plan, l.hard)
	}
	return e.Pool.HasRoute(l.hard)
}

// dispatchContext carries only adapter/logging metadata. Routing decisions
// consume RouteInput directly, not values written back onto the context.
func dispatchContext(ctx context.Context, route RouteInput) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return WithConversation(context.WithValue(ctx, requestIDKey{}, route.RequestID), route.SessionKey)
}

func capacityPickError() error {
	return NewExecutionError(Classified{
		Kind: accounts.KindRateLimit, Status: http.StatusTooManyRequests, Code: "rate_limit",
		Type: "api_error", Message: "all accounts at capacity",
		Cooldown: 5 * time.Second, RetryAfter: 5 * time.Second, Failover: true,
	}, nil)
}

func (e ChatExecutor) reserveTarget(requestID string, query RouteQuery, plan *AggregatePlan) (dispatchTarget, error) {
	return e.reserveTargetWithFallback(requestID, query, plan, nil)
}

func (e ChatExecutor) reserveTargetWithFallback(requestID string, query RouteQuery, plan *AggregatePlan, hardScope *RouteQuery) (dispatchTarget, error) {
	if e.Pool != nil {
		if plan != nil {
			pick := e.Pool.selectAggregate(plan, query, true)
			switch {
			case pick.Available:
				target := targetFor(pick.Item, pick.Member.Model)
				target.aggregateFEFO = pick.FEFO
				return target, nil
			case pick.Item.ID != "":
				return dispatchTarget{}, coolingPickError(pick.Item, query.PublicModel, cooldownModel(pick.Item, pick.Member.Model), pick.RetryAfter)
			case pick.Saturated:
				return dispatchTarget{}, capacityPickError()
			case pick.QuotaBlocked:
				return dispatchTarget{}, quotaPickError(query.PublicModel)
			case pick.Scoped && !pick.HasRoute && routeModel(query.PublicModel) != "":
				return dispatchTarget{}, e.modelPickError(requestID, query)
			}
		} else {
			pick := e.Pool.selectRoute(query, true, hardScope)
			if pick.reserved {
				target := targetFor(pick.item, query.PublicModel)
				target.staleAffinityModel, target.widenedAffinityScope = pick.staleAffinityModel, pick.widened
				return target, nil
			}
			if pick.found {
				retryAfter := max(e.Pool.RetryAfter(pick.item, query.PublicModel), time.Millisecond)
				return dispatchTarget{}, coolingPickError(pick.item, query.PublicModel, cooldownModel(pick.item, query.PublicModel), retryAfter)
			}
			if pick.saturated {
				return dispatchTarget{staleAffinityModel: pick.staleAffinityModel}, capacityPickError()
			}
			if _, ok := e.Pool.QuotaBlockedForModel(query); ok {
				return dispatchTarget{}, quotaPickError(query.PublicModel)
			}
			if routeModel(query.PublicModel) != "" {
				unfiltered := query
				unfiltered.PublicModel = ""
				if e.Pool.LenRoute(unfiltered) > 0 {
					return dispatchTarget{}, e.modelPickError(requestID, query)
				}
			}
		}
	}
	provider, region, allowed := query.ProviderFilter, query.RegionFilter, query.AllowedProviders
	if len(allowed) > 0 && provider != "" && !accounts.ProviderAllowed(provider, allowed) {
		return dispatchTarget{}, NewExecutionError(Classified{
			Kind: accounts.KindAuth, Status: http.StatusForbidden, Code: "provider_not_allowed",
			Type: "permission_error", Message: fmt.Sprintf("api key cannot use provider %s", provider),
		}, nil)
	}
	if provider != "" {
		if region == "" {
			region, _ = keyGrantedSingleRegion(provider, allowed)
		}
		if region != "" {
			return dispatchTarget{}, noAccountsError(fmt.Sprintf("no %s/%s accounts available", provider, region))
		}
		return dispatchTarget{}, noAccountsError(fmt.Sprintf("no %s accounts available", provider))
	}
	if len(allowed) > 0 {
		return dispatchTarget{}, noAccountsError("no accounts available for this api key")
	}
	return dispatchTarget{}, NewExecutionError(Classified{
		Kind: accounts.KindUnavailable, Status: http.StatusServiceUnavailable,
		Code: "no_accounts_configured", Type: "api_error", Message: "no worker accounts configured",
	}, nil)
}

func quotaPickError(model string) error {
	retryAfter := NextLocalMidnightCooldown()
	return NewExecutionError(Classified{
		Kind: accounts.KindQuota, Status: http.StatusTooManyRequests, Code: "insufficient_quota",
		Type: "insufficient_quota", Cooldown: retryAfter, RetryAfter: retryAfter,
		Message: quotaBlockedMessage(model),
	}, nil)
}

func (e ChatExecutor) modelPickError(requestID string, query RouteQuery) error {
	e.logModelRouteMiss(requestID, query)
	return NewExecutionError(Classified{
		Kind: accounts.KindModelNotAvailable, Status: http.StatusBadRequest,
		Code: "model_not_available", Type: "invalid_request_error",
		Message: fmt.Sprintf("model_not_available: %s is not available for the selected accounts", query.PublicModel),
	}, nil)
}
