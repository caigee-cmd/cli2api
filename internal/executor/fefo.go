package executor

import (
	"math"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// fefoBillingUTCOffsetSeconds is the credit-package billing calendar. WorkBuddy
// reports CycleEndTime as a UTC+8 wall clock, so two expiries on the same
// billing day share one priority batch even when their timestamps differ.
const fefoBillingUTCOffsetSeconds = 8 * 60 * 60

// effectiveCreditModel returns the catalog model whose pricing applies for
// this request. Empty/auto models must not pretend to spend credits.
func effectiveCreditModel(_ Item, publicModel string) string {
	return routeModel(publicModel)
}

// routeQuotaExceeded is the single quota gate for routing. The historical
// strategies keep the cached Exceeded flag; FEFO additionally treats a
// trustworthy package set with no live positive balance as exhausted, because
// an expired package can leave Exceeded false until the next quota refresh.
func routeQuotaExceeded(item Item, q RouteQuery) bool {
	model := effectiveModel(item, q)
	return routeQuotaExceededPre(item, q, model, routeModel(model), isAutoModelName(model))
}

// routeQuotaExceededPre is routeQuotaExceeded with the model's normalized
// spellings already computed, so per-candidate scans do not re-normalize the
// same query model for every account.
func routeQuotaExceededPre(item Item, q RouteQuery, model, want string, auto bool) bool {
	if !q.fefoNow.IsZero() {
		model = effectiveCreditModel(item, model)
		want = routeModel(model)
		auto = isAutoModelName(model)
	}
	if itemServesFreeModelNorm(item, want) {
		return false
	}
	if auto && item.ModelsRestricted &&
		restrictedAutoFreeModel(item, restrictedAutoModelCandidates(item, true), time.Now()) != "" {
		return false
	}
	return routeQuotaExceededRemaining(item, q, model)
}

// routeQuotaExceededRemaining is the quota gate after the free-model and auto
// exemptions have been evaluated for model.
func routeQuotaExceededRemaining(item Item, q RouteQuery, model string) bool {
	if item.Quota != nil && item.Quota.Exceeded {
		return true
	}
	if !q.fefoNow.IsZero() {
		if model == "" {
			return false
		}
		if _, depleted, tracked := fefoQuotaState(item, q.fefoNow); tracked && depleted {
			return true
		}
	}
	// Unit-aware floor: block paid models once the account's remaining amount
	// is at or below the effective floor for its quota unit. A nil quota
	// (never sampled) is not blocked — there is no trustworthy value to compare.
	// WorkBuddy/Qoder/Command report "credits" (CLI2API_CREDIT_FLOOR), while
	// Devin/Kimi/Zhipu report "percent" (CLI2API_PERCENT_FLOOR). The two floors
	// are never compared across units: a numeric 100 in one never silently
	// gates the other. Trae entitlement packs and Codex rate-limit windows keep
	// their existing scheduling behaviour. Floor <= 0 disables that unit's
	// gate. Free models were already exempted above and never reach this point.
	if item.Quota == nil {
		return false
	}
	if item.Quota.Confidence == string(providers.QuotaConfidenceUnknown) {
		// Unknown quota is never a confirmed zero balance. Only an explicit
		// upstream Exceeded flag above may block it.
		return false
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
	if applies && floor > 0 && !(item.Quota.Remaining > floor) {
		return true
	}
	return false
}

// fefoQuotaState inspects one account's packages without reference to a model.
// tracked is true only when the provider explicitly scoped every reported
// package to this account and the package is credit-denominated. Such a set can
// prove "no live positive balance"; mixed, unscoped, or non-credit data cannot.
func fefoQuotaState(item Item, now time.Time) (earliest int64, depleted, tracked bool) {
	return fefoQuotaStatePtr(&item, now)
}

func fefoQuotaStatePtr(item *Item, now time.Time) (earliest int64, depleted, tracked bool) {
	quota := item.Quota
	if quota == nil || len(quota.Packages) == 0 || quota.HasAddOn || quota.HasResourcePackage {
		return 0, false, false
	}
	unknownDate := false
	live := false
	for _, pkg := range quota.Packages {
		if pkg.Scope != accounts.QuotaPackageScopeAccountFEFO || (pkg.Unit != "" && pkg.Unit != "credits") {
			return 0, false, false
		}
		// NaN fails this comparison too, so a malformed balance never counts as
		// spendable. A package with no reported expiry stays in the unknown
		// tier instead of borrowing the subscription or token lifetime.
		if !(pkg.Remain > 0) || (pkg.EndsAt > 0 && pkg.EndsAt <= now.Unix()) {
			continue
		}
		live = true
		if pkg.EndsAt <= 0 {
			unknownDate = true
			continue
		}
		if earliest == 0 || pkg.EndsAt < earliest {
			earliest = pkg.EndsAt
		}
	}
	if !live {
		return 0, true, true
	}
	if unknownDate {
		return 0, false, true
	}
	return earliest, false, true
}

// fefoExpiry returns the nearest live package expiry for a paid model. A free
// model never consumes credits, so it never creates FEFO priority or depletion.
func fefoExpiry(item Item, publicModel string, now time.Time) (expiry int64, depleted bool) {
	return fefoExpiryPtr(&item, publicModel, now)
}

func fefoExpiryPtr(item *Item, publicModel string, now time.Time) (expiry int64, depleted bool) {
	model := effectiveCreditModel(*item, publicModel)
	if model == "" || itemServesFreeModelPtr(item, model) {
		return 0, false
	}
	earliest, depleted, tracked := fefoQuotaStatePtr(item, now)
	if !tracked {
		return 0, false
	}
	return earliest, depleted
}

// fefoCreditDay maps an expiry instant onto the UTC+8 billing day. Expired
// packages are filtered by the caller before this comparison so a package that
// lapsed earlier today cannot remain the "nearest" batch.
func fefoCreditDay(expiry int64) int64 {
	return (expiry + fefoBillingUTCOffsetSeconds) / (24 * 60 * 60)
}

// fefoCandidateIdx narrows already healthy/model/region/concurrency-filtered
// candidate indices to each provider's earliest billing day, then applies a
// fully-observed quota-window reset tie-break.
func fefoCandidateIdx(items []Item, cand []int, publicModel string, now time.Time, resolver func(Item) string) []int {
	return fefoResetCandidateIdx(items, fefoDayCandidateIdx(items, cand, publicModel, now, resolver), now)
}

func fefoDayCandidateIdx(items []Item, cand []int, publicModel string, now time.Time, resolver func(Item) string) []int {
	if len(cand) < 2 {
		return cand
	}
	resolved := func(item Item) string {
		if resolver != nil {
			if model := resolver(item); model != "" {
				return model
			}
		}
		return publicModel
	}
	minDay := make(map[string]int64, 4)
	known := make(map[string]bool, 4)
	for _, idx := range cand {
		item := items[idx]
		expiry, _ := fefoExpiry(item, resolved(item), now)
		if expiry <= 0 {
			continue
		}
		family := accounts.NormalizeProviderFamily(item.Provider)
		day := fefoCreditDay(expiry)
		if !known[family] || day < minDay[family] {
			minDay[family] = day
			known[family] = true
		}
	}
	if len(known) == 0 {
		return cand
	}
	keep := func(idx int) bool {
		item := items[idx]
		family := accounts.NormalizeProviderFamily(item.Provider)
		if !known[family] {
			return true
		}
		expiry, _ := fefoExpiry(item, resolved(item), now)
		return expiry > 0 && fefoCreditDay(expiry) == minDay[family]
	}
	return filterFEFOIndices(cand, keep)
}

func fefoQuotaRemaining(item Item) (float64, bool) {
	return fefoQuotaRemainingPtr(&item)
}

func fefoQuotaRemainingPtr(item *Item) (float64, bool) {
	quota := item.Quota
	if quota == nil || strings.TrimSpace(quota.FetchedAt) == "" {
		return 0, false
	}
	value := quota.Remaining
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return value, true
}

func fefoQuotaResetAt(item Item, now time.Time) int64 {
	quota := item.Quota
	if quota == nil {
		return 0
	}
	var earliest int64
	for _, window := range quota.Windows {
		raw := strings.TrimSpace(window.ResetAt)
		if raw == "" {
			continue
		}
		reset, err := time.Parse(time.RFC3339, raw)
		if err != nil || !reset.After(now) {
			continue
		}
		unix := reset.Unix()
		if earliest == 0 || unix < earliest {
			earliest = unix
		}
	}
	return earliest
}

type fefoResetIndexGroup struct {
	remaining      float64
	remainingKnown bool
	equalRemaining bool
	resetKnown     bool
	minReset       int64
	changed        bool
}

func fefoResetCandidateIdx(items []Item, cand []int, now time.Time) []int {
	if len(cand) < 2 {
		return cand
	}
	groups := make(map[string]*fefoResetIndexGroup, 4)
	for _, idx := range cand {
		item := items[idx]
		family := accounts.NormalizeProviderFamily(item.Provider)
		remaining, remainingKnown := fefoQuotaRemaining(item)
		resetAt := fefoQuotaResetAt(item, now)
		g := groups[family]
		if g == nil {
			g = &fefoResetIndexGroup{
				remaining:      remaining,
				remainingKnown: remainingKnown,
				equalRemaining: true,
				resetKnown:     resetAt > 0,
				minReset:       resetAt,
			}
			groups[family] = g
			continue
		}
		if !remainingKnown || !g.remainingKnown || !sameFEFOQuota(g.remaining, remaining) {
			g.equalRemaining = false
		}
		if resetAt <= 0 {
			g.resetKnown = false
		} else if g.minReset == 0 {
			g.minReset = resetAt
		} else if resetAt < g.minReset {
			g.minReset = resetAt
			g.changed = true
		} else if resetAt > g.minReset {
			g.changed = true
		}
	}
	eligible := make(map[string]bool, len(groups))
	for family, g := range groups {
		if g.remainingKnown && g.equalRemaining && g.resetKnown && g.changed && g.minReset > 0 {
			eligible[family] = true
		}
	}
	if len(eligible) == 0 {
		return cand
	}
	return filterFEFOIndices(cand, func(idx int) bool {
		item := items[idx]
		family := accounts.NormalizeProviderFamily(item.Provider)
		return !eligible[family] || fefoQuotaResetAt(item, now) == groups[family].minReset
	})
}

func filterFEFOIndices(cand []int, keep func(int) bool) []int {
	n := 0
	for _, idx := range cand {
		if keep(idx) {
			n++
		}
	}
	if n == 0 {
		return cand
	}
	w := 0
	for _, idx := range cand {
		if keep(idx) {
			cand[w] = idx
			w++
		}
	}
	return cand[:w]
}

func sameFEFOQuota(a, b float64) bool {
	if math.IsNaN(a) || math.IsNaN(b) || math.IsInf(a, 0) || math.IsInf(b, 0) {
		return false
	}
	scale := math.Max(1, math.Max(math.Abs(a), math.Abs(b)))
	return math.Abs(a-b) <= 1e-9*scale
}

// HasFEFOQuota reports whether a completed request could have consumed a
// trustworthy package balance. Runtime uses this gate to refresh only opt-in,
// supported routes; the historical strategies add no upstream traffic.
func (p *Pool) HasFEFOQuota(accountID, publicModel string) bool {
	if p == nil || accountID == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// Global FEFO always refreshes. When aggregation override is on, a model
	// may pick FEFO even if the pool default is not — still refresh when the
	// account carries a tracked package (otherwise a no-op).
	if p.routingStrategy != RoutingStrategyFEFO && !p.aggregationStrategyOverride {
		return false
	}
	for _, item := range p.items {
		if item.ID != accountID {
			continue
		}
		model := effectiveCreditModel(item, publicModel)
		if model == "" || itemServesFreeModel(item, model) {
			return false
		}
		_, _, tracked := fefoQuotaState(item, time.Now())
		return tracked
	}
	return false
}

// FEFOQuotaDepleted reports whether an account routed by FEFO has a
// trustworthy package set with no live positive balance. A naturally expired
// cache looks exactly like this while its top-level Exceeded flag stays false.
// The runtime stale-quota sweep uses it to discover newly granted upstream
// packages; unknown scopes or dates never qualify.
func (p *Pool) FEFOQuotaDepleted(accountID string) bool {
	if p == nil || accountID == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.routingStrategy != RoutingStrategyFEFO {
		return false
	}
	for _, item := range p.items {
		if item.ID != accountID {
			continue
		}
		_, depleted, tracked := fefoQuotaState(item, time.Now())
		return tracked && depleted
	}
	return false
}
