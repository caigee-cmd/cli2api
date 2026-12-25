package executor

import (
	"context"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// AggregatePlan is an immutable per-request snapshot of one logical model.
// It is resolved once in Prepare (before any Pool lock) and stored in the
// request context. Everything downstream treats it as read-only, so parallel
// requests never share mutable state and configuration updates cannot change
// the candidate set mid-flight.
type AggregatePlan struct {
	ID             string
	Strategy       accounts.AggregationStrategy
	AllowFallbacks bool
	MaxAttempts    int
	// ReasoningEffort is the logical model's configured default level. It fills
	// a request that carried no reasoning intent at all; it never overrides or
	// caps a level the client actually asked for.
	ReasoningEffort string
	// Members already filtered by the caller's provider grants and sorted by
	// priority. Immutable for the lifetime of the request.
	Members []accounts.AggregationMember
	// Seats is set when the selected path contains a nested aggregation.
	// The outer strategy orders seats; a group seat keeps its own strategy.
	// Nil means the flat member list is the whole route.
	Seats []accounts.RouteSeat
	// lockSeatGroup restricts a flat (Seats==nil) route to one canvas seat
	// card when failover is disabled. Zero means no lock. It is set only on
	// the top-level prepared plan; seat child plans leave it zero so the
	// locked card can still schedule across its own accounts.
	lockSeatGroup int
	// byProvider is a prebuilt index so resolver lookup is O(1) per item
	// instead of scanning all members for every account (O(N*M)).
	byProvider map[string][]accounts.AggregationMember
}

// NewAggregatePlan builds a plan and its lookup index. The caller must pass a
// snapshot whose Members slice will not be mutated afterwards.
func NewAggregatePlan(agg accounts.Aggregation) *AggregatePlan {
	plan := &AggregatePlan{
		ID:              agg.ID,
		Strategy:        agg.Strategy,
		AllowFallbacks:  agg.AllowFallbacks,
		MaxAttempts:     agg.MaxAttempts,
		ReasoningEffort: agg.ReasoningEffort,
		Members:         agg.Members,
		byProvider:      make(map[string][]accounts.AggregationMember, len(agg.Members)),
	}
	for _, member := range agg.Members {
		key := aggregateMemberProvider(member.Provider)
		plan.byProvider[key] = append(plan.byProvider[key], member)
	}
	return plan
}

// EnableStrictSeatLock makes a failover-disabled top-level plan stay on its
// first canvas seat card during flat Pool.PickRoute selection. It is a
// no-op for failover-enabled plans, nested-seat plans (pickSeats already
// truncates to the first ordered seat), and legacy member lists that carry
// no compile-time seat groups.
func (p *AggregatePlan) EnableStrictSeatLock() {
	if p == nil || p.AllowFallbacks || len(p.Seats) > 0 {
		return
	}
	for _, member := range p.Members {
		if member.SeatGroup > 0 {
			p.lockSeatGroup = member.SeatGroup
			return
		}
	}
}

// StrictFirstSeatLocked reports whether the plan is locked to its first
// canvas seat card. The console preview uses it to label seats that will not
// be tried.
func (p *AggregatePlan) StrictFirstSeatLocked() bool {
	return p != nil && p.lockSeatGroup > 0
}

// aggregateMemberProvider gives the same provider family for stored legacy
// members and newly compiled pipeline seats. An empty provider stays empty;
// NormalizeProviderFamily would otherwise default it to qoder.
func aggregateMemberProvider(provider string) string {
	raw := strings.ToLower(strings.TrimSpace(provider))
	if raw == "" {
		return ""
	}
	return accounts.NormalizeProviderFamily(raw)
}

type aggregatePlanContextKey struct{}

// WithAggregatePlan attaches a resolved plan to the context.
func WithAggregatePlan(ctx context.Context, plan *AggregatePlan) context.Context {
	if ctx == nil || plan == nil {
		return ctx
	}
	return context.WithValue(ctx, aggregatePlanContextKey{}, plan)
}

func aggregatePlanFrom(ctx context.Context) *AggregatePlan {
	if ctx == nil {
		return nil
	}
	plan, _ := ctx.Value(aggregatePlanContextKey{}).(*AggregatePlan)
	return plan
}

type aggregateMemberSkip func(Item, string) bool

// routingMembers returns the leaf members this plan can route. Pipeline plans
// keep the compiled leaves in Members; the Seats fallback covers callers that
// construct a seat tree manually.
func (p *AggregatePlan) routingMembers() []accounts.AggregationMember {
	if p == nil {
		return nil
	}
	if len(p.Members) > 0 {
		return p.Members
	}
	if len(p.Seats) == 0 {
		return nil
	}
	out := make([]accounts.AggregationMember, 0, len(p.Seats))
	for _, seat := range p.Seats {
		out = append(out, seatLeaves(seat)...)
	}
	return out
}

// matchMemberAt resolves the member this item serves at one fixed routing
// instant. skip is the per-request attempted-member set; it lets the loop try
// another model on the same account without retrying an already failed model.
func (p *AggregatePlan) matchMemberAt(item Item, now time.Time, skip aggregateMemberSkip) (accounts.AggregationMember, bool) {
	if p == nil {
		return accounts.AggregationMember{}, false
	}
	candidates := p.byProvider[aggregateMemberProvider(itemProvider(item))]
	region := NormalizeRegion(itemRegion(item))
	var wildcard *accounts.AggregationMember
	for _, member := range candidates {
		if member.AccountID != "" && member.AccountID != item.ID {
			continue
		}
		if member.Region != "" && NormalizeRegion(member.Region) != region {
			continue
		}
		if !itemHasModel(item, member.Model) {
			continue
		}
		// A model-scoped cooldown must not hide another member that the same
		// account can still serve. The pool applies the resolved member after
		// this lookup, so skipping here is the member-level failover boundary.
		if itemModelDown(item, RouteQuery{PublicModel: member.Model}, now) {
			continue
		}
		if skip != nil && skip(item, member.Model) {
			continue
		}
		// A deployment pinned to this exact account is more specific than a
		// legacy provider-wide member with the same model. It must supply the
		// plan's priority/weight for this account even when the wildcard member
		// sorts first.
		if member.AccountID == item.ID {
			return member, true
		}
		if wildcard == nil {
			copy := member
			wildcard = &copy
		}
	}
	if wildcard != nil {
		return *wildcard, true
	}
	return accounts.AggregationMember{}, false
}

func (p *AggregatePlan) matchMember(item Item) (accounts.AggregationMember, bool) {
	return p.matchMemberAt(item, time.Now(), nil)
}

// memberForModel returns the configured member for a concrete model already
// chosen for this account. It deliberately ignores live cooldown state so
// failure accounting can retain the member/priority that actually failed.
func (p *AggregatePlan) memberForModel(item Item, model string) (accounts.AggregationMember, bool) {
	if p == nil || strings.TrimSpace(model) == "" {
		return accounts.AggregationMember{}, false
	}
	want := CanonicalModelID(model)
	candidates := p.byProvider[aggregateMemberProvider(itemProvider(item))]
	region := NormalizeRegion(itemRegion(item))
	var wildcard *accounts.AggregationMember
	for _, member := range candidates {
		if member.AccountID != "" && member.AccountID != item.ID {
			continue
		}
		if member.Region != "" && NormalizeRegion(member.Region) != region {
			continue
		}
		if CanonicalModelID(member.Model) != want || !itemHasModel(item, member.Model) {
			continue
		}
		if member.AccountID == item.ID {
			return member, true
		}
		if wildcard == nil {
			copy := member
			wildcard = &copy
		}
	}
	if wildcard != nil {
		return *wildcard, true
	}
	return accounts.AggregationMember{}, false
}

// CanServeAccount reports whether this account can serve at least one member
// of the logical model. Sticky routing uses it because the public model is a
// virtual ID that is intentionally absent from every account catalog.
func (p *AggregatePlan) CanServeAccount(item Item) bool {
	_, ok := p.matchMember(item)
	return ok
}

func (p *AggregatePlan) CanServeAccountAt(item Item, now time.Time, skip aggregateMemberSkip) bool {
	_, ok := p.matchMemberAt(item, now, skip)
	return ok
}

// Priority returns the configured priority of the member this account serves.
func (p *AggregatePlan) Priority(item Item) (int, bool) {
	member, ok := p.matchMember(item)
	if !ok {
		return 0, false
	}
	return member.Priority, true
}

// PriorityForModel returns the configured priority of the concrete member
// that was selected before an upstream attempt failed.
func (p *AggregatePlan) PriorityForModel(item Item, model string) (int, bool) {
	member, ok := p.memberForModel(item, model)
	if !ok {
		return 0, false
	}
	return member.Priority, true
}

// PriorityTierCount counts distinct configured priority tiers. It is used to
// give each tier its own retry budget instead of spending the whole budget on
// sibling accounts of the first provider.
func (p *AggregatePlan) PriorityTierCount() int {
	if p == nil {
		return 1
	}
	seen := make(map[int]struct{}, len(p.Members))
	if len(p.Seats) > 0 {
		collectSeatPriorities(p.Seats, seen)
	} else {
		for _, member := range p.Members {
			seen[member.Priority] = struct{}{}
		}
	}
	if len(seen) == 0 {
		if len(p.Seats) > 0 {
			return len(p.Seats)
		}
		return 1
	}
	return len(seen)
}

// collectSeatPriorities mirrors noteTierFailure: a picked account is graded
// by the leaf member it matched, so a top-level group seat with several
// inner priorities has to count all of them.
func collectSeatPriorities(seats []accounts.RouteSeat, seen map[int]struct{}) {
	for _, seat := range seats {
		switch seat.Kind {
		case "member":
			seen[seat.Member.Priority] = struct{}{}
		case "group":
			if len(seat.GroupSeats) > 0 {
				collectSeatPriorities(seat.GroupSeats, seen)
			}
			for _, member := range seat.GroupMembers {
				seen[member.Priority] = struct{}{}
			}
		}
	}
}

func (p *AggregatePlan) resolver() func(Item) string {
	return p.resolverAt(time.Now(), nil)
}

func (p *AggregatePlan) resolverAt(now time.Time, skip aggregateMemberSkip) func(Item) string {
	if p == nil || len(p.routingMembers()) == 0 {
		return nil
	}
	return func(item Item) string {
		member, ok := p.matchMemberAt(item, now, skip)
		if !ok {
			return ""
		}
		return member.Model
	}
}

// priorityResolver exposes the matched member's configured priority so
// PickRoute can order candidates for a "priority" strategy. Lower is higher
// priority; unmatched items get a large value so they sort last.
func (p *AggregatePlan) priorityResolver() func(Item) int {
	return p.priorityResolverAt(time.Now(), nil)
}

func (p *AggregatePlan) priorityResolverAt(now time.Time, skip aggregateMemberSkip) func(Item) int {
	if p == nil || len(p.routingMembers()) == 0 {
		return nil
	}
	return func(item Item) int {
		member, ok := p.matchMemberAt(item, now, skip)
		if !ok {
			return 1 << 30
		}
		return member.Priority
	}
}

// weightResolver exposes the matched member's weight for fill-first and
// weighted-round-robin strategies. Falls back to 100 for unmatched items.
func (p *AggregatePlan) weightResolver() func(Item) int {
	return p.weightResolverAt(time.Now(), nil)
}

func (p *AggregatePlan) weightResolverAt(now time.Time, skip aggregateMemberSkip) func(Item) int {
	if p == nil || len(p.routingMembers()) == 0 {
		return nil
	}
	return func(item Item) int {
		member, ok := p.matchMemberAt(item, now, skip)
		if !ok {
			return 100
		}
		return member.Weight
	}
}
