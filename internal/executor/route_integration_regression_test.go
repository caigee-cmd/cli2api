package executor

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type routeRegressionHit struct {
	endpoint, account, model string
	stream                   bool
}

// Keep a single wire trace across worker endpoints to verify where each
// dispatch really went and which model was in its request body.
type routeRegressionWire struct {
	mu   sync.Mutex
	hits []routeRegressionHit
}

func (wire *routeRegressionWire) add(t *testing.T, pool *Pool, item Item, respond func(http.ResponseWriter, routeRegressionHit)) {
	t.Helper()
	endpoint := item.ID
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("%s received %s %s", endpoint, r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("%s decode request: %v", endpoint, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		hit := routeRegressionHit{endpoint: endpoint, account: r.Header.Get("X-Qoder-Account"), model: body.Model, stream: body.Stream}
		wire.mu.Lock()
		wire.hits = append(wire.hits, hit)
		wire.mu.Unlock()
		if respond != nil {
			respond(w, hit)
		} else {
			routeRegressionOK(w, hit)
		}
	}))
	t.Cleanup(server.Close)
	item.URL = server.URL
	item.Runtime = "child_process"
	pool.Upsert(item)
}

func routeRegressionDispatchTo(account, model string, stream bool) routeRegressionHit {
	return routeRegressionHit{endpoint: account, account: account, model: model, stream: stream}
}

func (wire *routeRegressionWire) require(t *testing.T, want ...routeRegressionHit) {
	t.Helper()
	wire.mu.Lock()
	defer wire.mu.Unlock()
	if !slices.Equal(wire.hits, want) {
		t.Fatalf("upstream dispatches = %+v, want %+v", wire.hits, want)
	}
}

func routeRegressionOK(w http.ResponseWriter, hit routeRegressionHit) {
	if hit.stream {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"ok"}}]}`+"\n\ndata: [DONE]\n\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
}

func routeRegressionLimited(w http.ResponseWriter) {
	w.Header().Set("X-Qoder-Error-Kind", accounts.KindRateLimit)
	w.Header().Set("Retry-After", "120")
	http.Error(w, `{"error":{"message":"too many requests"}}`, http.StatusTooManyRequests)
}

func routeRegressionPrepare(t *testing.T, executor ChatExecutor, in PrepareInput) PreparedRequest {
	t.Helper()
	in.Context = t.Context()
	in.CrossProviderPool = true
	in.SessionHeader = "routing-regression-session"
	in.Request.Messages = []translate.ChatMessage{{Role: "user", Content: "test message"}}
	if in.Identity.Kind == "" {
		in.Identity = auth.ConsoleIdentity()
	}
	prepared, err := executor.Prepare(in)
	if err != nil {
		t.Fatalf("prepare %q: %v", in.Request.Model, err)
	}
	return prepared
}

func routeRegressionExecute(t *testing.T, executor ChatExecutor, prepared PreparedRequest) (account string, attempts int, err error) {
	t.Helper()
	if !prepared.Request.Stream {
		result, err := executor.ChatNonStreamPrepared(prepared.Context, prepared.Request, prepared.Route)
		return result.AccountID, result.AttemptCount, err
	}
	result, err := executor.ChatStreamProxyPrepared(prepared.Context, prepared.Request, nil, prepared.Route)
	if err != nil {
		return result.AccountID, result.AttemptCount, err
	}
	if result.Response == nil || result.Response.Body == nil {
		t.Fatal("stream dispatch returned no body")
	}
	defer result.Response.Body.Close()
	body, err := io.ReadAll(result.Response.Body)
	if err != nil || !strings.Contains(string(body), "data: [DONE]") {
		t.Fatalf("read completed SSE: body=%q err=%v", body, err)
	}
	executor.FinishStream(prepared.Context, result, nil)
	return result.AccountID, result.AttemptCount, nil
}

func routeRegressionSeedBinding(t *testing.T, executor ChatExecutor, model string, identity auth.Identity, wantAccount string) {
	t.Helper()
	seed := routeRegressionPrepare(t, executor, PrepareInput{Request: translate.ChatRequest{Model: model}, Identity: identity})
	account, attempts, err := routeRegressionExecute(t, executor, seed)
	if err != nil || account != wantAccount || attempts != 1 {
		t.Fatalf("seed binding: account=%q attempts=%d err=%v; want %q in one attempt", account, attempts, err, wantAccount)
	}
	if bound, ok := executor.SessionAffinity.Get(seed.Route.SessionKey); !ok || bound != wantAccount {
		t.Fatalf("seed did not establish affinity: account=%q exists=%v want=%q", bound, ok, wantAccount)
	}
}

func routeRegressionRequireRateLimit(t *testing.T, err error) {
	t.Helper()
	var execution *ExecutionError
	if !errors.As(err, &execution) || execution.Classified.Kind != accounts.KindRateLimit {
		t.Fatalf("execution error = %v, want rate limit", err)
	}
}

func TestPreparedRouteRegressionUnscopedStickyEscape(t *testing.T) {
	for _, tc := range []struct {
		name              string
		saturated, stream bool
	}{
		{name: "saturated_non_stream", saturated: true},
		{name: "saturated_stream", saturated: true, stream: true},
		{name: "first_failure_non_stream"},
		{name: "first_failure_stream", stream: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const seed, shared = "affinity-seed", "shared-model"
			const bound, fallback = "z-bound", "a-fallback"
			var wire routeRegressionWire
			pool := NewPool(nil, nil)
			wire.add(t, pool, Item{ID: bound, Provider: "workbuddy", Region: "cn", Models: []string{seed, shared}, MaxInFlight: 1}, func(w http.ResponseWriter, hit routeRegressionHit) {
				if hit.model == shared {
					routeRegressionLimited(w)
					return
				}
				routeRegressionOK(w, hit)
			})
			// The fallback sorts first in the ordinary pool, so skipping affinity
			// cannot accidentally exercise the same first-failure path.
			wire.add(t, pool, Item{ID: fallback, Provider: "qoder", Region: "global", Models: []string{shared}}, nil)
			executor := NewChatExecutor(pool, "")
			routeRegressionSeedBinding(t, executor, seed, auth.ConsoleIdentity(), bound)
			want := []routeRegressionHit{routeRegressionDispatchTo(bound, seed, false)}
			if tc.saturated {
				if !pool.Acquire(bound) {
					t.Fatal("occupy bound account slot")
				}
				defer pool.Release(bound)
			} else {
				want = append(want, routeRegressionDispatchTo(bound, shared, tc.stream))
			}
			want = append(want, routeRegressionDispatchTo(fallback, shared, tc.stream))

			prepared := routeRegressionPrepare(t, executor, PrepareInput{Request: translate.ChatRequest{Model: shared, Stream: tc.stream}})
			account, attempts, err := routeRegressionExecute(t, executor, prepared)
			if err != nil || account != fallback || attempts != len(want)-1 {
				t.Errorf("dispatch: account=%q attempts=%d err=%v; want fallback in %d upstream attempt(s)", account, attempts, err, len(want)-1)
			}
			wire.require(t, want...)
			if id, ok := executor.SessionAffinity.Peek(prepared.Route.SessionKey); !ok || id != fallback {
				t.Fatalf("affinity after failover = %q, exists=%v; want %q", id, ok, fallback)
			}
		})
	}
}

func TestPreparedRouteRegressionHardRegionSurvivesStickyEscape(t *testing.T) {
	for _, constraint := range []string{"prefix", "grant"} {
		for _, failure := range []string{"saturated", "first_failure"} {
			t.Run(constraint+"/"+failure, func(t *testing.T) {
				const seed, shared = "affinity-seed", "shared-model"
				const global, cn, cnBackup = "a-global", "b-cn", "c-cn"
				var wire routeRegressionWire
				pool := NewPool(nil, nil)
				wire.add(t, pool, Item{ID: global, Provider: "qoder", Region: "global", Models: []string{seed, shared}}, nil)
				limited := func(w http.ResponseWriter, _ routeRegressionHit) {
					routeRegressionLimited(w)
				}
				wire.add(t, pool, Item{ID: cn, Provider: "qoder", Region: "cn", Models: []string{shared}, MaxInFlight: 1}, limited)
				executor := NewChatExecutor(pool, "")
				var seedIdentity, identity auth.Identity
				model := "qoder-cn/" + shared
				if constraint == "grant" {
					// Tightening the grants keeps the identity and session cache key.
					seedIdentity = auth.KeyIdentity(accounts.APIKey{ID: "same-key", Providers: []string{"qoder"}})
					identity = auth.KeyIdentity(accounts.APIKey{ID: "same-key", Providers: []string{"qoder:cn"}})
					model = shared
				}
				routeRegressionSeedBinding(t, executor, "qoder-gl/"+seed, seedIdentity, global)
				want := []routeRegressionHit{routeRegressionDispatchTo(global, seed, false)}
				stream := failure == "first_failure"
				if stream {
					// Another authorized CN account forces a genuine retry. The
					// healthy global account must be skipped even though it sorts first.
					wire.add(t, pool, Item{ID: cnBackup, Provider: "qoder", Region: "cn", Models: []string{shared}}, limited)
					want = append(want, routeRegressionDispatchTo(cn, shared, true), routeRegressionDispatchTo(cnBackup, shared, true))
				} else {
					if !pool.Acquire(cn) {
						t.Fatal("occupy cn account slot")
					}
					defer pool.Release(cn)
				}

				prepared := routeRegressionPrepare(t, executor, PrepareInput{Request: translate.ChatRequest{Model: model, Stream: stream}, Identity: identity})
				_, attempts, err := routeRegressionExecute(t, executor, prepared)
				wire.require(t, want...)
				routeRegressionRequireRateLimit(t, err)
				if attempts != len(want)-1 {
					t.Fatalf("attempts = %d, want %d", attempts, len(want)-1)
				}
			})
		}
	}
}

func TestPreparedRouteRegressionSendsHealthyMemberOnSameAccount(t *testing.T) {
	for _, tc := range []struct {
		name            string
		preCool, stream bool
	}{
		{name: "member_a_already_cooling", preCool: true, stream: true},
		{name: "member_a_fails_this_attempt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const realID, a, b, logical = "shared-account", "member-a", "member-b", "pooled-model"
			var wire routeRegressionWire
			pool := NewPool(nil, nil)
			wire.add(t, pool, Item{ID: realID, Provider: "qoder", Region: "cn", Models: []string{a, b}}, func(w http.ResponseWriter, hit routeRegressionHit) {
				if hit.model == a {
					routeRegressionLimited(w)
					return
				}
				routeRegressionOK(w, hit)
			})
			executor := NewChatExecutor(pool, "")
			var before time.Time
			wantAttempts := 2
			if tc.preCool {
				first := routeRegressionPrepare(t, executor, PrepareInput{Request: translate.ChatRequest{Model: "qoder-cn/" + a}})
				_, _, err := routeRegressionExecute(t, executor, first)
				routeRegressionRequireRateLimit(t, err)
				item, _ := pool.ByID(realID)
				before = item.ModelDownUntil[a]
				if !time.Now().Before(before) {
					t.Fatal("the upstream 429 did not put member A on cooldown")
				}
				wantAttempts = 1
			}

			resolver := &aggResolverStub{agg: accounts.Aggregation{
				ID: logical, Enabled: true, Strategy: accounts.AggregationPriority, AllowFallbacks: true, MaxAttempts: 2,
				Members: []accounts.AggregationMember{
					{Provider: "qoder", Region: "cn", AccountID: realID, Model: a, Priority: 0},
					{Provider: "qoder", Region: "cn", AccountID: realID, Model: b, Priority: 1},
				},
			}}
			prepared := routeRegressionPrepare(t, executor, PrepareInput{Request: translate.ChatRequest{Model: logical, Stream: tc.stream}, Aggregations: resolver})
			account, attempts, err := routeRegressionExecute(t, executor, prepared)
			if err != nil || account != realID || attempts != wantAttempts {
				t.Errorf("dispatch: account=%q attempts=%d err=%v; want %q in %d upstream attempt(s)", account, attempts, err, realID, wantAttempts)
			}
			wire.require(t, routeRegressionDispatchTo(realID, a, false), routeRegressionDispatchTo(realID, b, tc.stream))
			after, _ := pool.ByID(realID)
			if !time.Now().Before(after.ModelDownUntil[a]) || (tc.preCool && !after.ModelDownUntil[a].Equal(before)) {
				t.Fatalf("success on member B lost or changed member A cooldown: %v -> %v", before, after.ModelDownUntil[a])
			}
		})
	}
}

func TestPreparedRouteRegressionWorkerLabelDoesNotOwnFeedback(t *testing.T) {
	for _, mode := range []string{"non_stream", "stream"} {
		t.Run(mode, func(t *testing.T) {
			const realID, displayID, concrete, otherModel, logical = "actual-pool-id", "reported-label", "real-member", "other-model", "pooled-model"
			var wire routeRegressionWire
			pool := NewPool(nil, nil)
			wire.add(t, pool, Item{ID: realID, Provider: "qoder", Region: "cn", Models: []string{concrete, otherModel}}, func(w http.ResponseWriter, hit routeRegressionHit) {
				if hit.model == concrete {
					w.Header().Set("X-Qoder-Account", displayID)
					routeRegressionLimited(w)
					return
				}
				routeRegressionOK(w, hit)
			})
			// A displayed label can happen to match a different pool ID.
			wire.add(t, pool, Item{ID: displayID, Provider: "qoder", Region: "cn", Models: []string{concrete}}, nil)
			executor := NewChatExecutor(pool, "")
			var recorded []accounts.RequestAttempt
			executor.OnAttempt = func(attempt accounts.RequestAttempt) { recorded = append(recorded, attempt) }
			resolver := &aggResolverStub{agg: accounts.Aggregation{
				ID: logical, Enabled: true, Strategy: accounts.AggregationPriority,
				Members: []accounts.AggregationMember{{Provider: "qoder", Region: "cn", AccountID: realID, Model: concrete}},
			}}
			stream := mode == "stream"
			prepared := routeRegressionPrepare(t, executor, PrepareInput{Request: translate.ChatRequest{Model: logical, Stream: stream}, Aggregations: resolver})
			_, attempts, err := routeRegressionExecute(t, executor, prepared)
			routeRegressionRequireRateLimit(t, err)
			if attempts != 1 {
				t.Errorf("attempts = %d, want 1", attempts)
			}
			wire.require(t, routeRegressionDispatchTo(realID, concrete, stream))
			actual, _ := pool.ByID(realID)
			decoy, _ := pool.ByID(displayID)
			if !time.Now().Before(actual.ModelDownUntil[concrete]) || len(actual.ModelDownUntil) != 1 || !actual.DownUntil.IsZero() {
				t.Errorf("actual account cooldowns = %v, account-wide=%v; want cooldown only on %q, not virtual %q", actual.ModelDownUntil, actual.DownUntil, concrete, logical)
			}
			if len(decoy.ModelDownUntil) != 0 || !decoy.DownUntil.IsZero() {
				t.Errorf("worker label pool account was cooled: models=%v account-wide=%v", decoy.ModelDownUntil, decoy.DownUntil)
			}
			if len(recorded) != 1 || recorded[0].AccountID != realID || recorded[0].ErrorKind != accounts.KindRateLimit {
				t.Errorf("recorded feedback = %+v; want one rate-limit attempt on %q", recorded, realID)
			}

			// Model-local failure must not take the actual account offline.
			next := routeRegressionPrepare(t, executor, PrepareInput{Request: translate.ChatRequest{Model: "qoder-cn/" + otherModel}})
			account, _, err := routeRegressionExecute(t, executor, next)
			if err != nil || account != realID {
				t.Errorf("different model: account=%q err=%v, want %q", account, err, realID)
			}
			wire.require(t, routeRegressionDispatchTo(realID, concrete, stream), routeRegressionDispatchTo(realID, otherModel, false))
		})
	}
}
