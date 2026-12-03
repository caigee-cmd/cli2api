package executor

import (
	"context"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// AggregatePlan is an immutable per-request snapshot of one logical model.
// Prepare resolves it before taking the Pool lock and passes it in RouteInput.
// Routing treats the snapshot as read-only for the duration of the request.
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
		byProvider:      indexAggregateMembers(agg.Members),
	}
	return plan
}

func indexAggregateMembers(members []accounts.AggregationMember) map[string][]accounts.AggregationMember {
	index := make(map[string][]accounts.AggregationMember, len(members))
	for _, member := range members {
		key := aggregateMemberProvider(member.Provider)
		index[key] = append(index[key], member)
	}
	return index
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

// matchMember is the single-model compatibility resolver. Request scheduling
// evaluates each concrete member independently; an account may serve more than
// one member and its first match need not be the one that is ready to dispatch.
func (p *AggregatePlan) matchMember(item Item) (accounts.AggregationMember, bool) {
	if p == nil {
		return accounts.AggregationMember{}, false
	}
	candidates := p.byProvider[aggregateMemberProvider(itemProvider(item))]
	region := NormalizeRegion(itemRegion(item))
	var wildcard *accounts.AggregationMember
	for _, member := range candidates {
		if !aggregateMemberInScope(item.ID, region, member) || !itemHasModel(item, member.Model) {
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

func aggregateMemberInScope(accountID, region string, member accounts.AggregationMember) bool {
	return routeModel(member.Model) != "" && (member.AccountID == "" || member.AccountID == accountID) &&
		(member.Region == "" || NormalizeRegion(member.Region) == region)
}

// CanServeAccount reports whether this account can serve at least one member
// of the logical model. Sticky routing uses it because the public model is a
// virtual ID that is intentionally absent from every account catalog.
func (p *AggregatePlan) CanServeAccount(item Item) bool {
	if p == nil {
		return false
	}
	if len(p.Seats) > 0 {
		return seatsCanServeAccount(p.Seats, item)
	}
	region := itemRegion(item)
	for _, member := range p.byProvider[itemProvider(item)] {
		if aggregateMemberInScope(item.ID, region, member) && itemCouldServeModel(item, member.Model) {
			return true
		}
	}
	return false
}

// resolver maps one account to its historical default member for consumers
// that need a single model. It is not used to resolve a reserved target.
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
