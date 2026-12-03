package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/control"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type syntheticNamedGroupFixture struct {
	control.AggregationStore
	groups []accounts.Aggregation
}

func (f syntheticNamedGroupFixture) ListAggregations(context.Context) ([]accounts.Aggregation, error) {
	return f.groups, nil
}

func syntheticGroupApp(groups []accounts.Aggregation, cross bool, items ...executor.Item) *App {
	pool := executor.NewPool(nil, nil)
	for _, item := range items {
		pool.Upsert(item)
	}
	a := &App{
		Pool: pool, Executor: executor.NewChatExecutor(pool, ""),
		Control: &control.Services{Aggregations: control.NewAggregations(syntheticNamedGroupFixture{groups: groups})},
	}
	a.CrossProviderModelPool.Store(cross)
	return a
}

func syntheticListedIDs(t *testing.T, a *App, identity auth.Identity, rows []map[string]any) []string {
	t.Helper()
	h := a.newGateway()
	h.Models = func(bool, string) ([]map[string]any, error) { return rows, nil }
	h.DecorateModels = nil
	req := httptest.NewRequest("GET", "/v1/models", nil).WithContext(auth.WithIdentity(t.Context(), identity))
	rec := httptest.NewRecorder()
	h.HandleModels(rec, req)
	var response struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if rec.Code != 200 {
		t.Fatalf("list: HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode model list: %v", err)
	}
	var ids []string
	for _, x := range response.Data {
		ids = append(ids, x.ID)
	}
	return ids
}

func syntheticPrepare(t *testing.T, a *App, identity auth.Identity, model string) (executor.PreparedRequest, error) {
	t.Helper()
	return a.Executor.Prepare(executor.PrepareInput{
		Context: t.Context(), Request: translate.ChatRequest{Model: model}, Identity: identity,
		CrossProviderPool: a.CrossProviderModelPool.Load(), ModelAggregation: identity.ModelAggregation, Aggregations: a.Control.Aggregations,
	})
}

func TestAggregationModelCatalogDoesNotReadvertiseShadowedAlias(t *testing.T) {
	group := accounts.Aggregation{ID: "logical", Enabled: true, Members: []accounts.AggregationMember{{Provider: "workbuddy", Model: "hidden-member"}}}
	a := syntheticGroupApp([]accounts.Aggregation{group}, true, executor.Item{
		ID: "allowed", Provider: "qoder", Runtime: "in_process", Models: []string{"real"},
		ModelAliases: map[string]string{"logical": "real", "independent": "real"},
	})
	identity := auth.Identity{AllowedProviders: []string{"qoder"}, ModelAggregation: true}
	ids := syntheticListedIDs(t, a, identity, []map[string]any{{"id": "real", "provider": "qoder"}})
	_, err := syntheticPrepare(t, a, identity, "logical")
	var prep *executor.PrepareError
	if !errors.As(err, &prep) || prep.Code != "model_not_available" {
		t.Fatalf("unexpected prepare: %v", err)
	}
	if !slices.Equal(ids, []string{"independent"}) {
		t.Fatalf("listed uncallable same-name alias %v; prepare gives %s", ids, prep.Code)
	}
}

func TestAggregationModelCatalogKeepsNamespacedEnabledMember(t *testing.T) {
	member := accounts.AggregationMember{Provider: "command", Model: "alpha/shared"}
	a := syntheticGroupApp([]accounts.Aggregation{{ID: "logical", Enabled: true, Members: []accounts.AggregationMember{member}}}, true, executor.Item{ID: "allowed", Provider: "command", Runtime: "in_process", Models: []string{"alpha/shared"}, ModelsRestricted: true, EnabledModels: []string{"alpha/shared"}})
	identity := auth.Identity{AllowedProviders: []string{"command"}}
	prepared, err := syntheticPrepare(t, a, identity, "logical")
	if err != nil || !a.Pool.HasAggregateRoute(prepared.Route.AggregatePlan, executor.RouteQuery{AllowedProviders: identity.AllowedProviders}) {
		t.Fatalf("expected usable route: %v", err)
	}
	ids := syntheticListedIDs(t, a, identity, []map[string]any{{"id": "alpha/shared", "provider": "command"}})
	if !slices.Contains(ids, "logical") {
		t.Fatalf("usable named group missing with full-ID allowlist: %v", ids)
	}
}

func TestAggregationModelCatalogDoesNotBorrowUnallowedMergedRegion(t *testing.T) {
	member := accounts.AggregationMember{Provider: "workbuddy", Region: "cn", Model: "shared"}
	a := syntheticGroupApp([]accounts.Aggregation{{ID: "logical", Enabled: true, Members: []accounts.AggregationMember{member}}}, true,
		executor.Item{ID: "cn", Provider: "workbuddy", Region: "cn", Runtime: "in_process", Models: []string{"shared"}},
		executor.Item{ID: "global", Provider: "workbuddy", Region: "global", Runtime: "in_process", Models: []string{"shared"}})
	rows := []map[string]any{{"id": "shared", "provider": "workbuddy", "regions": []string{"cn", "global"}}}
	for _, aggregationKey := range []bool{false, true} {
		for _, region := range []string{"cn", "global"} {
			identity := auth.Identity{AllowedProviders: []string{"workbuddy:" + region}, ModelAggregation: aggregationKey}
			want := region == "cn"
			prepared, err := syntheticPrepare(t, a, identity, "logical")
			if err != nil || a.Pool.HasAggregateRoute(prepared.Route.AggregatePlan, executor.RouteQuery{AllowedProviders: identity.AllowedProviders}) != want {
				t.Fatalf("key=%+v: expected route=%v, prepare err=%v", identity, want, err)
			}
			ids := syntheticListedIDs(t, a, identity, rows)
			if slices.Contains(ids, "logical") != want {
				t.Fatalf("key=%+v: listed %v, want logical=%v", identity, ids, want)
			}
		}
	}
}

func TestAggregationModelCatalogPrefixesForeignNamespaceWithGlobalPoolOff(t *testing.T) {
	a := syntheticGroupApp(nil, false, executor.Item{ID: "command", Provider: "command", Runtime: "in_process", Models: []string{"alpha/shared"}})
	identity := auth.Identity{AllowedProviders: []string{"command"}}
	ids := syntheticListedIDs(t, a, identity, []map[string]any{{"id": "alpha/shared", "provider": "command"}})
	if !slices.Equal(ids, []string{"command/alpha/shared"}) {
		t.Fatalf("want provider-prefixed full name, got %v", ids)
	}
	if _, err := syntheticPrepare(t, a, identity, ids[0]); err != nil {
		t.Fatalf("global pool off advertised rejected ID %q: %v", ids[0], err)
	}
}

func TestAggregationModelCatalogDoesNotBorrowDifferentAccountForPin(t *testing.T) {
	member := accounts.AggregationMember{Provider: "workbuddy", AccountID: "cn-only", Model: "shared"}
	a := syntheticGroupApp([]accounts.Aggregation{{ID: "logical", Enabled: true, Members: []accounts.AggregationMember{member}}}, true,
		executor.Item{ID: "cn-only", Provider: "workbuddy", Region: "cn", Runtime: "in_process", Models: []string{"shared"}},
		executor.Item{ID: "global", Provider: "workbuddy", Region: "global", Runtime: "in_process", Models: []string{"shared"}})
	identity := auth.Identity{AllowedProviders: []string{"workbuddy:global"}, ModelAggregation: true}
	prepared, err := syntheticPrepare(t, a, identity, "logical")
	if err != nil || a.Pool.HasAggregateRoute(prepared.Route.AggregatePlan, executor.RouteQuery{AllowedProviders: identity.AllowedProviders}) {
		t.Fatalf("expected no granted pinned route: %v", err)
	}
	ids := syntheticListedIDs(t, a, identity, []map[string]any{{"id": "shared", "provider": "workbuddy", "regions": []string{"global"}}})
	if slices.Contains(ids, "logical") {
		t.Fatalf("even a global-only row advertises a group pinned to an ungranted cn account: %v", ids)
	}
}

func TestAggregationModelCatalogListsValidMemberAliasForAggregationKey(t *testing.T) {
	const childID = "team/child"
	member := accounts.AggregationMember{Provider: "workbuddy", Region: "cn", Model: "member-alias"}
	a := syntheticGroupApp([]accounts.Aggregation{
		{ID: "team/root", Enabled: true, Document: `{"steps":[{"kind":"group","aggregation_id":"team/child"}]}`},
		{ID: childID, Enabled: true, Members: []accounts.AggregationMember{member}},
	}, true, executor.Item{ID: "cn", Provider: "workbuddy", Region: "cn", Runtime: "in_process", Models: []string{"real"}, ModelAliases: map[string]string{"member-alias": "real"}})
	identity := auth.Identity{AllowedProviders: []string{"workbuddy:cn"}, ModelAggregation: true}
	prepared, err := syntheticPrepare(t, a, identity, "team/root")
	if err != nil || !a.Pool.HasAggregateRoute(prepared.Route.AggregatePlan, executor.RouteQuery{AllowedProviders: identity.AllowedProviders}) {
		t.Fatalf("expected available nested member alias: %v", err)
	}
	ids := syntheticListedIDs(t, a, identity, []map[string]any{{"id": "real", "provider": "workbuddy", "regions": []string{"cn"}}})
	if !slices.Contains(ids, "team/root") {
		t.Fatalf("routable named group based on a member alias is not advertised: %v", ids)
	}
}
