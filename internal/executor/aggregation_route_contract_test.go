package executor

import (
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestPreparedAggregateStreamRespectsExplicitNoFailover(t *testing.T) {
	for _, tc := range []struct {
		name, event, payload string
		retryAfter           time.Duration
	}{
		{"worker-event", "error", `{"error":{"status":429,"message":"busy","code":"limited","failover":false}}`, time.Minute},
		{"nested-envelope", "", `{"statusCode":429,"retry_after":95,"failover":false,"body":{"error":{"message":"busy","code":"limited"}}}`, 95 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var wire routeRegressionWire
			pool := NewPool(nil, nil)
			wire.add(t, pool, Item{ID: "primary", Provider: "qoder", Region: "cn", Models: []string{"primary-model"}}, func(w http.ResponseWriter, _ routeRegressionHit) {
				w.Header().Set("Content-Type", "text/event-stream")
				nl := string(rune(10))
				_, _ = io.WriteString(w, ": warming up"+nl+nl+"data:"+nl+nl)
				if tc.event != "" {
					_, _ = io.WriteString(w, "event: "+tc.event+nl)
				}
				_, _ = io.WriteString(w, "data: "+tc.payload+nl+nl)
			})
			wire.add(t, pool, Item{ID: "backup", Provider: "workbuddy", Region: "cn", Models: []string{"backup-model"}}, nil)
			ex := NewChatExecutor(pool, "")
			resolver := &aggResolverStub{agg: accounts.Aggregation{ID: "no-switch", Enabled: true, Strategy: accounts.AggregationPriority, AllowFallbacks: true, MaxAttempts: 2, Members: []accounts.AggregationMember{
				{Provider: "qoder", Region: "cn", Model: "primary-model", Priority: 0},
				{Provider: "workbuddy", Region: "cn", Model: "backup-model", Priority: 1},
			}}}
			p := routeRegressionPrepare(t, ex, PrepareInput{Request: translate.ChatRequest{Model: "no-switch", Stream: true}, Aggregations: resolver})
			_, attempts, err := routeRegressionExecute(t, ex, p)
			got := ClassifyError(err)
			if err == nil || attempts != 1 || got.Status != 429 || got.Code != "limited" || got.Failover || got.RetryAfter != tc.retryAfter {
				t.Fatalf("attempts=%d failure=%+v err=%v", attempts, got, err)
			}
			wire.require(t, routeRegressionDispatchTo("primary", "primary-model", true))
			for _, id := range []string{"primary", "backup"} {
				if item, _ := pool.ByID(id); item.InFlight != 0 {
					t.Errorf("slot leaked for %s: %d", id, item.InFlight)
				}
			}
		})
	}
}

func TestPreparedAggregationKeyDoesNotRouteAliasToSameNamedRawModel(t *testing.T) {
	var wire routeRegressionWire
	pool := NewPool(nil, nil)
	wire.add(t, pool, Item{ID: "a-raw", Provider: "qoder", Region: "cn", Models: []string{"friendly"}}, nil)
	wire.add(t, pool, Item{ID: "b-global-alias", Provider: "qoder", Region: "global", Models: []string{"real"}, ModelAliases: map[string]string{"friendly": "real"}}, nil)
	wire.add(t, pool, Item{ID: "z-granted-alias", Provider: "qoder", Region: "cn", Models: []string{"real"}, ModelAliases: map[string]string{"friendly": "real"}}, nil)
	ex := NewChatExecutor(pool, "")
	identity := auth.KeyIdentity(accounts.APIKey{ID: "agg-key", Enabled: true, ModelAggregation: true, Providers: []string{"qoder:cn"}})
	p := routeRegressionPrepare(t, ex, PrepareInput{Request: translate.ChatRequest{Model: "friendly"}, Identity: identity, ModelAggregation: true, PreferAccount: "a-raw"})
	if _, attempts, err := routeRegressionExecute(t, ex, p); err != nil || attempts != 1 {
		t.Fatalf("attempts=%d err=%v", attempts, err)
	}
	wire.require(t, routeRegressionDispatchTo("z-granted-alias", "real", false))
}

func TestPreparedAggregationKeyDispatchesNamespacedGroupOnlyInGrantedRegion(t *testing.T) {
	var wire routeRegressionWire
	pool := NewPool(nil, nil)
	wire.add(t, pool, Item{ID: "global", Provider: "qoder", Region: "global", Models: []string{"global-model"}}, nil)
	wire.add(t, pool, Item{ID: "cn", Provider: "qoder", Region: "cn", Models: []string{"cn-model", "team/not-a-group"}}, nil)
	ex := NewChatExecutor(pool, "")
	resolver := &aggResolverStub{agg: accounts.Aggregation{ID: "team/review", Enabled: true, Strategy: accounts.AggregationPriority, Members: []accounts.AggregationMember{
		{Provider: "qoder", Region: "global", Model: "global-model", Priority: 0},
		{Provider: "qoder", Region: "cn", Model: "cn-model", Priority: 1},
	}}}
	identity := auth.KeyIdentity(accounts.APIKey{ID: "agg-key", Enabled: true, ModelAggregation: true, Providers: []string{"qoder:cn"}})
	in := PrepareInput{Context: t.Context(), Request: translate.ChatRequest{Model: "team/review"}, Identity: identity, ModelAggregation: true, Aggregations: resolver}
	p, err := ex.Prepare(in)
	if err != nil {
		t.Fatal(err)
	}
	if _, attempts, err := routeRegressionExecute(t, ex, p); err != nil || attempts != 1 {
		t.Fatalf("attempts=%d err=%v", attempts, err)
	}
	in.Request.Model = "team/not-a-group"
	_, err = ex.Prepare(in)
	var rejected *PrepareError
	if !errors.As(err, &rejected) || rejected.Code != "model_not_aggregated" {
		t.Fatalf("unexpected result for non-group: %v", err)
	}
	wire.require(t, routeRegressionDispatchTo("cn", "cn-model", false))
}
