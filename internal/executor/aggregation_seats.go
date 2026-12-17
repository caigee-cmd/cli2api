package executor

import (
	"errors"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func (e ChatExecutor) pickSeats(requestID, prefer, providerFilter, regionFilter, publicModel string, allowed []string, excluded map[string]struct{}, eligible func(Item) bool, plan *AggregatePlan) (Item, error) {
	order := e.orderedSeats(plan, publicModel, allowed, excluded, eligible, len(excluded) == 0)
	// Failover disabled locks the route to the first ordered seat. The outer
	// attempt budget already caps request retries (attempts=1); this closes the
	// selection-phase cross-seat walk so a primary seat with no ready account
	// fails fast instead of silently escaping to a later provider/seat (for
	// example the last "custom API" seat). With failover enabled the ordered
	// walk below stays the standard ordered-failover behavior.
	if plan != nil && !plan.AllowFallbacks && len(order) > 1 {
		order = order[:1]
	}
	var first error
	for _, seat := range order {
		child := planForSeat(plan, seat)
		item, err := e.pick(requestID, prefer, providerFilter, regionFilter, publicModel, allowed, excluded, eligible, child)
		if err == nil {
			return item, nil
		}
		if first == nil {
			first = err
		}
		if !seatMiss(err) {
			return Item{}, err
		}
	}
	if first != nil {
		return Item{}, first
	}
	return Item{}, noAccountsError("no accounts available")
}

func (e ChatExecutor) orderedSeats(plan *AggregatePlan, publicModel string, allowed []string, excluded map[string]struct{}, eligible func(Item) bool, advance bool) []accounts.RouteSeat {
	seats := append([]accounts.RouteSeat(nil), plan.Seats...)
	strategy := e.effectivePlanStrategy(plan)
	switch strategy {
	case accounts.AggregationFillFirst:
		sort.SliceStable(seats, func(i, j int) bool {
			if seats[i].Weight != seats[j].Weight {
				return seats[i].Weight > seats[j].Weight
			}
			return seats[i].ID < seats[j].ID
		})
	case accounts.AggregationWeightedRoundRobin:
		// Balanced: weight-order then rotate (uniform weights ≈ round-robin).
		sort.SliceStable(seats, func(i, j int) bool {
			if seats[i].Weight != seats[j].Weight {
				return seats[i].Weight > seats[j].Weight
			}
			return seats[i].ID < seats[j].ID
		})
		return e.rotateSeats(plan.ID+"|seats", seats, advance)
	case accounts.AggregationLeastBusy:
		ready := e.readyFor(plan, publicModel, allowed, excluded, eligible)
		sort.SliceStable(seats, func(i, j int) bool {
			left := seatInFlight(seats[i], ready)
			right := seatInFlight(seats[j], ready)
			if left != right {
				return left < right
			}
			if seats[i].Priority != seats[j].Priority {
				return seats[i].Priority < seats[j].Priority
			}
			return seats[i].ID < seats[j].ID
		})
	case accounts.AggregationFEFOStrategy:
		ready := e.readyFor(plan, publicModel, allowed, excluded, eligible)
		now := time.Now()
		sort.SliceStable(seats, func(i, j int) bool {
			left, leftOK := seatExpiry(seats[i], ready, now)
			right, rightOK := seatExpiry(seats[j], ready, now)
			if leftOK != rightOK {
				return leftOK
			}
			if leftOK && left != right {
				return left < right
			}
			return seats[i].Priority < seats[j].Priority
		})
	case accounts.AggregationAdaptive:
		ready := e.readyFor(plan, publicModel, allowed, excluded, eligible)
		return orderSeatsAdaptive(seats, ready, e.Pool)
	default:
		// priority / ordered: lowest Priority first, then stable id.
		sort.SliceStable(seats, func(i, j int) bool {
			if seats[i].Priority != seats[j].Priority {
				return seats[i].Priority < seats[j].Priority
			}
			return seats[i].ID < seats[j].ID
		})
	}
	return seats
}

func (e ChatExecutor) rotateSeats(key string, seats []accounts.RouteSeat, advance bool) []accounts.RouteSeat {
	// Seat ids come from the editable document and are not guaranteed unique.
	// Rotate a stable key so a duplicate id cannot collapse two seats onto the
	// map's last value. The list index is added only when two seats are
	// otherwise identical, so reordering distinct seats does not move the cursor.
	base := make([]string, len(seats))
	count := make(map[string]int, len(seats))
	for i, seat := range seats {
		base[i] = seatRotationKey(seat)
		count[base[i]]++
	}
	keys := make([]string, len(seats))
	byKey := make(map[string]accounts.RouteSeat, len(seats))
	dup := make(map[string]int, len(seats))
	for i, seat := range seats {
		rotKey := base[i]
		if count[rotKey] > 1 {
			n := dup[rotKey]
			dup[rotKey]++
			rotKey = rotKey + "#" + strconv.Itoa(n)
		}
		keys[i] = rotKey
		byKey[rotKey] = seat
	}
	if e.Pool != nil {
		keys = e.Pool.RotateIDs(key, keys, advance)
	}
	rotated := make([]accounts.RouteSeat, 0, len(keys))
	for _, rotKey := range keys {
		rotated = append(rotated, byKey[rotKey])
	}
	return rotated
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

// orderSeatsAdaptive ranks dispatch seats by live health of ready accounts
// under each seat, then weighted-random orders them with an exploration floor
// so recovering members keep getting probed.
func orderSeatsAdaptive(seats []accounts.RouteSeat, ready []Item, pool *Pool) []accounts.RouteSeat {
	if len(seats) <= 1 {
		return seats
	}
	samples := map[string]*adaptiveSample{}
	if pool != nil {
		samples = pool.adaptiveSnapshot()
	}
	type scored struct {
		seat   accounts.RouteSeat
		weight float64
	}
	scoredSeats := make([]scored, 0, len(seats))
	total := 0.0
	for _, seat := range seats {
		w := seatAdaptiveWeight(seat, ready, samples)
		scoredSeats = append(scoredSeats, scored{seat: seat, weight: w})
		total += w
	}
	if total <= 0 {
		return seats
	}
	explore := total * adaptiveExploreFloor
	perExplore := explore / float64(len(scoredSeats))
	for i := range scoredSeats {
		scoredSeats[i].weight = scoredSeats[i].weight*(1-adaptiveExploreFloor) + perExplore
	}
	// Weighted sample without replacement → failover try order.
	out := make([]accounts.RouteSeat, 0, len(scoredSeats))
	remaining := scoredSeats
	for len(remaining) > 0 {
		sum := 0.0
		for _, s := range remaining {
			sum += s.weight
		}
		r := rand.Float64() * sum
		cursor := 0.0
		pick := 0
		for i, s := range remaining {
			cursor += s.weight
			if r <= cursor {
				pick = i
				break
			}
		}
		out = append(out, remaining[pick].seat)
		remaining = append(remaining[:pick], remaining[pick+1:]...)
	}
	return out
}

func seatAdaptiveWeight(seat accounts.RouteSeat, ready []Item, samples map[string]*adaptiveSample) float64 {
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
	q := RouteQuery{}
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

func (e ChatExecutor) readyFor(plan *AggregatePlan, publicModel string, allowed []string, excluded map[string]struct{}, eligible func(Item) bool) []Item {
	if e.Pool == nil {
		return nil
	}
	flat := *plan
	flat.Seats = nil
	return e.Pool.ReadyItems(e.routeQuery("", "", "", publicModel, allowed, excluded, eligible, &flat))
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
