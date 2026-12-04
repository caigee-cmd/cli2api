package executor

import (
	"sort"
	"strconv"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// aggregateNode is the query tree evaluated against one pool state. A flat
// node evaluates concrete members; an outer node orders seats, with each
// group seat retaining its own child strategy.
type aggregateNode struct {
	strategy accounts.AggregationStrategy
	members  map[string][]accounts.AggregationMember
	pins     map[string][]accounts.AggregationMember
	seats    []aggregateSeat
}

type aggregateSeat struct {
	seat accounts.RouteSeat
	key  string
	node *aggregateNode
}

func buildAggregateNode(plan *AggregatePlan) *aggregateNode {
	return newAggregateNode(plan.Strategy, plan.byProvider, plan.Members, plan.Seats)
}

func newAggregateNode(strategy accounts.AggregationStrategy, byProvider map[string][]accounts.AggregationMember, members []accounts.AggregationMember, seats []accounts.RouteSeat) *aggregateNode {
	node := &aggregateNode{strategy: accounts.NormalizeAggregationStrategy(string(strategy))}
	if len(seats) == 0 {
		if byProvider == nil {
			byProvider = indexAggregateMembers(members)
		}
		node.members = byProvider
		for _, member := range members {
			node.addPin(member)
		}
		return node
	}

	ordered := append([]accounts.RouteSeat(nil), seats...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Priority != ordered[j].Priority {
			return ordered[i].Priority < ordered[j].Priority
		}
		return node.strategy == accounts.AggregationPriority && ordered[i].ID < ordered[j].ID
	})
	for _, seat := range ordered {
		if seat.Kind == "member" {
			node.addPin(seat.Member)
		}
	}

	// User-authored seat IDs are not guaranteed unique. Use the configured
	// target and stable occurrence of identical seats, not just their IDs.
	duplicates := make(map[string]int, len(ordered))
	for _, seat := range ordered {
		base := seatRotationKey(seat)
		occurrence := duplicates[base]
		duplicates[base]++
		key := base + "#" + strconv.Itoa(occurrence)
		var child *aggregateNode
		switch seat.Kind {
		case "member":
			strategy := accounts.AggregationPriority
			switch node.strategy {
			case accounts.AggregationFEFOStrategy, accounts.AggregationLeastQuotaFirst, accounts.AggregationMostQuotaFirst:
				// Direct seats have no child policy of their own. Rank their
				// eligible accounts before comparing against other seats.
				strategy = node.strategy
			}
			child = newAggregateNode(strategy, nil, []accounts.AggregationMember{seat.Member}, nil)
			child.pins = node.pins
		case "group":
			child = newAggregateNode(seat.GroupStrategy, nil, seat.GroupMembers, seat.GroupSeats)
		default:
			continue
		}
		node.seats = append(node.seats, aggregateSeat{seat: seat, key: key, node: child})
	}
	return node
}

func (n *aggregateNode) addPin(member accounts.AggregationMember) {
	if member.AccountID == "" {
		return
	}
	if n.pins == nil {
		n.pins = make(map[string][]accounts.AggregationMember)
	}
	n.pins[member.AccountID] = append(n.pins[member.AccountID], member)
}

func seatRotationKey(seat accounts.RouteSeat) string {
	if seat.Kind == "member" {
		member := seat.Member
		return strings.Join([]string{
			"member", seat.ID, member.AccountID, aggregateMemberProvider(member.Provider),
			member.Region, member.Model, strconv.Itoa(seat.Priority), strconv.Itoa(member.Priority),
		}, "\x00")
	}
	return strings.Join([]string{seat.Kind, seat.ID, seat.GroupID, strconv.Itoa(seat.Priority)}, "\x00")
}

func seatsCanServeAccount(seats []accounts.RouteSeat, item Item) bool {
	return walkAggregateSeats(seats, func(member accounts.AggregationMember) bool {
		return aggregateMemberProvider(member.Provider) == itemProvider(item) &&
			aggregateMemberInScope(item.ID, itemRegion(item), member) && itemCouldServeModel(item, member.Model)
	})
}

// walkAggregateSeats visits concrete leaves in configuration order and stops
// when visit returns true. GroupSeats is authoritative for nested groups.
func walkAggregateSeats(seats []accounts.RouteSeat, visit func(accounts.AggregationMember) bool) bool {
	for _, seat := range seats {
		switch seat.Kind {
		case "member":
			if visit(seat.Member) {
				return true
			}
		case "group":
			if len(seat.GroupSeats) > 0 {
				if walkAggregateSeats(seat.GroupSeats, visit) {
					return true
				}
				continue
			}
			for _, member := range seat.GroupMembers {
				if visit(member) {
					return true
				}
			}
		}
	}
	return false
}

// PreviewAttempt is one concrete model in the order configured for a route.
type PreviewAttempt struct {
	ID       string `json:"id"`
	Model    string `json:"model"`
	Provider string `json:"provider"`
	Region   string `json:"region,omitempty"`
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
}

// ExplainSeats lists leaf members in seat order and marks leaves that have no
// ready account. Preview never reserves a slot or advances a rotation cursor.
func ExplainSeats(pool *Pool, plan *AggregatePlan) []PreviewAttempt {
	if plan == nil {
		return nil
	}
	var out []PreviewAttempt
	if len(plan.Seats) == 0 {
		for _, member := range plan.Members {
			out = append(out, attemptFor(pool, plan, member))
		}
		return out
	}
	walkAggregateSeats(plan.Seats, func(member accounts.AggregationMember) bool {
		out = append(out, attemptFor(pool, plan, member))
		return false
	})
	return out
}

func attemptFor(pool *Pool, plan *AggregatePlan, member accounts.AggregationMember) PreviewAttempt {
	attempt := PreviewAttempt{
		ID: member.Provider + "/" + member.Model, Model: member.Model, Provider: member.Provider, Region: member.Region, Status: "waiting",
	}
	if pool == nil {
		return attempt
	}
	one := NewAggregatePlan(accounts.Aggregation{ID: plan.ID, Strategy: accounts.AggregationPriority, Members: []accounts.AggregationMember{member}})
	if selected := pool.selectAggregate(one, RouteQuery{PublicModel: plan.ID}, false); !selected.Available {
		attempt.Status = "skipped"
		attempt.Reason = "no ready account"
	}
	return attempt
}
