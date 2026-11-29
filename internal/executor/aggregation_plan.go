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

// aggregateMemberProvider gives the same provider family for stored legacy
// members and newly compiled pipeline seats. An empty provider stays empty;
// NormalizeProviderFamily would otherwise default it to qoder.
func aggregateMemberProvider(provider string) string {
	raw := strings.ToLower(strings.TrimSpace(provider))
	if raw == "" {
		return ""
	}
	return NormalizeProviderFamily(raw)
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

// resolver returns a pure function that maps an Item to the concrete real
// model it should serve for this plan. The function:
//   - reads only the immutable plan snapshot and the passed-in Item;
//   - never calls Pool methods, the facade, DB, network, or channels;
//   - is O(candidates for provider), typically O(1), with no allocation.
//
// It is safe to invoke while Pool.mu is held. If a member's region filter is
// set, only items in that region are considered; an empty region matches any.
// matchMember returns the member this item resolves to. Shared by resolver,
// priorityResolver and weightResolver so all three agree on the same member.
func (p *AggregatePlan) matchMember(item Item) (accounts.AggregationMember, bool) {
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
		// A model-scoped cooldown applies to exactly one model on this account.
		// Another member of the same logical model may still be healthy, so a
		// cooled high-priority member must not hide it until the whole account's
		// cooldown expires.
		if p.memberCooling(item, member.Model) {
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

// CandidateCount counts the concrete (account, member model) deployments this
// plan can attempt. LenRoute counts accounts, which understates a plan that puts
// several members on one account; using it to cap attempts would silently turn
// allow_fallbacks into a single attempt for such plans.
func (p *AggregatePlan) CandidateCount(items []Item) int {
	if p == nil {
		return 0
	}
	seen := map[string]struct{}{}
	for _, item := range items {
		provider := aggregateMemberProvider(itemProvider(item))
		region := NormalizeRegion(itemRegion(item))
		for _, member := range p.byProvider[provider] {
			if member.AccountID != "" && member.AccountID != item.ID {
				continue
			}
			if member.Region != "" && NormalizeRegion(member.Region) != region {
				continue
			}
			if !itemHasModel(item, member.Model) {
				continue
			}
			key := item.ID + "|" + accounts.CanonicalModelID(member.Model)
			seen[key] = struct{}{}
		}
	}
	return len(seen)
}

// memberCooling reports whether this account has a model-scoped cooldown for
// the member's concrete model. It reads only the Item snapshot passed to the
// resolver, so it is safe under Pool.mu. Account-wide cooldowns are handled by
// routeBaseMatches and are deliberately not duplicated here.
func (p *AggregatePlan) memberCooling(item Item, model string) bool {
	key := routeModel(AccountModelID(item, model))
	if key == "" || len(item.ModelDownUntil) == 0 {
		return false
	}
	until, ok := item.ModelDownUntil[key]
	return ok && time.Now().Before(until)
}

// CanServeAccount reports whether this account can serve at least one member
// of the logical model. Sticky routing uses it because the public model is a
// virtual ID that is intentionally absent from every account catalog.
func (p *AggregatePlan) CanServeAccount(item Item) bool {
	_, ok := p.matchMember(item)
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

// collectSeatPriorities mirrors the priority resolver: noteTierFailure grades
// a picked account by the leaf member it matched, so a top-level group seat
// with several inner priorities has to count all of them instead of one.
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
	if p == nil || len(p.Members) == 0 {
		return nil
	}
	return func(item Item) string {
		member, ok := p.matchMember(item)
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
	if p == nil || len(p.Members) == 0 {
		return nil
	}
	return func(item Item) int {
		member, ok := p.matchMember(item)
		if !ok {
			return 1 << 30
		}
		return member.Priority
	}
}

// weightResolver exposes the matched member's weight for fill-first and
// weighted-round-robin strategies. Falls back to 100 for unmatched items.
func (p *AggregatePlan) weightResolver() func(Item) int {
	if p == nil || len(p.Members) == 0 {
		return nil
	}
	return func(item Item) int {
		member, ok := p.matchMember(item)
		if !ok {
			return 100
		}
		return member.Weight
	}
}
