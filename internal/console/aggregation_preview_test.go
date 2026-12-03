package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/control"
	"github.com/caigee-cmd/cli2api/internal/executor"
)

func TestHandleAggregationPreviewReturnsOneCurrentCandidate(t *testing.T) {
	const nestedDoc = `{"version":1,"steps":[{"id":"z","kind":"member","provider":"qoder","model":"nested-z"},{"id":"a","kind":"member","provider":"qoder","model":"nested-a"}]}`
	store := &aggregationPreviewStore{
		rows: map[string]accounts.Aggregation{
			"inner": {ID: "inner", Enabled: true, Strategy: accounts.AggregationPriority, Document: nestedDoc},
		},
	}
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "z-account", Provider: "qoder", Models: []string{"nested-z"}})
	pool.Upsert(executor.Item{ID: "a-account", Provider: "qoder", Models: []string{"nested-a"}})
	pool.Upsert(executor.Item{ID: "fallback-account", Provider: "workbuddy", Models: []string{"fallback"}})
	h := &Handler{
		Control:  &control.Services{Aggregations: control.NewAggregations(store)},
		Executor: &executor.ChatExecutor{Pool: pool},
		Pool:     pool,
	}
	body := `{"id":"outer","strategy":"priority","document":{"version":1,"steps":[{"id":"group","kind":"group","aggregation_id":"inner"},{"id":"fallback","kind":"member","provider":"workbuddy","model":"fallback"}]},"message":""}`
	req := httptest.NewRequest(http.MethodPost, "/api/aggregations/preview", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.HandleAggregationPreview(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var response struct {
		Path     string                               `json:"path"`
		Attempts []executor.AggregatePreviewCandidate `json:"attempts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Attempts) != 1 {
		t.Fatalf("attempts=%+v, want only one current candidate", response.Attempts)
	}
	got := response.Attempts[0]
	if got.Provider != "qoder" || got.Model != "nested-z" || got.Status != "candidate" {
		t.Fatalf("candidate=%+v, want first nested priority winner", got)
	}
	if strings.Contains(rec.Body.String(), "z-account") {
		t.Fatalf("preview must not expose account ID: %s", rec.Body.String())
	}
}

type aggregationPreviewStore struct {
	rows map[string]accounts.Aggregation
}

func (s *aggregationPreviewStore) InsertAggregation(_ context.Context, agg accounts.Aggregation) (accounts.Aggregation, error) {
	s.rows[agg.ID] = agg
	return agg, nil
}

func (s *aggregationPreviewStore) SaveAggregation(_ context.Context, agg accounts.Aggregation) (accounts.Aggregation, error) {
	s.rows[agg.ID] = agg
	return agg, nil
}

func (s *aggregationPreviewStore) ListAggregations(context.Context) ([]accounts.Aggregation, error) {
	rows := make([]accounts.Aggregation, 0, len(s.rows))
	for _, agg := range s.rows {
		rows = append(rows, agg)
	}
	return rows, nil
}

func (s *aggregationPreviewStore) GetAggregation(_ context.Context, id string) (accounts.Aggregation, error) {
	agg, ok := s.rows[id]
	if !ok {
		return accounts.Aggregation{}, accounts.ErrAggregationNotFound
	}
	return agg, nil
}

func (s *aggregationPreviewStore) DeleteAggregation(_ context.Context, id string) error {
	if _, ok := s.rows[id]; !ok {
		return accounts.ErrAggregationNotFound
	}
	delete(s.rows, id)
	return nil
}
