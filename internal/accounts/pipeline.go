package accounts

import "strings"

const (
	PipelineVersion  = 1
	MaxPipelineDepth = 3
)

// RouteSeat is one routing unit. A member seat is one concrete model. A group
// seat is another aggregation that keeps its own strategy.
type RouteSeat struct {
	ID            string
	Kind          string
	Priority      int
	Weight        int
	Member        AggregationMember
	GroupID       string
	GroupStrategy AggregationStrategy
	GroupMembers  []AggregationMember
	GroupSeats    []RouteSeat
}

// ClassifierTarget is a concrete model that names the path for one branch.
type ClassifierTarget struct {
	Provider string
	Region   string
	Model    string
}

func (t ClassifierTarget) Key() string {
	return strings.ToLower(strings.TrimSpace(t.Provider)) + "|" + strings.ToLower(strings.TrimSpace(t.Region)) + "|" + strings.TrimSpace(t.Model)
}
