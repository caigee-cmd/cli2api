package executor

import (
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// fefoBillingUTCOffsetSeconds is the credit-package billing calendar. WorkBuddy
// reports CycleEndTime as a UTC+8 wall clock, so two expiries on the same
// billing day share one priority batch even when their timestamps differ.
const fefoBillingUTCOffsetSeconds = 8 * 60 * 60

// effectiveCreditModel resolves an account alias to the model whose pricing
// actually applies. A free alias must stay free, and an empty/auto model must
// not pretend to spend credits.
func effectiveCreditModel(item Item, publicModel string) string {
	model := routeModel(publicModel)
	if target := item.ModelAliases[model]; target != "" {
		model = routeModel(target)
	}
	return model
}

// routeQuotaExceeded is the single quota gate for routing. The historical
// strategies keep the cached Exceeded flag; FEFO additionally treats a
// trustworthy package set with no live positive balance as exhausted, because
// an expired package can leave Exceeded false until the next quota refresh.
func routeQuotaExceeded(item Item, q RouteQuery) bool {
	// An aggregated virtual ID must not be used to decide free/paid or to look
	// up credit pricing: each member may resolve to a different real model
	// with a different price. Resolve first so FEFO gates the concrete model.
	model := effectiveModel(item, q)
	if !q.fefoNow.IsZero() {
		model = effectiveCreditModel(item, model)
	}
	if itemServesFreeModel(item, model) {
		return false
	}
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
	model := effectiveCreditModel(item, publicModel)
	if model == "" || itemServesFreeModel(item, model) {
		return 0, false
	}
	earliest, depleted, tracked := fefoQuotaState(item, now)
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

// fefoCandidates narrows the already healthy/model/region/concurrency-filtered
// pool to each provider's earliest billing day. Providers are grouped by family
// so a Qoder or Kimi account never has to compete with a WorkBuddy expiry, and
// the existing ID-cursor round-robin still distributes that day's requests.
// A provider with no usable dates keeps all of its accounts; inside a provider
// that has dated accounts, unknown-date accounts are fallback candidates that
// rejoin as soon as no dated account is available.
func fefoCandidates(available []Item, publicModel string, now time.Time, resolver func(Item) string) []Item {
	if len(available) < 2 {
		return available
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
	for _, item := range available {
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
		return available
	}
	out := make([]Item, 0, len(available))
	for _, item := range available {
		family := accounts.NormalizeProviderFamily(item.Provider)
		if !known[family] {
			out = append(out, item)
			continue
		}
		expiry, _ := fefoExpiry(item, resolved(item), now)
		if expiry <= 0 || fefoCreditDay(expiry) != minDay[family] {
			continue
		}
		out = append(out, item)
	}
	if len(out) == 0 {
		return available
	}
	return out
}

// HasFEFOQuota reports whether a completed request could have consumed a
// trustworthy package balance under the global FEFO strategy. The legacy
// caller supplies a public model, so account aliases still apply.
func (p *Pool) HasFEFOQuota(accountID, publicModel string) bool {
	return p.hasFEFOQuotaForUse(accountID, publicModel, false, false)
}

// HasRouteFEFOQuota checks the actual model key captured at dispatch. An
// aggregate FEFO path is eligible independently of the global pool strategy.
func (p *Pool) HasRouteFEFOQuota(accountID, concreteModel string, aggregateFEFO bool) bool {
	return p.hasFEFOQuotaForUse(accountID, concreteModel, aggregateFEFO, true)
}

func (p *Pool) hasFEFOQuotaForUse(accountID, model string, aggregateFEFO, concrete bool) bool {
	if p == nil || accountID == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !aggregateFEFO && p.routingStrategy != RoutingStrategyFEFO {
		return false
	}
	item, ok := p.fefoQuotaAccountLocked(accountID)
	if !ok {
		return false
	}
	if !concrete {
		model = effectiveCreditModel(item, model)
		return model != "" && !itemServesFreeModel(item, model)
	}
	// The dispatched key is authoritative, even if it is also an alias in
	// the current pool snapshot. Compare it directly to canonical free IDs.
	if model == "" || model == "auto" || model != CanonicalModelID(model) {
		return false
	}
	for _, free := range item.FreeModels {
		if CanonicalModelID(free) == model {
			return false
		}
	}
	return true
}

// FEFOQuotaAccount returns the latest item for a queued after-use refresh
// only while it still has trustworthy packages. Request-specific strategy
// and model checks belong to admission, not the account-wide fetch.
func (p *Pool) FEFOQuotaAccount(accountID string) (Item, bool) {
	if p == nil || accountID == "" {
		return Item{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	item, ok := p.fefoQuotaAccountLocked(accountID)
	if !ok {
		return Item{}, false
	}
	return item.clone(), true
}

func (p *Pool) fefoQuotaAccountLocked(accountID string) (Item, bool) {
	for _, item := range p.items {
		if item.ID != accountID {
			continue
		}
		_, _, tracked := fefoQuotaState(item, time.Now())
		if tracked {
			return item, true
		}
		break
	}
	return Item{}, false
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
