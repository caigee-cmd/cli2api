package executor

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type routeDeadlineChat struct {
	started  chan struct{}
	canceled chan struct{}
}

func (c *routeDeadlineChat) ChatNonStream(ctx context.Context, _ string, _ translate.ChatRequest) (providers.ChatOutcome, error) {
	close(c.started)
	<-ctx.Done()
	close(c.canceled)
	return providers.ChatOutcome{}, ctx.Err()
}

func (c *routeDeadlineChat) ChatStream(context.Context, string, translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	return nil, providers.ResolvedChat{}, providers.ErrUnsupported
}

func TestRouteWallClockBlocksFailover(t *testing.T) {
	loop := routeLoop{
		attempts:   5,
		index:      1,
		deadline:   time.Now().Add(-time.Millisecond),
		kindBudget: NewKindBudget(DefaultRetryPolicy()),
	}
	if loop.canFailover(Classified{Kind: KindUnavailable, Failover: true}) {
		t.Fatal("expired wall clock must block failover")
	}
}

func TestChatStreamQueueHonorsRouteDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := NewPool(nil, nil)
		pool.Upsert(Item{ID: "a", Provider: "qoder", Models: []string{"m"}, MaxInFlight: 1})
		if !pool.Acquire("a") {
			t.Fatal("acquire account slot")
		}
		defer pool.Release("a")
		ex := NewChatExecutor(pool, "")
		ex.RouteWallClock = 50 * time.Millisecond
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		started := time.Now()
		result, err := ex.ChatStreamProxy(ctx, translate.ChatRequest{Model: "m", Stream: true}, "", "")
		var executionErr *ExecutionError
		if !errors.As(err, &executionErr) || executionErr.Classified.Code != "route_deadline" || executionErr.Classified.Status != http.StatusGatewayTimeout {
			t.Fatalf("got error %v, want route_deadline gateway timeout", err)
		}
		if elapsed := time.Since(started); elapsed != ex.RouteWallClock || result.AttemptCount != 0 || ctx.Err() != nil {
			t.Fatalf("queue wait=%s attempts=%d client context=%v", elapsed, result.AttemptCount, ctx.Err())
		}
	})
}

func TestQueuedRouteReselectsOnAccountUpdate(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(*Item)
		update  func(*Pool)
	}{
		{
			name:    "raised concurrency cap",
			prepare: func(item *Item) { item.MaxInFlight = 1 },
			update:  func(pool *Pool) { pool.SetMaxInFlight("b", 2) },
		},
		{
			name:    "catalog refresh",
			prepare: func(item *Item) { item.Models = []string{"other"} },
			update:  func(pool *Pool) { pool.MergeModels("b", []string{"m"}) },
		},
		{
			name: "model allowlist",
			prepare: func(item *Item) {
				item.ModelsRestricted = true
				item.EnabledModels = []string{"other"}
			},
			update: func(pool *Pool) { pool.SetModelRouting("b", []string{"m"}, true) },
		},
		{
			name:    "quota recovery",
			prepare: func(item *Item) { item.Quota = &QuotaSnapshot{Exceeded: true} },
			update:  func(pool *Pool) { pool.MergeQuota("b", &QuotaSnapshot{Remaining: 10}) },
		},
		{
			name: "runtime readiness",
			prepare: func(item *Item) {
				item.RuntimeState = "starting"
				item.Ready = new(bool)
			},
			update: func(pool *Pool) { pool.SetRuntimeState("b", "ready", time.Time{}, 0, "") },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := NewPool(nil, nil)
				pool.Upsert(Item{ID: "a", Provider: "qoder", Models: []string{"m"}, MaxInFlight: 1})
				alternate := Item{ID: "b", Provider: "qoder", Models: []string{"m", "other"}}
				tt.prepare(&alternate)
				pool.Upsert(alternate)
				if !pool.Acquire("a") {
					t.Fatal("acquire primary account slot")
				}
				defer pool.Release("a")
				if alternate.MaxInFlight == 1 {
					if !pool.Acquire("b") {
						t.Fatal("acquire alternate account slot")
					}
					defer pool.Release("b")
				}
				ex := NewChatExecutor(pool, "")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				loop := ex.newRouteLoop(ctx, "", "", translate.ChatRequest{Model: "m"})
				type result struct {
					id  string
					err error
				}
				done := make(chan result, 1)
				go func() {
					item, err := loop.selectNext(ex, "m")
					done <- result{id: item.ID, err: err}
				}()
				synctest.Wait()
				select {
				case got := <-done:
					t.Fatalf("request did not queue: %+v", got)
				default:
				}
				tt.update(pool)
				synctest.Wait()
				select {
				case got := <-done:
					if got.id != "b" || got.err != nil {
						t.Fatalf("selection after update = %+v, want account b", got)
					}
				default:
					t.Fatal("account update did not wake the queued request")
				}
			})
		})
	}
}

func TestRouteWallClockBudgetBounds(t *testing.T) {
	e := ChatExecutor{StreamFirstByte: 90 * time.Second}
	got := e.routeWallClockBudget()
	if got != 270*time.Second {
		t.Fatalf("3×90s = %v, want 270s", got)
	}
	e.StreamFirstByte = 10 * time.Second
	if got = e.routeWallClockBudget(); got != 2*time.Minute {
		t.Fatalf("floor = %v, want 2m", got)
	}
	e.StreamFirstByte = 3 * time.Minute
	if got = e.routeWallClockBudget(); got != 5*time.Minute {
		t.Fatalf("cap = %v, want 5m", got)
	}
}

func TestChatNonStreamRouteDeadlineCancelsAttemptWithoutCoolingAccount(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a", Provider: "workbuddy", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})
	chat := &routeDeadlineChat{started: make(chan struct{}), canceled: make(chan struct{})}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
	executor := NewChatExecutor(pool, "")
	executor.Providers = registry
	executor.RouteWallClock = 40 * time.Millisecond
	executor.NonStreamTimeout = 5 * time.Second

	started := time.Now()
	_, err := executor.ChatNonStream(context.Background(), translate.ChatRequest{
		Model: "m", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "", "")
	if err == nil {
		t.Fatal("expected route deadline")
	}
	var executionErr *ExecutionError
	if !errors.As(err, &executionErr) || executionErr.Classified.Code != "route_deadline" || executionErr.Classified.Status != http.StatusGatewayTimeout {
		t.Fatalf("error = %#v, want classified route_deadline gateway timeout", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("route deadline took %s, want under one second", elapsed)
	}
	select {
	case <-chat.started:
	default:
		t.Fatal("provider attempt did not start")
	}
	select {
	case <-chat.canceled:
	case <-time.After(time.Second):
		t.Fatal("route deadline did not cancel the in-flight provider attempt")
	}
	item, ok := pool.ByID("a")
	if !ok || !item.DownUntil.IsZero() || !item.GatewayDownUntil.IsZero() || !item.UpstreamDownUntil.IsZero() {
		t.Fatalf("route deadline changed account cooldown state: %+v", item)
	}
}

func TestDefaultRetryPolicyExhaustsEveryFailoverableKind(t *testing.T) {
	policy := DefaultRetryPolicy()
	for name, got := range map[string]int{
		"rate_limit": policy.RateLimit, "timeout": policy.Timeout,
		"unavailable": policy.Unavailable, "auth": policy.Auth,
		"quota": policy.Quota, "default": policy.Default,
	} {
		if got != maxExhaustiveAttempts {
			t.Fatalf("%s budget = %d, want %d", name, got, maxExhaustiveAttempts)
		}
	}
}

func TestCanFailoverUsesTimeoutCodeBudgetNotUnavailable(t *testing.T) {
	loop := routeLoop{
		attempts:   300,
		index:      1,
		kindBudget: NewKindBudget(DefaultRetryPolicy()),
	}
	classified := ClassifyError(providers.ErrFirstByteTimeout)
	if classified.Kind != KindUnavailable || classified.Code != "first_byte_timeout" {
		t.Fatalf("ClassifyError first-byte = %+v, want kind=unavailable code=first_byte_timeout", classified)
	}
	for i := 0; i < maxExhaustiveAttempts; i++ {
		if !loop.canFailover(classified) {
			t.Fatalf("timeout hop %d should still failover", i)
		}
	}
	if loop.canFailover(classified) {
		t.Fatal("timeout budget must stop only after the exhaustive ceiling")
	}
	// Ordinary unavailable shares the same exhaustive policy but keeps its own budget lane.
	plain := Classified{Kind: KindUnavailable, Failover: true}
	loop.kindBudget = NewKindBudget(DefaultRetryPolicy())
	for i := 0; i < maxExhaustiveAttempts; i++ {
		if !loop.canFailover(plain) {
			t.Fatalf("unavailable hop %d should still failover", i)
		}
	}
	if loop.canFailover(plain) {
		t.Fatal("unavailable budget must stop only after the exhaustive ceiling")
	}
}

func TestBudgetKeyPrefersTimeoutCodes(t *testing.T) {
	if got := budgetKey(Classified{Kind: KindUnavailable, Code: "stream_idle_timeout"}); got != "stream_idle_timeout" {
		t.Fatalf("budgetKey idle = %q", got)
	}
	if got := budgetKey(Classified{Kind: KindUnavailable, Code: "nonstream_timeout"}); got != "nonstream_timeout" {
		t.Fatalf("budgetKey nonstream = %q", got)
	}
	if got := budgetKey(Classified{Kind: KindUnavailable}); got != KindUnavailable {
		t.Fatalf("budgetKey plain unavailable = %q", got)
	}
	policy := DefaultRetryPolicy()
	if policy.budgetFor("stream_idle_timeout") != policy.Timeout {
		t.Fatal("stream_idle_timeout must hit Timeout budget")
	}
	// Legacy "stream_idle" without _timeout must not steal the Timeout lane;
	// the Contains("timeout") fallback also does not match.
	if policy.budgetFor("stream_idle") != policy.Default {
		t.Fatalf("stream_idle budget = %d, want Default=%d", policy.budgetFor("stream_idle"), policy.Default)
	}
}

func TestPersonalCircuitSoftOpensRateLimit(t *testing.T) {
	p := NewPool(nil, nil)
	p.SetCircuitPolicy(PersonalCircuitPolicy())
	p.Upsert(Item{ID: "a", Provider: "qoder", Ready: boolPtr(true)})

	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "glm", Cooldown: time.Hour, Failover: true, Message: "429"})
	item, _ := p.ByID("a")
	if until, ok := item.ModelDownUntil["glm"]; ok && time.Now().Before(until) {
		t.Fatalf("first rate_limit must soft-open, got until=%v", until)
	}

	p.MarkClassified("a", Classified{Kind: KindRateLimit, Model: "glm", Cooldown: time.Hour, Failover: true, Message: "429"})
	item, _ = p.ByID("a")
	if until, ok := item.ModelDownUntil["glm"]; !ok || !time.Now().Before(until) {
		t.Fatalf("second rate_limit must cool, got %v", item.ModelDownUntil)
	}
}

func TestApplyCooldownJitterSpreads(t *testing.T) {
	base := 80 * time.Second
	seen := map[time.Duration]bool{}
	for i := 0; i < 40; i++ {
		got := applyCooldownJitter(base)
		if got < 70*time.Second || got > 90*time.Second {
			t.Fatalf("jitter out of ±12.5%% band: %v", got)
		}
		seen[got] = true
	}
	if len(seen) < 2 {
		t.Fatalf("expected spread of jitter values, got %v", seen)
	}
}
