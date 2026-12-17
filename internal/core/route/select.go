package route

import (
	"fmt"
	"strings"
)

// Candidate is a routable account snapshot (mirrors executor pool item fields
// needed for selection without importing executor).
type Candidate struct {
	ID          string
	Provider    string
	Region      string
	Ready       bool
	InFlight    int
	MaxInFlight int
	DownUntilOK bool // true when not cooled down
	HasModel    bool
	Priority    int
}

// Query is a route selection query.
type Query struct {
	Provider string
	Region   string
	Model    string
	Prefer   string
}

// Select picks the best ready candidate. Behavior intentionally mirrors the
// legacy priority+ready filter; full Pool migration continues through W10.
func Select(q Query, items []Candidate) (Candidate, error) {
	var best Candidate
	found := false
	for _, it := range items {
		if q.Prefer != "" && it.ID == q.Prefer && it.Ready && it.DownUntilOK && it.HasModel {
			return it, nil
		}
		if !it.Ready || !it.DownUntilOK || !it.HasModel {
			continue
		}
		if q.Provider != "" && !strings.EqualFold(it.Provider, q.Provider) {
			continue
		}
		if q.Region != "" && !strings.EqualFold(it.Region, q.Region) {
			continue
		}
		if it.MaxInFlight > 0 && it.InFlight >= it.MaxInFlight {
			continue
		}
		if !found || it.Priority > best.Priority || (it.Priority == best.Priority && it.InFlight < best.InFlight) {
			best = it
			found = true
		}
	}
	if !found {
		return Candidate{}, fmt.Errorf("no routable account for provider=%s model=%s", q.Provider, q.Model)
	}
	return best, nil
}
