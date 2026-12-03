package executor

import (
	"context"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// AggregatePreviewCandidate describes only the next candidate visible in the
// current pool snapshot. It intentionally omits the account ID and does not
// describe later attempts, API-key grants, request pins, or session affinity.
type AggregatePreviewCandidate struct {
	ID       string `json:"id"`
	Model    string `json:"model"`
	Provider string `json:"provider"`
	Region   string `json:"region,omitempty"`
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
}

// CompileAggregationPreview uses the same lazy pipeline compiler and intent
// classifier as request preparation. The classifier is invoked only for branch
// steps reached while compiling the selected path.
func (e ChatExecutor) CompileAggregationPreview(ctx context.Context, agg accounts.Aggregation, catalog map[string]accounts.Aggregation, text string) (*AggregatePlan, string, error) {
	classify := e.intentClassifier(ctx, text, RouteInput{})
	return CompileAggregatePreview(agg, catalog, text, classify)
}

// CompileAggregatePreview is the shared pure pipeline compilation step. The
// callback may classify a branch target, and is called lazily only for reached
// branches by CompilePipelineWithClassifier.
func CompileAggregatePreview(agg accounts.Aggregation, catalog map[string]accounts.Aggregation, text string, classify func(accounts.ClassifierTarget) string) (*AggregatePlan, string, error) {
	compiled, seats, path, err := accounts.CompilePipelineWithClassifier(agg, catalog, text, nil, classify)
	if err != nil {
		return nil, "", err
	}
	plan := NewAggregatePlan(compiled)
	plan.Seats = seats
	return plan, path, nil
}

// PreviewAggregate returns the same immediate candidate as production aggregate
// routing without reserving a slot or committing any rotation cursor. A cooling
// member may be returned as a skipped retry hint; no candidate is returned when
// the current pool has no route it can identify.
func (p *Pool) PreviewAggregate(plan *AggregatePlan, q RouteQuery) (AggregatePreviewCandidate, bool) {
	result := p.selectAggregate(plan, q, false)
	if result.Item.ID == "" || result.Member.Model == "" {
		return AggregatePreviewCandidate{}, false
	}
	attempt := AggregatePreviewCandidate{
		ID:       result.Member.Provider + "/" + result.Member.Model,
		Model:    result.Member.Model,
		Provider: result.Member.Provider,
		Region:   result.Member.Region,
		Status:   "candidate",
	}
	if !result.Available {
		attempt.Status = "skipped"
		attempt.Reason = "no ready account"
	}
	return attempt, true
}
