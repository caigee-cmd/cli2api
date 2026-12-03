package executor

import (
	"math"
	"strconv"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// aggregateRouteResult keeps the selected member and miss evidence from the
// same pool snapshot. A cooling hint has an item and a member but no slot.
type aggregateRouteResult struct {
	Item         Item
	Member       accounts.AggregationMember
	Available    bool
	FEFO         bool // the selected path uses FEFO at one or more levels
	RetryAfter   time.Duration
	HasRoute     bool
	Saturated    bool
	QuotaBlocked bool
	Scoped       bool
}

// ReserveAggregate selects the best concrete member/account and reserves one
// account slot atomically. When only cooling candidates match, found is true
// and reserved is false; the returned member describes the retry hint.
func (p *Pool) ReserveAggregate(plan *AggregatePlan, q RouteQuery) (item Item, member accounts.AggregationMember, found, reserved bool) {
	result := p.selectAggregate(plan, q, true)
	return result.Item, result.Member, result.Available || result.RetryAfter > 0, result.Available
}

// HasAggregateRoute probes whether the requested route has a capable member
// without consulting cooldowns, quota, the capacity limit, or rotation state.
func (p *Pool) HasAggregateRoute(plan *AggregatePlan, q RouteQuery) bool {
	if p == nil || plan == nil {
		return false
	}
	root := buildAggregateNode(plan)
	scope := aggregateScope(q)
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, item := range p.items {
		if routeReadyAndScoped(item, scope) && root.hasMember(item, q.ExcludedModels) {
			return true
		}
	}
	return false
}

// selectAggregate examines the entire strategy tree, adjusts in-flight count,
// and commits the selected path's cursors under one lock. Preview does not
// initialize rotation state or advance any cursor.
func (p *Pool) selectAggregate(plan *AggregatePlan, q RouteQuery, reserve bool) aggregateRouteResult {
	if p == nil || plan == nil {
		return aggregateRouteResult{}
	}
	root := buildAggregateNode(plan)
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now()
	q.StrategyOverride = string(root.strategy)
	q, _ = p.configureRouteLocked(q, now)
	scan := aggregateScan{pool: p, query: q, now: now}
	scope := aggregateScope(q)
	var scoped []int
	var preferred []int
	for i, item := range p.items {
		if routeReadyAndScoped(item, scope) {
			scoped = append(scoped, i)
			if q.PreferAccount != "" && q.PreferAccount == item.ID {
				preferred = append(preferred, i)
			}
		}
	}
	if len(scoped) == 0 {
		return aggregateRouteResult{}
	}

	key := rotationKey(q) + "|aggregate|" + strconv.Quote(plan.ID)
	if len(preferred) > 0 {
		choice := scan.choose(root, preferred, key, false)
		if choice != nil {
			// Like an ordinary account pin, taking a preferred slot does not
			// move strategy cursors used by non-preferred traffic.
			return scan.finish(choice, reserve, false)
		}
	}
	choice := scan.choose(root, scoped, key, false)
	return scan.finish(choice, reserve, true)
}

// ExcludedModels is tested with the resolved member model, never with the
// virtual name. Other scoping (provider, region, grants, account exclusion,
// protocol) is common to all leaves and checked once per pool item.
func aggregateScope(q RouteQuery) RouteQuery {
	q.ExcludedModels = nil
	return q
}

type aggregateCandidate struct {
	index  int
	member accounts.AggregationMember
	key    string
	expiry int64
	fefo   bool
}

type aggregateChoice struct {
	target  aggregateCandidate
	cursors []aggregateCursor
}

type aggregateCursor struct {
	key   string
	value string
}

type aggregateScan struct {
	pool    *Pool
	query   RouteQuery
	now     time.Time
	result  aggregateRouteResult
	cooling aggregateCandidate
	resume  time.Time
}

func (s *aggregateScan) finish(choice *aggregateChoice, reserve, rotate bool) aggregateRouteResult {
	result := s.result
	result.Scoped = true
	if choice != nil {
		item := &s.pool.items[choice.target.index]
		if reserve {
			acquireItemLocked(item, s.now)
			if rotate {
				for _, cursor := range choice.cursors {
					s.pool.ensureRotationKey(cursor.key)
					s.pool.lastPicked[cursor.key] = cursor.value
				}
			}
		}
		result.Item, result.Member, result.Available = item.clone(), choice.target.member, true
		result.FEFO = choice.target.fefo
	} else if !s.resume.IsZero() {
		result.Item = s.pool.items[s.cooling.index].clone()
		result.Member = s.cooling.member
		result.RetryAfter = s.resume.Sub(s.now)
	}
	return result
}

func (n *aggregateNode) hasMember(item Item, excluded map[routeModelKey]struct{}) bool {
	for _, seat := range n.seats {
		if seat.node.hasMember(item, excluded) {
			return true
		}
	}
	region := itemRegion(item)
	for _, member := range n.members[itemProvider(item)] {
		if _, ok := n.memberKey(item, region, member, excluded); ok {
			return true
		}
	}
	return false
}

// An account-specific member overrides a provider-wide member only for the
// same concrete account/model, not for every other model the account serves.
// Its configured priority and weight still win even if the wildcard comes
// first. Both sides honor the item's alias when identifying the real model.
func (n *aggregateNode) memberKey(item Item, region string, member accounts.AggregationMember, excluded map[routeModelKey]struct{}) (routeModelKey, bool) {
	if !aggregateMemberInScope(item.ID, region, member) || !itemCouldServeModel(item, member.Model) {
		return routeModelKey{}, false
	}
	key := accountRouteModelKey(item, member.Model)
	if _, skip := excluded[key]; skip {
		return routeModelKey{}, false
	}
	if member.AccountID == "" {
		for _, pin := range n.pins[item.ID] {
			if aggregateMemberProvider(pin.Provider) == aggregateMemberProvider(member.Provider) &&
				aggregateMemberInScope(item.ID, region, pin) && accountRouteModelKey(item, pin.Model) == key &&
				itemCouldServeModel(item, pin.Model) {
				return routeModelKey{}, false
			}
		}
	}
	return key, true
}

func (s *aggregateScan) choose(node *aggregateNode, scoped []int, key string, fefo bool) *aggregateChoice {
	fefo = fefo || node.strategy == accounts.AggregationFEFOStrategy
	if len(node.seats) > 0 {
		return s.chooseSeat(node, scoped, key, fefo)
	}
	var available []aggregateCandidate
	q := s.query
	q.ModelResolver = nil
	q.fefoNow = time.Time{}
	if fefo {
		q.fefoNow = s.now
	}
	for _, i := range scoped {
		item := s.pool.items[i]
		region := itemRegion(item)
		for _, member := range node.members[itemProvider(item)] {
			target, ok := node.memberKey(item, region, member, q.ExcludedModels)
			if !ok {
				continue
			}
			s.result.HasRoute = true
			q.PublicModel = member.Model
			if !fefo {
				// Price the actual model, not the configured alias spelling.
				// The FEFO gate already resolves aliases, so passing the
				// target there could follow a second alias by accident.
				q.PublicModel = AccountModelID(item, member.Model)
			}
			if routeQuotaExceeded(item, q) {
				s.result.QuotaBlocked = true
				continue
			}
			q.PublicModel = member.Model // resumeAt resolves the cooldown key itself
			candidate := aggregateCandidate{index: i, member: member, key: item.ID + "\x00" + target.Model, fefo: fefo}
			if until := resumeAt(item, q); until.After(s.now) {
				if s.resume.IsZero() || until.Before(s.resume) {
					s.cooling, s.resume = candidate, until
				}
				continue
			}
			if itemSaturated(item) {
				s.result.Saturated = true
				continue
			}
			if fefo {
				candidate.expiry, _ = fefoExpiry(item, member.Model, s.now)
			}
			available = append(available, candidate)
		}
	}
	if len(available) == 0 {
		return nil
	}
	return s.chooseMember(node.strategy, available, key)
}

func (s *aggregateScan) chooseMember(strategy accounts.AggregationStrategy, available []aggregateCandidate, key string) *aggregateChoice {
	switch strategy {
	case accounts.AggregationPriority:
		tier := available[0].member.Priority
		for _, candidate := range available[1:] {
			if candidate.member.Priority < tier {
				tier = candidate.member.Priority
			}
		}
		available = filterAggregateMembers(available, func(c aggregateCandidate) bool { return c.member.Priority == tier })
		key += "/priority/" + strconv.Itoa(tier)
	case accounts.AggregationFillFirst:
		best := available[0]
		for _, candidate := range available[1:] {
			if candidate.member.Weight > best.member.Weight ||
				(candidate.member.Weight == best.member.Weight && candidate.key < best.key) {
				best = candidate
			}
		}
		return &aggregateChoice{target: best}
	case accounts.AggregationFEFOStrategy:
		// As in the ordinary pool, compare billing days within each provider
		// but let different providers share the route.
		earliest := make(map[string]int64)
		for _, candidate := range available {
			if candidate.expiry == 0 {
				continue
			}
			family := itemProvider(s.pool.items[candidate.index])
			if day := fefoCreditDay(candidate.expiry); earliest[family] == 0 || day < earliest[family] {
				earliest[family] = day
			}
		}
		available = filterAggregateMembers(available, func(c aggregateCandidate) bool {
			day := earliest[itemProvider(s.pool.items[c.index])]
			return day == 0 || (c.expiry > 0 && fefoCreditDay(c.expiry) == day)
		})
	case accounts.AggregationLeastQuotaFirst, accounts.AggregationMostQuotaFirst:
		var best float64
		var known bool
		most := strategy == accounts.AggregationMostQuotaFirst
		for _, candidate := range available {
			if ratio, ok := s.quotaRatio(candidate); ok && (!known || betterRatio(ratio, best, most)) {
				best, known = ratio, true
			}
		}
		if known {
			available = filterAggregateMembers(available, func(c aggregateCandidate) bool {
				ratio, ok := s.quotaRatio(c)
				return ok && ratio == best
			})
		}
	}

	// The cursor is per tier. A temporarily unavailable member does not
	// reseat the rotation: resume from the lexical successor of its key.
	last := s.pool.lastPicked[key]
	first := available[0]
	var next aggregateCandidate
	for _, candidate := range available {
		if candidate.key < first.key {
			first = candidate
		}
		if candidate.key > last && (next.key == "" || candidate.key < next.key) {
			next = candidate
		}
	}
	if next.key == "" {
		next = first
	}
	return &aggregateChoice{target: next, cursors: []aggregateCursor{{key: key, value: next.key}}}
}

func betterRatio(a, b float64, most bool) bool {
	if most {
		return a > b
	}
	return a < b
}

func (s *aggregateScan) quotaRatio(candidate aggregateCandidate) (float64, bool) {
	ratio, known := quotaRemainingRatio(s.pool.items[candidate.index])
	return ratio, known && !math.IsNaN(ratio)
}

func filterAggregateMembers(candidates []aggregateCandidate, keep func(aggregateCandidate) bool) []aggregateCandidate {
	out := candidates[:0]
	for _, c := range candidates {
		if keep(c) {
			out = append(out, c)
		}
	}
	return out
}

func (s *aggregateScan) chooseSeat(node *aggregateNode, scoped []int, key string, fefo bool) *aggregateChoice {
	var best *aggregateChoice
	bestIndex := -1
	cursorKey := key + "/seats"
	for i, seat := range node.seats {
		child := s.choose(seat.node, scoped, key+"/"+strconv.Quote(seat.key), fefo)
		if child == nil {
			continue
		}
		if best == nil || s.betterSeat(node, cursorKey, i, child.target, bestIndex, best.target) {
			bestIndex, best = i, child
		}
	}
	if best != nil {
		seat := node.seats[bestIndex]
		switch node.strategy {
		case accounts.AggregationPriority:
			cursorKey += "/priority/" + strconv.Itoa(seat.seat.Priority)
			fallthrough
		case accounts.AggregationRoundRobin:
			best.cursors = append(best.cursors, aggregateCursor{key: cursorKey, value: seat.key})
		}
	}
	return best
}

func (s *aggregateScan) betterSeat(node *aggregateNode, cursorKey string, i int, left aggregateCandidate, j int, right aggregateCandidate) bool {
	a, b := node.seats[i].seat, node.seats[j].seat
	switch node.strategy {
	case accounts.AggregationFillFirst:
		if a.Weight != b.Weight {
			return a.Weight > b.Weight
		}
		return a.ID < b.ID
	case accounts.AggregationLeastQuotaFirst, accounts.AggregationMostQuotaFirst:
		// Compare the account the child would dispatch, not some other
		// account in the child whose quota looks preferable.
		l, lOK := s.quotaRatio(left)
		r, rOK := s.quotaRatio(right)
		if lOK != rOK {
			return lOK
		}
		if lOK && l != r {
			return betterRatio(l, r, node.strategy == accounts.AggregationMostQuotaFirst)
		}
	case accounts.AggregationFEFOStrategy:
		if left.expiry != right.expiry {
			return left.expiry > 0 && (right.expiry == 0 || left.expiry < right.expiry)
		}
	case accounts.AggregationPriority:
		if a.Priority != b.Priority {
			return a.Priority < b.Priority
		}
		cursorKey += "/priority/" + strconv.Itoa(a.Priority)
		fallthrough
	case accounts.AggregationRoundRobin:
		last := s.pool.lastPicked[cursorKey]
		for k, seat := range node.seats {
			if seat.key == last {
				// Configured order remains stable even when the last selected
				// seat has no ready account on this request.
				return (i-k-1+len(node.seats))%len(node.seats) < (j-k-1+len(node.seats))%len(node.seats)
			}
		}
		return i < j
	}
	return a.Priority < b.Priority
}
