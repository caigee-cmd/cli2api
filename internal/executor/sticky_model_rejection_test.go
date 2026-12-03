package executor

import (
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestStickyModelRejectionEscapesToHealthyAccount(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stream bool
	}{
		{"chat", false},
		{"stream", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const model, alias = "model-a", "public-alias"
			const public = "qoder-cn/" + alias
			pool := NewPool(nil, nil)
			wire := &routeRegressionWire{}
			var reject atomic.Bool
			aliases := map[string]string{alias: model}
			wire.add(t, pool, Item{ID: "a", Provider: "qoder", Region: "cn", ModelAliases: aliases}, func(w http.ResponseWriter, hit routeRegressionHit) {
				if reject.Load() {
					w.Header().Set("X-Qoder-Error-Kind", accounts.KindModelNotAvailable)
					http.Error(w, `{"error":{"message":"model does not exist"}}`, http.StatusBadRequest)
					return
				}
				routeRegressionOK(w, hit)
			})
			wire.add(t, pool, Item{ID: "b", Provider: "qoder", Region: "cn", Models: []string{model}, ModelAliases: aliases}, nil)
			wire.add(t, pool, Item{ID: "0-out-of-region", Provider: "qoder", Region: "global", Models: []string{model}, ModelAliases: aliases}, nil)
			e := NewChatExecutor(pool, "")
			identity := auth.Identity{Kind: auth.KindKey, KeyID: "sticky-test", AllowedProviders: []string{"qoder:cn"}}

			routeRegressionSeedBinding(t, e, public, identity, "a")
			reject.Store(true)
			// A pin bypasses affinity, so this rejection does not update the old session.
			rejection := routeRegressionPrepare(t, e, PrepareInput{Request: translate.ChatRequest{Model: public}, Identity: identity, PreferAccount: "a"})
			if account, attempts, err := routeRegressionExecute(t, e, rejection); err != nil || account != "b" || attempts != 2 {
				t.Fatalf("rejection and fallback: account=%q attempts=%d err=%v", account, attempts, err)
			}
			item, _ := pool.ByID("a")
			if item.Models != nil || len(item.ProvenModels) != 0 || ItemCouldServeModel(item, alias) {
				t.Fatal("expected the explicit rejection of the last proven model on an unknown catalog")
			}

			follow := routeRegressionPrepare(t, e, PrepareInput{Request: translate.ChatRequest{Model: public, Stream: tc.stream}, Identity: identity})
			if account, attempts, err := routeRegressionExecute(t, e, follow); err != nil || account != "b" || attempts != 1 {
				t.Fatalf("old session: account=%q attempts=%d err=%v, want b in one attempt", account, attempts, err)
			}
			if account, ok := e.SessionAffinity.Get(follow.Route.SessionKey); !ok || account != "b" {
				t.Fatalf("session was not rebound: account=%q bound=%v", account, ok)
			}
			wire.require(t,
				routeRegressionDispatchTo("a", model, false), routeRegressionDispatchTo("a", model, false),
				routeRegressionDispatchTo("b", model, false), routeRegressionDispatchTo("b", model, tc.stream),
			)
		})
	}
}

func TestStickyModelRejectionBetweenScopeAndReserve(t *testing.T) {
	const model = "model-a"
	pool := NewPool(nil, nil)
	for _, item := range []Item{
		{ID: "a", Provider: "qoder", Region: "cn"},
		{ID: "b", Provider: "qoder", Region: "cn"},
		{ID: "0-other-region", Provider: "qoder", Region: "global"},
		{ID: "0-other-provider", Provider: "workbuddy", Region: "cn"},
	} {
		item.Models = []string{model}
		item.MaxInFlight = 1
		pool.Upsert(item)
	}
	e := NewChatExecutor(pool, "")
	e.SessionAffinity.Bind("old-session", "a")
	route := RouteInput{
		RouteModel: model, SessionKey: "old-session",
		ProviderFilter: "qoder", RegionFilter: "cn", AllowedProviders: []string{"qoder:cn"},
	}
	sticky := e.newRouteLoop(route, model, nil)
	route.Prefer = "a"
	explicit := e.newRouteLoop(route, model, nil)
	if sticky.routing.Source != routingSticky || sticky.working.PreferAccount != "a" || explicit.working.PreferAccount != "a" {
		t.Fatal("both routes must see the original model before the pool changes")
	}

	// Place the rejection deterministically between the two snapshots.
	pool.RemoveModel("a", model)
	if target, _, err := explicit.pickNextReserved(e); target.item.ID != "" || explicit.index != 0 {
		pool.Release(target.item.ID)
		t.Fatalf("explicit model pin changed: picked %q after %d attempts (err=%v)", target.item.ID, explicit.index, err)
	} else {
		var execErr *ExecutionError
		if !errors.As(err, &execErr) || execErr.Classified.Code != "model_not_available" {
			t.Fatalf("explicit model pin error=%v, want model_not_available", err)
		}
	}
	target, index, err := sticky.pickNextReserved(e)
	defer pool.Release(target.item.ID)
	if err != nil || target.item.ID != "b" || target.upstreamModel != model || index != 0 || sticky.index != 1 {
		t.Fatalf("soft recheck: account=%q model=%q index=%d attempts=%d err=%v, want b in one attempt", target.item.ID, target.upstreamModel, index, sticky.index, err)
	}
	if sticky.routing.Source != routingStickyEscape || target.item.InFlight != 1 {
		t.Fatalf("soft recheck: routing=%q in-flight=%d", sticky.routing.Source, target.item.InFlight)
	}
}

func TestStickyModelRejectionPrefersSoftThenHardScope(t *testing.T) {
	const model = "model-a"
	for _, tc := range []struct {
		name     string
		route    RouteInput
		healthy  Item
		others   []Item
		wantSoft bool
	}{
		{
			name:     "healthy-soft-scope-first",
			route:    RouteInput{RegionFilter: "cn", AllowedProviders: []string{"qoder:cn", "workbuddy:cn"}},
			healthy:  Item{ID: "b", Provider: "qoder", Region: "cn"},
			others:   []Item{{ID: "0-healthy-in-hard-scope", Provider: "workbuddy", Region: "cn"}},
			wantSoft: true,
		},
		{
			name:    "hard-provider",
			route:   RouteInput{ProviderFilter: "qoder", AllowedProviders: []string{"qoder", "workbuddy:cn"}},
			healthy: Item{ID: "b", Provider: "qoder", Region: "global"},
			others:  []Item{{ID: "0-outside-provider", Provider: "workbuddy", Region: "cn"}},
		},
		{
			name:    "hard-region-and-key",
			route:   RouteInput{RegionFilter: "cn", AllowedProviders: []string{"qoder:cn", "workbuddy"}},
			healthy: Item{ID: "b", Provider: "workbuddy", Region: "cn"},
			others: []Item{
				{ID: "0-outside-region", Provider: "workbuddy", Region: "global"},
				{ID: "0-outside-key", Provider: "trae", Region: "cn"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := NewPool(nil, nil)
			items := append([]Item{
				{ID: "a", Provider: "qoder", Region: "cn"},
				{ID: "a-cooling", Provider: "qoder", Region: "cn", DownUntil: time.Now().Add(time.Hour)},
				tc.healthy,
			}, tc.others...)
			for _, item := range items {
				item.Models = []string{model}
				pool.Upsert(item)
			}
			e := NewChatExecutor(pool, "")
			e.SessionAffinity.Bind("old-session", "a")
			route := tc.route
			route.RouteModel = model
			route.SessionKey = "old-session"
			loop := e.newRouteLoop(route, model, nil)
			if !loop.sticky || loop.working.PreferAccount != "a" {
				t.Fatal("expected to start with a narrower session preference")
			}
			softKey, hardKey := rotationKey(loop.working), rotationKey(loop.hard)
			pool.RemoveModel("a", model)

			target, index, err := loop.pickNextReserved(e)
			defer pool.Release(target.item.ID)
			if err != nil || target.item.ID != tc.healthy.ID || index != 0 || loop.index != 1 {
				t.Fatalf("fallback: target=%q index=%d attempts=%d err=%v, want b in one attempt", target.item.ID, index, loop.index, err)
			}
			if loop.sticky != tc.wantSoft || loop.routing.Source != routingStickyEscape {
				t.Fatalf("fallback: kept soft scope=%v, want %v; routing=%q", loop.sticky, tc.wantSoft, loop.routing.Source)
			}
			winningKey, unusedKey := hardKey, softKey
			if tc.wantSoft {
				winningKey, unusedKey = softKey, hardKey
			}
			if pool.lastPicked[unusedKey] != "" || pool.lastPicked[winningKey] != tc.healthy.ID || len(pool.lastPicked) != 1 {
				t.Fatalf("fallback must commit only the winning rotation: %v", pool.lastPicked)
			}
			for _, item := range pool.Items() {
				want := 0
				if item.ID == tc.healthy.ID {
					want = 1
				}
				if item.InFlight != want {
					t.Errorf("%s owns %d slots; want %d", item.ID, item.InFlight, want)
				}
			}
		})
	}
}

func TestStickyModelRejectionRechecksAliasEligibility(t *testing.T) {
	const model, alias = "model-a", "public-alias"
	pool := NewPool(nil, nil)
	for _, item := range []Item{
		{ID: "a", Provider: "qoder", Region: "cn", Models: []string{alias, model}, ModelAliases: map[string]string{alias: model}},
		{ID: "b", Provider: "workbuddy", Region: "cn", Models: []string{model}, ModelAliases: map[string]string{alias: model}},
		{ID: "0-raw-model", Provider: "workbuddy", Region: "cn", Models: []string{alias}},
	} {
		pool.Upsert(item)
	}
	e := NewChatExecutor(pool, "")
	e.SessionAffinity.Bind("old-session", "a")
	loop := e.newRouteLoop(RouteInput{
		RouteModel: alias, RegionFilter: "cn", SessionKey: "old-session", RequireModelAlias: true,
		AllowedProviders: []string{"qoder:cn", "workbuddy:cn"},
	}, alias, nil)
	if !loop.sticky || loop.working.PreferAccount != "a" {
		t.Fatal("expected initial alias preference")
	}
	// A still advertises the equally named raw model. Neither it nor the
	// equally named raw model on another provider can serve an alias-only key.
	pool.SetModelRouting("a", nil, nil, false)
	target, _, err := loop.pickNextReserved(e)
	defer pool.Release(target.item.ID)
	if err != nil || target.item.ID != "b" || target.upstreamModel != model || loop.index != 1 {
		t.Fatalf("alias fallback: target=%q model=%q attempts=%d err=%v, want b/%s in one attempt", target.item.ID, target.upstreamModel, loop.index, err, model)
	}
}
