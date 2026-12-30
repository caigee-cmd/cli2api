package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/control"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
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

func TestGatewayAggregationUsesPinnedRegionCapabilities(t *testing.T) {
	pool := executor.NewPool(nil, nil)
	for region, limit := range map[string]int{"cn": 4096, "global": 8192} {
		pool.Upsert(executor.Item{ID: region, Provider: "workbuddy", Region: region})
		pool.MergeCatalog(region, []providers.ModelInfo{{
			PublicModel: "same-model", Capabilities: providers.ModelCapabilities{MaxOutput: limit},
		}}, "", "")
	}
	app := &App{Pool: pool, Control: &control.Services{Aggregations: control.NewAggregations(aggregationKeyStore{list: []accounts.Aggregation{
		{ID: "pinned", Name: "Pinned", Enabled: true, Members: []accounts.AggregationMember{{Provider: "workbuddy", Region: "global", Model: "same-model"}}},
		{ID: "any-region", Name: "Any region", Enabled: true, Members: []accounts.AggregationMember{{Provider: "workbuddy", Model: "same-model"}}},
	}})}}
	app.CrossProviderModelPool.Store(true)
	handler := app.newGateway()

	for _, test := range []struct {
		name     string
		identity auth.Identity
	}{
		{name: "shared pool", identity: auth.ConsoleIdentity()},
		{name: "aggregation key", identity: auth.Identity{Kind: auth.KindKey, ModelAggregation: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
			req = req.WithContext(auth.WithIdentity(req.Context(), test.identity))
			response := httptest.NewRecorder()
			handler.HandleModels(response, req)
			if response.Code != http.StatusOK {
				t.Fatalf("catalog returned status %d: %s", response.Code, response.Body.String())
			}
			var body struct {
				Data []struct {
					ID        string `json:"id"`
					MaxOutput int    `json:"max_output_tokens"`
				} `json:"data"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if len(body.Data) != 2 || body.Data[0].ID != "any-region" || body.Data[0].MaxOutput != 4096 ||
				body.Data[1].ID != "pinned" || body.Data[1].MaxOutput != 8192 {
				t.Fatalf("unexpected aggregation models: %+v", body.Data)
			}
		})
	}
}
