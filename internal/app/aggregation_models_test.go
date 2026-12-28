package app

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/control"
)

type aggregationKeyStore struct {
	list []accounts.Aggregation
}

func (s aggregationKeyStore) InsertAggregation(context.Context, accounts.Aggregation) (accounts.Aggregation, error) {
	return accounts.Aggregation{}, errors.New("not implemented")
}

func (s aggregationKeyStore) SaveAggregation(context.Context, accounts.Aggregation) (accounts.Aggregation, error) {
	return accounts.Aggregation{}, errors.New("not implemented")
}

func (s aggregationKeyStore) ListAggregations(context.Context) ([]accounts.Aggregation, error) {
	return s.list, nil
}

func (s aggregationKeyStore) GetAggregation(context.Context, string) (accounts.Aggregation, error) {
	return accounts.Aggregation{}, accounts.ErrAggregationNotFound
}

func (s aggregationKeyStore) DeleteAggregation(context.Context, string) error {
	return errors.New("not implemented")
}

func TestAggregationKeyModelsComesFromConfiguredGroups(t *testing.T) {
	app := &App{Control: &control.Services{Aggregations: control.NewAggregations(aggregationKeyStore{list: []accounts.Aggregation{
		{
			ID: "logical-a", Name: "Logical A", Enabled: true,
			Members: []accounts.AggregationMember{{Provider: "qoder", Model: "real-a"}},
		},
		{
			ID: "logical-b", Name: "Logical B", Enabled: true,
			Members: []accounts.AggregationMember{{Provider: "trae", Model: "real-b"}},
		},
	}})}}
	req := httptest.NewRequest("GET", "/v1/models", nil)
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.Identity{Kind: auth.KindKey, ModelAggregation: true}))

	got := app.aggregationKeyModels(req.Context(), req, []map[string]any{{
		"id": "real-a", "provider": "qoder", "object": "model",
	}})
	if len(got) != 2 || got[0]["id"] != "logical-a" || got[1]["id"] != "logical-b" {
		t.Fatalf("aggregation key models = %#v, want both configured groups", got)
	}
	for _, model := range got {
		if model["provider"] != "aggregation" {
			t.Fatalf("real provider row leaked: %#v", model)
		}
	}
}
