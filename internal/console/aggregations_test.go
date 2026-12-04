package console

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/control"
)

func TestHandleAggregationByIDPreservesEncodedBoundarySlashes(t *testing.T) {
	const id = "/legacy/review/"
	// Simulate a pre-existing row. The current schema has no ID CHECK constraint,
	// even though current create validation rejects empty path segments.
	store := &aggregationPreviewStore{rows: map[string]accounts.Aggregation{id: {ID: id, Name: "legacy"}}}
	h := &Handler{Control: &control.Services{Aggregations: control.NewAggregations(store)}}
	encodedPath := "/api/aggregations/%2Flegacy%2Freview%2F"

	get := httptest.NewRecorder()
	h.HandleAggregationByID(get, httptest.NewRequest(http.MethodGet, encodedPath, nil))
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), id) {
		t.Fatalf("GET status=%d body=%s", get.Code, get.Body.String())
	}

	patch := httptest.NewRecorder()
	h.HandleAggregationByID(patch, httptest.NewRequest(http.MethodPatch, encodedPath, strings.NewReader("{\"name\":\"patched\"}")))
	if patch.Code != http.StatusOK {
		t.Fatalf("PATCH status=%d body=%s", patch.Code, patch.Body.String())
	}
	if got := store.rows[id].Name; got != "patched" {
		t.Fatalf("updated aggregation name=%q, want patched", got)
	}

	del := httptest.NewRecorder()
	h.HandleAggregationByID(del, httptest.NewRequest(http.MethodDelete, encodedPath, nil))
	if del.Code != http.StatusNoContent {
		t.Fatalf("DELETE status=%d body=%s", del.Code, del.Body.String())
	}
	if _, ok := store.rows[id]; ok {
		t.Fatal("encoded boundary-slash ID was not deleted")
	}
}

func TestHandleAggregationByIDKeepsUnencodedTrailingSlashConvenience(t *testing.T) {
	const id = "team/review"
	store := &aggregationPreviewStore{rows: map[string]accounts.Aggregation{id: {ID: id, Name: "legacy"}}}
	h := &Handler{Control: &control.Services{Aggregations: control.NewAggregations(store)}}
	rec := httptest.NewRecorder()
	h.HandleAggregationByID(rec, httptest.NewRequest(http.MethodGet, "/api/aggregations/team/review/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), id) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}
