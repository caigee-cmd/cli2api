package executor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type probeCaptureChat struct {
	req      translate.ChatRequest
	reqs     []translate.ChatRequest
	accounts []string
	err      error
	onChat   func(context.Context, string) error
}

func (f *probeCaptureChat) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	f.req = req
	f.reqs = append(f.reqs, req)
	f.accounts = append(f.accounts, accountID)
	if f.onChat != nil {
		if err := f.onChat(ctx, accountID); err != nil {
			return providers.ChatOutcome{}, err
		}
	}
	if f.err != nil {
		return providers.ChatOutcome{}, f.err
	}
	return providers.ChatOutcome{Model: req.Model, Content: "OK", FinishReason: "stop"}, nil
}

func (f *probeCaptureChat) ChatStream(_ context.Context, _ string, _ translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	return nil, providers.ResolvedChat{}, nil
}

func TestProbeModelUsesMinimalRequestAndDoesNotCoolAccount(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "wb1", Provider: "workbuddy", Runtime: string(providers.RuntimeInProcess), Models: []string{"glm-5.2"}})
	chat := &probeCaptureChat{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
	e := ChatExecutor{Pool: pool, Providers: registry}

	res := e.ProbeModel(context.Background(), "glm-5.2")
	if !res.OK {
		t.Fatalf("probe failed: %+v", res)
	}
	if got := string(chat.req.MaxTokens); got != "1" {
		t.Fatalf("max_tokens=%q want 1", got)
	}
	if got := string(chat.req.MaxCompletionTokens); got != "1" {
		t.Fatalf("max_completion_tokens=%q want 1", got)
	}
	if !providers.RequestsDisabledThinking(chat.req) {
		t.Fatal("probe must disable thinking to avoid reasoning token spend")
	}
	if chat.req.Stream {
		t.Fatal("probe must be non-streaming")
	}
	if len(chat.req.Messages) != 1 || chat.req.Messages[0].Role != "user" || chat.req.Messages[0].Content != "hi" {
		t.Fatalf("unexpected probe messages: %+v", chat.req.Messages)
	}
	if len(res.Accounts) != 1 {
		t.Fatalf("account results=%d want 1: %+v", len(res.Accounts), res.Accounts)
	}
	item, ok := pool.ByID("wb1")
	if !ok {
		t.Fatal("probe account missing")
	}
	if !item.DownUntil.IsZero() || len(item.ModelDownUntil) != 0 {
		t.Fatalf("probe must not cool the account: down=%v model=%v", item.DownUntil, item.ModelDownUntil)
	}
	if len(item.ProvenModels) != 0 || item.StateVersion != 0 {
		t.Fatalf("probe must not persist model success: proven=%v version=%d", item.ProvenModels, item.StateVersion)
	}
	if item.InFlight != 0 {
		t.Fatalf("probe leaked in-flight slot: %d", item.InFlight)
	}
}

func TestProbeModelDoesNotMutateRoutingCursor(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "wb1", Provider: "workbuddy", Runtime: string(providers.RuntimeInProcess), Models: []string{"glm-5.2"}})
	pool.Upsert(Item{ID: "wb2", Provider: "workbuddy", Runtime: string(providers.RuntimeInProcess), Models: []string{"glm-5.2"}})
	chat := &probeCaptureChat{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
	e := ChatExecutor{Pool: pool, Providers: registry}

	routeKey := rotationKey(RouteQuery{PublicModel: "glm-5.2"})
	pool.mu.Lock()
	pool.ensureRotationKey(routeKey)
	pool.lastPicked[routeKey] = "wb1"
	pool.lastRegion[routeKey] = "cn"
	pool.weightCounter = map[string]map[string]int64{routeKey: {"wb1": 7}}
	pool.mu.Unlock()

	if res := e.ProbeModel(context.Background(), "glm-5.2"); !res.OK || res.AttemptCount != 2 {
		t.Fatalf("probe result: %+v", res)
	}

	pool.mu.Lock()
	pick, region, weight := pool.lastPicked[routeKey], pool.lastRegion[routeKey], pool.weightCounter[routeKey]["wb1"]
	pool.mu.Unlock()
	if pick != "wb1" || region != "cn" || weight != 7 {
		t.Fatalf("probe mutated routing state: account=%q region=%q weight counter=%d", pick, region, weight)
	}
}

func TestProbeModelChecksEveryAccountEvenAfterSuccess(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "wb1", Provider: "workbuddy", Runtime: string(providers.RuntimeInProcess), Models: []string{"glm-5.2"}})
	pool.Upsert(Item{ID: "wb2", Provider: "workbuddy", Runtime: string(providers.RuntimeInProcess), Models: []string{"glm-5.2"}})
	chat := &probeCaptureChat{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
	e := ChatExecutor{Pool: pool, Providers: registry}

	res := e.ProbeModel(context.Background(), "glm-5.2")
	if !res.OK {
		t.Fatalf("probe failed: %+v", res)
	}
	if len(chat.accounts) != 2 {
		t.Fatalf("probed accounts=%v want both wb1 and wb2", chat.accounts)
	}
	if len(res.Accounts) != 2 {
		t.Fatalf("account results=%d want 2: %+v", len(res.Accounts), res.Accounts)
	}
	seen := map[string]bool{}
	for _, account := range res.Accounts {
		if !account.OK {
			t.Fatalf("account result not OK: %+v", account)
		}
		seen[account.AccountID] = true
	}
	if !seen["wb1"] || !seen["wb2"] {
		t.Fatalf("account results missing an account: %+v", res.Accounts)
	}
}

func TestProbeModelFailureDoesNotCoolAccount(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "wb1", Provider: "workbuddy", Runtime: string(providers.RuntimeInProcess), Models: []string{"glm-5.2"}})
	chat := &probeCaptureChat{err: &providers.Error{
		Kind:    accounts.KindRateLimit,
		Status:  http.StatusTooManyRequests,
		Code:    "rate_limit",
		Message: "busy",
	}}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
	pool.SetObserver(func(Item) { t.Error("probe must not persist account state") })
	e := ChatExecutor{
		Pool: pool, Providers: registry,
		OnAttempt:         func(accounts.RequestAttempt) { t.Error("probe must not write request attempts") },
		OnInFlightAcquire: func(string, string) { t.Error("probe must not acquire a request recorder slot") },
		OnInFlightRelease: func(string, string) { t.Error("probe must not release a request recorder slot") },
	}

	res := e.ProbeModel(WithRequestID(context.Background(), "probe"), "glm-5.2")
	if res.OK {
		t.Fatal("probe should report failure")
	}
	if res.Kind != accounts.KindRateLimit {
		t.Fatalf("kind=%q want %q", res.Kind, accounts.KindRateLimit)
	}
	if len(res.Accounts) != 1 || res.Accounts[0].Kind != accounts.KindRateLimit {
		t.Fatalf("account result missing failure kind: %+v", res.Accounts)
	}
	item, _ := pool.ByID("wb1")
	if !item.DownUntil.IsZero() || len(item.ModelDownUntil) != 0 {
		t.Fatalf("probe failure must not cool the account: down=%v model=%v", item.DownUntil, item.ModelDownUntil)
	}
	if item.InFlight != 0 {
		t.Fatalf("probe leaked in-flight slot: %d", item.InFlight)
	}
}

func TestProbeModelRechecksAccountBeforeDispatch(t *testing.T) {
	for _, tc := range []struct {
		name, model, region string
		allowed             []string
		update              func(*Pool, Item)
		wantCode            string
	}{
		{name: "provider", model: "workbuddy/glm-5.2", update: func(p *Pool, item Item) {
			item.Provider = "qoder"
			p.Upsert(item)
		}},
		{name: "model region prefix", model: "workbuddy-cn/glm-5.2", update: func(p *Pool, item Item) {
			item.Region = "global"
			p.Upsert(item)
		}},
		{name: "explicit region", model: "glm-5.2", region: "cn", update: func(p *Pool, item Item) {
			item.Region = "global"
			p.Upsert(item)
		}},
		{name: "provider region grant", model: "glm-5.2", allowed: []string{"workbuddy:cn"}, update: func(p *Pool, item Item) {
			item.Region = "global"
			p.Upsert(item)
		}},
		{name: "model grant", model: "glm-5.2", update: func(p *Pool, item Item) {
			p.SetModelRouting(item.ID, nil, nil, true)
		}},
		{name: "catalog", model: "glm-5.2", update: func(p *Pool, item Item) {
			item.Models = []string{"another"}
			p.Upsert(item)
		}},
		{name: "removed", model: "glm-5.2", update: func(p *Pool, item Item) {
			p.Remove(item.ID)
		}},
		{name: "new account cooldown", model: "glm-5.2", update: func(p *Pool, item Item) {
			item.DownUntil = time.Now().Add(time.Hour)
			p.Upsert(item)
		}},
		{name: "new model cooldown", model: "glm-5.2", update: func(p *Pool, item Item) {
			item.ModelDownUntil = map[string]time.Time{"glm-5.2": time.Now().Add(time.Hour)}
			p.Upsert(item)
		}},
		{name: "newly busy", model: "glm-5.2", wantCode: "account_busy", update: func(p *Pool, item Item) {
			p.Acquire(item.ID)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := NewPool(nil, nil)
			first := Item{ID: "a", Provider: "workbuddy", Region: "cn", Runtime: string(providers.RuntimeInProcess), Models: []string{"glm-5.2"}, MaxInFlight: 1}
			second := first
			second.ID = "b"
			pool.Upsert(first)
			pool.Upsert(second)
			chat := &probeCaptureChat{onChat: func(_ context.Context, id string) error {
				if id == first.ID {
					live, _ := pool.ByID(id)
					if live.InFlight != 1 {
						t.Errorf("first account has %d in-flight slots, want 1", live.InFlight)
					}
					tc.update(pool, second)
				}
				return nil
			}}
			registry := providers.NewRegistry()
			registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
			registry.Register(providers.Adapter{ID: "qoder", Chat: chat})
			e := ChatExecutor{Pool: pool, Providers: registry}
			ctx := WithAllowedProviders(WithRegionFilter(context.Background(), tc.region), tc.allowed)

			res := e.ProbeModel(ctx, tc.model)
			if !slices.Equal(chat.accounts, []string{first.ID}) {
				t.Fatalf("dispatched accounts=%v, want [%s]", chat.accounts, first.ID)
			}
			wantCode := firstNonEmpty(tc.wantCode, "account_unavailable")
			if !res.OK || len(res.Accounts) != 2 || res.Accounts[1].AccountID != second.ID || res.Accounts[1].OK || res.Accounts[1].Code != wantCode {
				t.Fatalf("probe results=%+v, want second row rejected with %s", res.Accounts, wantCode)
			}
			wantInFlight := 0
			if wantCode == "account_busy" {
				wantInFlight = 1
			}
			if live, _ := pool.ByID(second.ID); live.InFlight != wantInFlight {
				t.Fatalf("second account has %d in-flight slots, want %d", live.InFlight, wantInFlight)
			}
		})
	}
}

func TestProbeModelMatrixRespectsCooldownsAndScope(t *testing.T) {
	pool := NewPool(nil, nil)
	cn := Item{ID: "cn", Provider: "workbuddy", Region: "cn", Runtime: string(providers.RuntimeInProcess), Models: []string{"glm-5.2"}}
	global, accountCooling, modelCooling := cn, cn, cn
	global.ID, global.Region = "global", "global"
	accountCooling.ID, accountCooling.DownUntil = "account-cooling", time.Now().Add(time.Hour)
	modelCooling.ID, modelCooling.ModelDownUntil = "model-cooling", map[string]time.Time{"glm-5.2": time.Now().Add(time.Hour)}
	for _, item := range []Item{cn, global, accountCooling, modelCooling} {
		pool.Upsert(item)
	}
	for _, tc := range []struct {
		name, model, region string
		allowed, want       []string
	}{
		{name: "unqualified matrix", model: "glm-5.2", want: []string{"cn", "global"}},
		{name: "same explicit region", model: "workbuddy-gl/glm-5.2", region: "gl", want: []string{"global"}},
		{name: "conflicting region scopes", model: "workbuddy-cn/glm-5.2", region: "global"},
		{name: "conflicting region grant", model: "workbuddy-cn/glm-5.2", allowed: []string{"workbuddy:global"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chat := &probeCaptureChat{}
			registry := providers.NewRegistry()
			registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
			e := ChatExecutor{Pool: pool, Providers: registry}
			ctx := WithAllowedProviders(WithRegionFilter(context.Background(), tc.region), tc.allowed)
			res := e.ProbeModel(ctx, tc.model)
			if !slices.Equal(chat.accounts, tc.want) || res.AttemptCount != len(tc.want) {
				t.Fatalf("checked accounts=%v, want %v (result=%+v)", chat.accounts, tc.want, res)
			}
		})
	}
}

type probeRoundTripFunc func(*http.Request) (*http.Response, error)

func (f probeRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProbeModelWorkerUsesCurrentAliasAndNativeModel(t *testing.T) {
	pool := NewPool([]string{"http://first.test", "http://old.test"}, []string{"a", "b"})
	for _, id := range []string{"a", "b"} {
		item, _ := pool.ByID(id)
		item.Models = []string{"old-model"}
		item.ModelAliases = map[string]string{"friendly": "old-model"}
		item.NativeModels = map[string]string{"old-model": "Old.Native"}
		pool.Upsert(item)
	}
	var got []string
	client := &http.Client{Transport: probeRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		var payload struct {
			Model     string `json:"model"`
			MaxTokens int    `json:"max_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			return nil, err
		}
		id := r.Header.Get("X-Qoder-Account")
		got = append(got, id+"/"+r.URL.Host+"/"+payload.Model)
		if payload.MaxTokens != 1 {
			t.Errorf("worker probe max_tokens=%d, want 1", payload.MaxTokens)
		}
		if id == "a" {
			current, _ := pool.ByID("b")
			current.URL = "http://new.test"
			current.Models = []string{"new-model"}
			current.ModelAliases = map[string]string{"friendly": "new-model"}
			current.NativeModels = map[string]string{"new-model": "New.Native"}
			pool.Upsert(current)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"OK"}}]}`))}, nil
	})}
	e := ChatExecutor{Pool: pool, HTTPClient: client}
	res := e.ProbeModel(context.Background(), "qoder/friendly")
	want := []string{"a/first.test/Old.Native", "b/new.test/New.Native"}
	if !res.OK || !slices.Equal(got, want) {
		t.Fatalf("worker probes=%v, want %v (result=%+v)", got, want, res)
	}
}

func TestProbeModelCancellationReleasesSlots(t *testing.T) {
	pool := NewPool(nil, nil)
	for _, id := range []string{"a", "b"} {
		pool.Upsert(Item{ID: id, Provider: "workbuddy", Runtime: string(providers.RuntimeInProcess), Models: []string{"glm-5.2"}, MaxInFlight: 1})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	chat := &probeCaptureChat{onChat: func(ctx context.Context, id string) error {
		item, _ := pool.ByID(id)
		if item.InFlight != 1 {
			t.Errorf("account %s has %d in-flight slots, want 1", id, item.InFlight)
		}
		cancel()
		return ctx.Err()
	}}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
	e := ChatExecutor{Pool: pool, Providers: registry}
	before := len(probeAttemptSem)
	res := e.ProbeModel(ctx, "glm-5.2")
	if !slices.Equal(chat.accounts, []string{"a"}) || len(res.Accounts) != 1 || res.Accounts[0].Kind != accounts.KindCanceled {
		t.Fatalf("dispatched=%v, result=%+v, want one canceled attempt", chat.accounts, res)
	}
	if after := len(probeAttemptSem); after != before {
		t.Errorf("probe semaphore count changed: before=%d after=%d", before, after)
	}
	for _, item := range pool.Items() {
		if item.InFlight != 0 || !item.InFlightSince.IsZero() {
			t.Errorf("probe leaked reservation for %s: slots=%d since=%v", item.ID, item.InFlight, item.InFlightSince)
		}
	}
}
