package executor

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/route"
)

func (e ChatExecutor) pickSeats(requestID, prefer, providerFilter, regionFilter, publicModel string, allowed []string, excluded map[string]struct{}, eligible func(Item) bool, plan *AggregatePlan, skips ...aggregateMemberSkip) (Item, error) {
	var skip aggregateMemberSkip
	if len(skips) > 0 {
		skip = skips[0]
	}
	order := e.orderedSeats(plan, publicModel, allowed, excluded, eligible, len(excluded) == 0, skip)
	var picked Item
	err := route.WalkSeats(order, plan == nil || plan.AllowFallbacks, func(seat accounts.RouteSeat) error {
		child := planForSeat(plan, seat)
		item, pickErr := e.pick(requestID, prefer, providerFilter, regionFilter, publicModel, allowed, excluded, eligible, child, skip)
		if pickErr != nil {
			return pickErr
		}
		picked = item
		return nil
	}, seatMiss, noAccountsError("no accounts available"))
	if err != nil {
		return Item{}, err
	}
	return picked, nil
}

func (e ChatExecutor) orderedSeats(plan *AggregatePlan, publicModel string, allowed []string, excluded map[string]struct{}, eligible func(Item) bool, advance bool, skips ...aggregateMemberSkip) []accounts.RouteSeat {
	var skip aggregateMemberSkip
	if len(skips) > 0 {
		skip = skips[0]
	}
	seats := append([]accounts.RouteSeat(nil), plan.Seats...)
	strategy := e.effectivePlanStrategy(plan)
	readyNeeded := strategy == accounts.AggregationLeastBusy ||
		strategy == accounts.AggregationFEFOStrategy ||
		strategy == accounts.AggregationAdaptive
	var ready []Item
	if readyNeeded {
		ready = e.readyFor(plan, publicModel, allowed, excluded, eligible, skip)
	}
	now := time.Now()
	metrics := make([]route.SeatMetric, len(seats))
	for i, seat := range seats {
		m := route.SeatMetric{
			Index:       i,
			ID:          seat.ID,
			RotationKey: seatRotationKey(seat),
			Priority:    seat.Priority,
			Weight:      seat.Weight,
		}
		switch strategy {
		case accounts.AggregationLeastBusy:
			m.InFlight = seatInFlight(seat, ready)
		case accounts.AggregationFEFOStrategy:
			m.ExpiryUnix, m.ExpiryOK = seatExpiry(seat, ready, now)
		case accounts.AggregationAdaptive:
			q := RouteQuery{PublicModel: publicModel, ModelResolver: plan.resolverAt(time.Now(), skip)}
			m.AdaptiveWeight = seatAdaptiveWeight(seat, ready, e.adaptiveSamples(), q)
		}
		metrics[i] = m
	}
	opts := route.SeatOrderOptions{
		RotateKey:   plan.ID + "|seats",
		Advance:     advance,
		RandFloat64: adaptiveRandFloat64,
	}
	if e.Pool != nil {
		opts.RotateIDs = e.Pool.RotateIDs
	}
	ordered := route.OrderSeats(route.SeatStrategy(strategy), metrics, opts)
	out := make([]accounts.RouteSeat, 0, len(ordered))
	for _, m := range ordered {
		if m.Index >= 0 && m.Index < len(seats) {
			out = append(out, seats[m.Index])
		}
	}
	return out
}

func (e ChatExecutor) adaptiveSamples() map[string]*adaptiveSample {
	if e.Pool == nil {
		return map[string]*adaptiveSample{}
	}
	return e.Pool.adaptiveSnapshot()
}

func seatInFlight(seat accounts.RouteSeat, ready []Item) int {
	plan := NewAggregatePlan(accounts.Aggregation{Members: seatLeaves(seat)})
	total := 0
	for _, item := range ready {
		if plan.CanServeAccount(item) {
			total += item.InFlight
		}
	}
	return total
}

func seatAdaptiveWeight(seat accounts.RouteSeat, ready []Item, samples map[string]*adaptiveSample, q RouteQuery) float64 {
	base := float64(seat.Weight)
	if base < 1 {
		base = 1
	}
	plan := NewAggregatePlan(accounts.Aggregation{Members: seatLeaves(seat)})
	matched := make([]Item, 0, 4)
	for _, item := range ready {
		if plan.CanServeAccount(item) {
			matched = append(matched, item)
		}
	}
	if len(matched) == 0 {
		// Keep a tiny probe weight so empty seats still rotate into view when
		// peers recover; pick will miss and walk the next seat.
		return 0.01 * base
	}
	median := peerLatencyMedian(matched, samples, q)
	best := 0.0
	for _, item := range matched {
		member, ok := plan.matchMember(item)
		model := ""
		if ok {
			model = member.Model
		}
		// Unit account weight so the seat's own weight (not the account's)
		// is the operator knob between dispatch members.
		probe := item
		probe.Weight = 1
		w := adaptiveScoreWeight(probe, lookupAdaptiveSample(samples, item.ID, model), median, q)
		if w > best {
			best = w
		}
	}
	if best < 0.01 {
		best = 0.01
	}
	return base * best
}

func (e ChatExecutor) readyFor(plan *AggregatePlan, publicModel string, allowed []string, excluded map[string]struct{}, eligible func(Item) bool, skips ...aggregateMemberSkip) []Item {
	if e.Pool == nil {
		return nil
	}
	var skip aggregateMemberSkip
	if len(skips) > 0 {
		skip = skips[0]
	}
	flat := *plan
	flat.Seats = nil
	return e.Pool.ReadyItems(e.routeQueryWithSkip("", "", "", publicModel, allowed, excluded, eligible, &flat, skip))
}

func planForSeat(parent *AggregatePlan, seat accounts.RouteSeat) *AggregatePlan {
	leaves := seatLeaves(seat)
	id := parent.ID
	strategy := accounts.AggregationPriority
	if seat.Kind == "group" {
		id = seat.GroupID
		strategy = seat.GroupStrategy
	}
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: id, Strategy: strategy, AllowFallbacks: parent.AllowFallbacks, MaxAttempts: parent.MaxAttempts,
		ReasoningEffort: parent.ReasoningEffort, Members: leaves,
	})
	if seat.Kind == "group" && len(seat.GroupSeats) > 0 {
		plan.Seats = seat.GroupSeats
		plan.Strategy = seat.GroupStrategy
	}
	return plan
}

func seatLeaves(seat accounts.RouteSeat) []accounts.AggregationMember {
	if seat.Kind == "member" {
		return []accounts.AggregationMember{seat.Member}
	}
	if len(seat.GroupMembers) > 0 {
		return append([]accounts.AggregationMember(nil), seat.GroupMembers...)
	}
	var out []accounts.AggregationMember
	for _, child := range seat.GroupSeats {
		out = append(out, seatLeaves(child)...)
	}
	return out
}

func seatRotationKey(seat accounts.RouteSeat) string {
	switch seat.Kind {
	case "member":
		member := seat.Member
		return strings.Join([]string{
			"member",
			seat.ID,
			strings.TrimSpace(member.AccountID),
			strings.ToLower(strings.TrimSpace(member.Provider)),
			strings.ToLower(strings.TrimSpace(member.Region)),
			strings.TrimSpace(member.Model),
			strconv.Itoa(member.Priority),
		}, "\x00")
	default:
		return strings.Join([]string{
			seat.Kind,
			seat.ID,
			seat.GroupID,
			strconv.Itoa(seat.Priority),
		}, "\x00")
	}
}

func seatExpiry(seat accounts.RouteSeat, ready []Item, now time.Time) (int64, bool) {
	plan := NewAggregatePlan(accounts.Aggregation{Members: seatLeaves(seat)})
	best := int64(0)
	ok := false
	for _, item := range ready {
		member, matched := plan.matchMember(item)
		if !matched {
			continue
		}
		// FEFO packs are scoped to the concrete member model, not the logical
		// aggregation id. The public logical model made a group seat look like
		// it had no expiry at all.
		expiry, depleted := fefoExpiry(item, member.Model, now)
		if depleted || expiry == 0 {
			continue
		}
		if !ok || expiry < best {
			best = expiry
			ok = true
		}
	}
	return best, ok
}

func seatMiss(err error) bool {
	var execution *ExecutionError
	if !errors.As(err, &execution) {
		return false
	}
	switch execution.Classified.Code {
	case "model_not_available", "no_accounts_configured", "no_accounts", "rate_limit", "insufficient_quota":
		return true
	default:
		return strings.Contains(execution.Classified.Message, "no accounts")
	}
}

// PreviewAttempt is one concrete model in the order a request would try it.
type PreviewAttempt struct {
	ID       string `json:"id"`
	Model    string `json:"model"`
	Provider string `json:"provider"`
	Region   string `json:"region,omitempty"`
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
}

// ExplainSeats lists leaf members in seat order and marks leaves that have no
// ready account. When failover is disabled it mirrors the first-seat lock the
// request path enforces: later seat cards are reported as skipped so the
// preview cannot imply they will be tried.
func ExplainSeats(pool *Pool, plan *AggregatePlan) []PreviewAttempt {
	if plan == nil {
		return nil
	}
	var out []PreviewAttempt
	if len(plan.Seats) == 0 {
		for _, member := range plan.Members {
			attempt := attemptFor(pool, plan, member)
			if plan.lockSeatGroup > 0 && member.SeatGroup != plan.lockSeatGroup {
				attempt.Status = "skipped"
				attempt.Reason = "locked_first_seat"
			}
			out = append(out, attempt)
		}
		return out
	}
	locked := !plan.AllowFallbacks
	var walk func(seats []accounts.RouteSeat, topLevel bool)
	walk = func(seats []accounts.RouteSeat, topLevel bool) {
		for index, seat := range seats {
			if locked && topLevel && index > 0 {
				out = append(out, lockedSeatAttempt(seat))
				continue
			}
			switch seat.Kind {
			case "member":
				out = append(out, attemptFor(pool, plan, seat.Member))
			case "group":
				if len(seat.GroupSeats) > 0 {
					walk(seat.GroupSeats, false)
					continue
				}
				for _, member := range seat.GroupMembers {
					out = append(out, attemptFor(pool, plan, member))
				}
			}
		}
	}
	walk(plan.Seats, true)
	return out
}

// lockedSeatAttempt renders a seat card that failover-disabled routing will
// never reach. It deliberately does not inspect the pool: the seat is locked
// out regardless of account readiness.
func lockedSeatAttempt(seat accounts.RouteSeat) PreviewAttempt {
	attempt := PreviewAttempt{Status: "skipped", Reason: "locked_first_seat"}
	switch seat.Kind {
	case "member":
		attempt.ID = seat.Member.Provider + "/" + seat.Member.Model
		attempt.Model = seat.Member.Model
		attempt.Provider = seat.Member.Provider
		attempt.Region = seat.Member.Region
	default:
		attempt.ID = seat.ID
	}
	return attempt
}

func attemptFor(pool *Pool, plan *AggregatePlan, member accounts.AggregationMember) PreviewAttempt {
	attempt := PreviewAttempt{
		ID: member.Provider + "/" + member.Model, Model: member.Model, Provider: member.Provider, Region: member.Region, Status: "waiting",
	}
	if pool == nil {
		return attempt
	}
	one := NewAggregatePlan(accounts.Aggregation{ID: plan.ID, Strategy: accounts.AggregationPriority, Members: []accounts.AggregationMember{member}})
	if len(pool.ReadyItems(RouteQuery{PublicModel: plan.ID, ModelResolver: one.resolver()})) == 0 {
		attempt.Status = "skipped"
		attempt.Reason = "no ready account"
	}
	return attempt
}
