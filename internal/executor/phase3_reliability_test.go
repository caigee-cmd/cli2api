package executor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestClassifyCanceledIsTerminalAndLeavesPoolUntouched(t *testing.T) {
	for name, got := range map[string]Classified{
		"status499": Classify(499, `{"error":{"message":"request canceled"}}`, "", "", ""),
		"provider":  ClassifyError(&providers.Error{Kind: KindCanceled, Status: 499, Message: "canceled"}),
		"context":   ClassifyError(context.Canceled),
	} {
		if got.Kind != KindCanceled || got.Status != 499 || got.Failover || got.Cooldown != 0 || got.RetryAfter != 0 || got.Source != CooldownSourceGateway {
			t.Fatalf("%s canceled classification = %+v", name, got)
		}
	}

	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "qoder", Ready: boolPtr(true), Models: []string{"m"}})
	before, _ := p.ByID("a")
	p.MarkClassified("a", Classified{Kind: KindCanceled, Status: 499, Model: "m", Message: "canceled"})
	after, _ := p.ByID("a")
	if after.StateVersion != before.StateVersion || after.LastKind != "" || !after.DownUntil.IsZero() || len(after.ModelDownUntil) != 0 {
		t.Fatalf("canceled mutated pool: before=%+v after=%+v", before, after)
	}
	p.mu.Lock()
	sample := p.adaptive[adaptiveKey("a", "m")]
	p.mu.Unlock()
	if sample != nil {
		t.Fatalf("canceled recorded adaptive failure: %+v", sample)
	}
	if d := Decide(Classified{Kind: KindCanceled, Failover: true}, true, 5); d.Action != ActionTerminal || d.Cool {
		t.Fatalf("canceled decision = %+v", d)
	}
}

func TestClassifyRetryAfterClampingAndQuotaHints(t *testing.T) {
	rate := ClassifyError(&providers.Error{Kind: KindRateLimit, Status: 429, Message: "slow", RetryAfter: 2 * time.Hour})
	if rate.Cooldown != maxRetryAfter || rate.RetryAfter != maxRetryAfter {
		t.Fatalf("rate retry-after = %+v, want clamp %s", rate, maxRetryAfter)
	}
	queued := ClassifyError(&providers.Error{Kind: KindRateLimit, Status: 429, Code: providers.CodeUpstreamQueued, Message: "queued", RetryAfter: 2 * time.Hour})
	if queued.Failover || queued.Cooldown != 0 || queued.RetryAfter != maxRetryAfter {
		t.Fatalf("queued retry-after = %+v", queued)
	}
	quota := ClassifyError(&providers.Error{Kind: KindQuota, Status: 429, Message: "quota", RetryAfter: 72 * time.Hour})
	if quota.Cooldown != maxQuotaRetryAfter || quota.RetryAfter != maxQuotaRetryAfter {
		t.Fatalf("quota retry-after = %+v, want clamp %s", quota, maxQuotaRetryAfter)
	}
	headerQuota := Classify(429, "insufficient_quota", "10800", "", "")
	if headerQuota.Kind != KindQuota || headerQuota.Cooldown != 3*time.Hour {
		t.Fatalf("quota header hint = %+v", headerQuota)
	}
	bodyQuota := Classify(429, `{"error":{"code":"insufficient_quota","retry_after":120}}`, "", "", "")
	if bodyQuota.Kind != KindQuota || bodyQuota.Cooldown != 2*time.Minute {
		t.Fatalf("quota body hint = %+v", bodyQuota)
	}
}

func TestClassifyWorkBuddyResetPreservesAuthoritativeWindow(t *testing.T) {
	workBuddy := ClassifyError(&providers.Error{
		Kind: KindRateLimit, Status: 429, Code: "6004", Message: "WorkBuddy usage limit",
		RetryAfter: 2 * time.Hour,
	})
	if workBuddy.Cooldown != 2*time.Hour || workBuddy.RetryAfter != 2*time.Hour || !workBuddy.Hard {
		t.Fatalf("WorkBuddy reset classification = %+v, want exact two-hour hard cooldown", workBuddy)
	}
	if got := ClassifyError(&providers.Error{
		Kind: KindRateLimit, Status: 429, Code: "429", Message: "ordinary rate limit",
		RetryAfter: 2 * time.Hour,
	}); got.Cooldown != maxRetryAfter {
		t.Fatalf("ordinary rate-limit cooldown = %+v, want %s cap", got, maxRetryAfter)
	}

	ready := true
	pool := NewPool(nil, nil)
	pool.Upsert(Item{
		ID: "workbuddy", Provider: "workbuddy", Ready: &ready,
		Models: []string{"hy4flash-free", "deepseek-v4.1-flash"},
	})
	pool.MarkClassified("workbuddy", Classified{
		Kind: workBuddy.Kind, Model: "hy4flash-free", Cooldown: workBuddy.Cooldown,
		Hard: workBuddy.Hard, Source: CooldownSourceUpstream,
	})
	item, ok := pool.ByID("workbuddy")
	if !ok || item.ModelDownUntil["hy4flash-free"].IsZero() || !item.DownUntil.IsZero() {
		t.Fatalf("WorkBuddy reset must cool only its model: %+v", item)
	}
	if itemModelDown(item, RouteQuery{PublicModel: "hy4flash-free"}, time.Now()) != true {
		t.Fatal("rate-limited model should remain parked until its reset")
	}
	if itemModelDown(item, RouteQuery{PublicModel: "deepseek-v4.1-flash"}, time.Now()) {
		t.Fatal("a sibling model must remain routable")
	}
}

func TestCooldownJitterAndRetryAfterUseInjectedSeams(t *testing.T) {
	oldJitter := cooldownJitterInt63
	oldNow := retryAfterNow
	t.Cleanup(func() {
		cooldownJitterInt63 = oldJitter
		retryAfterNow = oldNow
	})
	cooldownJitterInt63 = func(int64) int64 { return 0 }
	if got := applyCooldownJitter(80 * time.Second); got != 70*time.Second {
		t.Fatalf("jitter with zero random = %s, want 70s", got)
	}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	retryAfterNow = func() time.Time { return now }
	got := ParseRetryAfterHint("", "Fri, 02 Jan 2026 03:05:05 GMT", 0)
	if got != time.Minute {
		t.Fatalf("date Retry-After with fixed clock = %s, want 1m", got)
	}
}

func TestAdaptivePickDeterministicRollAndExploration(t *testing.T) {
	oldRoll := adaptiveRandFloat64
	t.Cleanup(func() { adaptiveRandFloat64 = oldRoll })
	ready := boolPtr(true)
	p := NewPool(nil, nil)
	p.SetRoutingStrategy(RoutingStrategyAdaptive)
	p.Upsert(Item{ID: "flaky", Provider: "qoder", Ready: ready, Weight: 1, Models: []string{"m"}})
	p.Upsert(Item{ID: "healthy", Provider: "qoder", Ready: ready, Weight: 1, Models: []string{"m"}})
	p.mu.Lock()
	p.ensureAdaptiveLocked()
	p.adaptive[adaptiveKey("flaky", "m")] = &adaptiveSample{errorEMA: 1, samples: 20, updatedAt: time.Now()}
	p.adaptive[adaptiveKey("healthy", "m")] = &adaptiveSample{errorEMA: 0, samples: 20, updatedAt: time.Now()}
	p.mu.Unlock()

	adaptiveRandFloat64 = func() float64 { return 0 }
	first, ok := p.PickRoute(RouteQuery{PublicModel: "m"})
	if !ok || first.ID != "flaky" {
		t.Fatalf("zero roll must still explore the first candidate, got %+v ok=%v", first, ok)
	}
	adaptiveRandFloat64 = func() float64 { return 0.999999 }
	second, ok := p.PickRoute(RouteQuery{PublicModel: "m"})
	if !ok || second.ID != "healthy" {
		t.Fatalf("high roll must prefer the healthy candidate, got %+v ok=%v", second, ok)
	}
}

func TestWorkerStreamAttemptLatencyIsAttemptLocal(t *testing.T) {
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(180 * time.Millisecond)
		w.Header().Set("X-Qoder-Error-Kind", accounts.KindRateLimit)
		w.Header().Set("X-Qoder-Failover", "1")
		http.Error(w, `{"error":{"message":"too many requests","kind":"rate_limit"}}`, http.StatusTooManyRequests)
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer second.Close()

	pool := NewPool([]string{first.URL, second.URL}, []string{"a", "b"})
	ex := NewChatExecutor(pool, "")
	ex.StreamFirstByte = 2 * time.Second
	ex.StreamIdle = 2 * time.Second
	var mu sync.Mutex
	var attempts []accounts.RequestAttempt
	ex.OnAttempt = func(attempt accounts.RequestAttempt) {
		mu.Lock()
		attempts = append(attempts, attempt)
		mu.Unlock()
	}
	result, err := ex.ChatStreamProxy(WithRequestID(context.Background(), "req-stream-latency"), translate.ChatRequest{
		Model: "glm-5.2", Stream: true, Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer result.Response.Body.Close()
	_, _ = io.Copy(io.Discard, result.Response.Body)
	if result.TTFBMs < 150 {
		t.Fatalf("total TTFB = %dms, want >=150ms including failed attempt", result.TTFBMs)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(attempts) < 2 {
		t.Fatalf("attempts = %+v, want failover pair", attempts)
	}
	var okAttempt *accounts.RequestAttempt
	for i := range attempts {
		if attempts[i].Status == accounts.AttemptStatusOK {
			okAttempt = &attempts[i]
		}
	}
	if okAttempt == nil || okAttempt.LatencyMs == nil {
		t.Fatalf("missing successful attempt in %+v", attempts)
	}
	if *okAttempt.LatencyMs >= 120 {
		t.Fatalf("second attempt latency = %dms, must not include the first attempt's delay", *okAttempt.LatencyMs)
	}
}

func TestWorkerTransportFailureDoesNotCoolAccount(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closed.URL
	closed.Close()
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"model":"glm-5.2","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{"source":"upstream"}}`)
	}))
	defer healthy.Close()

	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a-closed", URL: closedURL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{"glm-5.2"}})
	pool.Upsert(Item{ID: "b-healthy", URL: healthy.URL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{"glm-5.2"}})
	ex := NewChatExecutor(pool, "")
	result, err := ex.ChatNonStream(context.Background(), translate.ChatRequest{
		Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "", "")
	if err != nil || result.AccountID != "b-healthy" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	item, _ := pool.ByID("a-closed")
	if !item.DownUntil.IsZero() || len(item.ModelDownUntil) != 0 {
		t.Fatalf("transport failure cooled account: down=%v models=%v", item.DownUntil, item.ModelDownUntil)
	}

	// Stream path must classify transport failures the same way.
	streamHealthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer streamHealthy.Close()
	pool2 := NewPool(nil, nil)
	pool2.Upsert(Item{ID: "a-closed", URL: closedURL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{"glm-5.2"}})
	pool2.Upsert(Item{ID: "b-healthy", URL: streamHealthy.URL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{"glm-5.2"}})
	ex2 := NewChatExecutor(pool2, "")
	ex2.StreamFirstByte = 2 * time.Second
	ex2.StreamIdle = 2 * time.Second
	streamed, err := ex2.ChatStreamProxy(context.Background(), translate.ChatRequest{
		Model: "glm-5.2", Stream: true, Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "", "")
	if err != nil || streamed.AccountID != "b-healthy" {
		t.Fatalf("stream result=%+v err=%v", streamed, err)
	}
	streamed.Response.Body.Close()
	item2, _ := pool2.ByID("a-closed")
	if !item2.DownUntil.IsZero() || len(item2.ModelDownUntil) != 0 {
		t.Fatalf("stream transport failure cooled account: down=%v models=%v", item2.DownUntil, item2.ModelDownUntil)
	}

	// A single-account route with the budget exhausted must terminate with the
	// classified transport error instead of cooling the account.
	single := NewPool(nil, nil)
	single.Upsert(Item{ID: "only", URL: closedURL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{"glm-5.2"}})
	ex3 := NewChatExecutor(single, "")
	ex3.MaxAttempts = 1
	_, err = ex3.ChatNonStream(context.Background(), translate.ChatRequest{
		Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "", "")
	var execution *ExecutionError
	if !errors.As(err, &execution) || execution.Classified.Code != "upstream_unreachable" {
		t.Fatalf("single account err = %v", err)
	}
	only, _ := single.ByID("only")
	if !only.DownUntil.IsZero() || len(only.ModelDownUntil) != 0 {
		t.Fatalf("budget-exhausted transport failure cooled account: down=%v models=%v", only.DownUntil, only.ModelDownUntil)
	}
}

func TestWorkerNonStreamClientCancelDoesNotCoolOrFailover(t *testing.T) {
	hit := make(chan struct{}, 1)
	release := make(chan struct{})
	defer close(release)
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		hit <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer blocked.Close()
	var secondHits atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		secondHits.Add(1)
		_, _ = io.WriteString(w, `{"model":"glm-5.2","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer second.Close()

	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a-blocked", URL: blocked.URL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{"glm-5.2"}})
	pool.Upsert(Item{ID: "b-second", URL: second.URL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{"glm-5.2"}})
	ex := NewChatExecutor(pool, "")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := ex.ChatNonStream(ctx, translate.ChatRequest{
			Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
		}, "", "")
		done <- err
	}()
	select {
	case <-hit:
	case <-time.After(2 * time.Second):
		t.Fatal("blocked worker was not called")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled request unexpectedly succeeded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled request did not return")
	}
	if secondHits.Load() != 0 {
		t.Fatalf("client cancellation failed over to another account: hits=%d", secondHits.Load())
	}
	item, _ := pool.ByID("a-blocked")
	if !item.DownUntil.IsZero() || len(item.ModelDownUntil) != 0 || item.LastKind != "" {
		t.Fatalf("client cancellation mutated account: %+v", item)
	}
}

func TestSessionAffinityDeterministicClockAndConcurrency(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	affinity := NewSessionAffinity(time.Minute, 2)
	affinity.now = func() time.Time { return now }
	affinity.Bind("one", "a")
	affinity.Bind("two", "b")
	now = now.Add(30 * time.Second)
	if got, ok := affinity.Get("one"); !ok || got != "a" {
		t.Fatalf("one = %q %v", got, ok)
	}
	affinity.Bind("three", "c")
	if _, ok := affinity.Get("two"); ok {
		t.Fatal("least recently used binding should be evicted at capacity")
	}
	now = now.Add(31 * time.Second)
	if _, ok := affinity.Get("one"); ok {
		t.Fatal("binding should expire at TTL boundary")
	}
	if stats := affinity.Stats(); stats.Bindings != 1 || stats.Misses == 0 {
		t.Fatalf("stats = %+v", stats)
	}

	concurrent := NewSessionAffinity(time.Minute, 64)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				key := "session-" + string(rune('a'+(worker+j)%8))
				concurrent.Bind(key, "account-"+string(rune('a'+j%4)))
				_, _ = concurrent.Get(key)
				if j%11 == 0 {
					concurrent.Forget(key)
				}
				if j%17 == 0 {
					concurrent.RecordEscape("test")
					_ = concurrent.Stats()
				}
			}
		}(i)
	}
	wg.Wait()
	if stats := concurrent.Stats(); stats.Bindings > 64 {
		t.Fatalf("capacity exceeded: %+v", stats)
	}
}

func TestSessionKeyNamespaceAndStickyRegionMismatch(t *testing.T) {
	req := translate.ChatRequest{Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}}
	keyA := auth.KeyIdentity(accounts.APIKey{ID: "key-a", Enabled: true})
	keyB := auth.KeyIdentity(accounts.APIKey{ID: "key-b", Enabled: true})
	consoleKey := sessionKeyFor("conv-1", "", auth.ConsoleIdentity(), req)
	aKey := sessionKeyFor("conv-1", "", keyA, req)
	bKey := sessionKeyFor("conv-1", "", keyB, req)
	if consoleKey == "" || consoleKey == aKey || aKey == bKey {
		t.Fatalf("session keys must isolate namespaces: console=%q a=%q b=%q", consoleKey, aKey, bKey)
	}
	native, err := translate.ParseNativeResponses([]byte(`{"model":"codex/gpt-5.5","input":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if NativeSessionKeyFor(native, keyA) == NativeSessionKeyFor(native, keyB) || NativeSessionKeyFor(native, keyA) == "" {
		t.Fatal("native Responses session key must isolate API key namespaces")
	}
	contentA := resolveSessionKey(auth.WithIdentity(context.Background(), keyA), req)
	contentB := resolveSessionKey(auth.WithIdentity(context.Background(), keyB), req)
	contentConsole := resolveSessionKey(context.Background(), req)
	if contentA == "" || contentA == contentB || contentA == contentConsole {
		t.Fatalf("content-seed fallback must isolate namespaces: a=%q b=%q console=%q", contentA, contentB, contentConsole)
	}

	server := func(id string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"model":"glm-5.2","choices":[{"message":{"content":"`+id+`"},"finish_reason":"stop"}],"usage":{"source":"upstream"}}`)
		}))
	}
	globalSrv := server("global")
	defer globalSrv.Close()
	cnSrv := server("cn")
	defer cnSrv.Close()
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a-global", URL: globalSrv.URL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{"glm-5.2"}})
	pool.Upsert(Item{ID: "z-cn", URL: cnSrv.URL, Provider: "qoder", Region: "cn", Runtime: "child_process", Models: []string{"glm-5.2"}})
	ex := NewChatExecutor(pool, "")
	ex.SessionAffinity.Bind("region-session", "a-global")
	ctx := WithRegionFilter(WithSessionKey(context.Background(), "region-session"), "cn")
	result, err := ex.ChatNonStream(ctx, req, "", "")
	if err != nil || result.AccountID != "z-cn" || result.Routing != routingPool {
		t.Fatalf("region-mismatched sticky result = %+v err=%v", result, err)
	}
	if reason := ex.SessionAffinity.Stats().LastEscapeReason; reason != "region_mismatch" {
		t.Fatalf("escape reason = %q, want region_mismatch", reason)
	}
}

func TestClassifyCanceledDoesNotFailOverInProcess(t *testing.T) {
	var hits atomic.Int32
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "qoder", Chat: fakeInProcessChatFunc(func(context.Context, string, translate.ChatRequest) (providers.ChatOutcome, error) {
		hits.Add(1)
		return providers.ChatOutcome{}, &providers.Error{Kind: KindCanceled, Status: 499, Message: "canceled by upstream"}
	})})
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a", Provider: "qoder", Region: "global", Runtime: "in_process", Models: []string{"glm-5.2"}})
	pool.Upsert(Item{ID: "b", Provider: "qoder", Region: "global", Runtime: "in_process", Models: []string{"glm-5.2"}})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	_, err := ex.ChatNonStream(context.Background(), translate.ChatRequest{
		Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}, "", "")
	var execution *ExecutionError
	if !errors.As(err, &execution) || execution.Classified.Kind != KindCanceled || execution.Classified.Status != 499 {
		t.Fatalf("err = %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("canceled in-process error failed over: hits=%d", hits.Load())
	}
	for _, id := range []string{"a", "b"} {
		item, _ := pool.ByID(id)
		if !item.DownUntil.IsZero() || len(item.ModelDownUntil) != 0 {
			t.Fatalf("account %s cooled by canceled error: down=%v models=%v", id, item.DownUntil, item.ModelDownUntil)
		}
	}
}

type fakeInProcessChatFunc func(context.Context, string, translate.ChatRequest) (providers.ChatOutcome, error)

func (f fakeInProcessChatFunc) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	return f(ctx, accountID, req)
}

func (f fakeInProcessChatFunc) ChatStream(context.Context, string, translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	return nil, providers.ResolvedChat{}, providers.ErrUnsupported
}

func TestInProcessStreamCarriesDefaultUsageSource(t *testing.T) {
	for _, test := range []struct {
		name       string
		estimate   bool
		wantSource string
	}{
		{name: "upstream adapter", estimate: false, wantSource: "upstream"},
		{name: "local estimate adapter", estimate: true, wantSource: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			registry := providers.NewRegistry()
			registry.Register(providers.Adapter{
				ID: "workbuddy", Chat: &guardFakeChat{}, LocalUsageEstimate: test.estimate,
			})
			pool := NewPool(nil, nil)
			pool.Upsert(Item{ID: "wb", Provider: "workbuddy", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})
			ex := NewChatExecutor(pool, "")
			ex.Providers = registry
			result, err := ex.ChatStreamProxy(context.Background(), translate.ChatRequest{Model: "m"}, "", "workbuddy")
			if err != nil {
				t.Fatal(err)
			}
			defer result.Response.Body.Close()
			if result.UsageSource != test.wantSource {
				t.Fatalf("UsageSource = %q, want %q", result.UsageSource, test.wantSource)
			}
		})
	}
}

type fakeInProcessStreamFunc func(context.Context, string, translate.ChatRequest) (*http.Response, providers.ResolvedChat, error)

func (f fakeInProcessStreamFunc) ChatNonStream(context.Context, string, translate.ChatRequest) (providers.ChatOutcome, error) {
	return providers.ChatOutcome{}, providers.ErrUnsupported
}

func (f fakeInProcessStreamFunc) ChatStream(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	return f(ctx, accountID, req)
}

func TestInProcessTerminalAttemptStatusIsError(t *testing.T) {
	rateLimit := &providers.Error{Kind: accounts.KindRateLimit, Status: http.StatusTooManyRequests, Message: "rate limited"}

	t.Run("non-stream single account", func(t *testing.T) {
		registry := providers.NewRegistry()
		registry.Register(providers.Adapter{ID: "workbuddy", Chat: fakeInProcessChatFunc(func(context.Context, string, translate.ChatRequest) (providers.ChatOutcome, error) {
			return providers.ChatOutcome{}, rateLimit
		})})
		pool := NewPool(nil, nil)
		pool.Upsert(Item{ID: "a", Provider: "workbuddy", Runtime: string(providers.RuntimeInProcess), Models: []string{"glm-5.2"}})
		ex := NewChatExecutor(pool, "")
		ex.Providers = registry
		var attempts []accounts.RequestAttempt
		ex.OnAttempt = func(attempt accounts.RequestAttempt) { attempts = append(attempts, attempt) }
		if _, err := ex.ChatNonStream(WithRequestID(context.Background(), "req-terminal"), translate.ChatRequest{Model: "glm-5.2"}, "", ""); err == nil {
			t.Fatal("expected terminal rate_limit error")
		}
		if len(attempts) != 1 || attempts[0].Status != accounts.AttemptStatusError || attempts[0].ErrorKind != accounts.KindRateLimit {
			t.Fatalf("attempts = %+v, want single terminal error", attempts)
		}
	})

	t.Run("stream single account", func(t *testing.T) {
		registry := providers.NewRegistry()
		registry.Register(providers.Adapter{ID: "workbuddy", Chat: fakeInProcessStreamFunc(func(context.Context, string, translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
			return nil, providers.ResolvedChat{}, rateLimit
		})})
		pool := NewPool(nil, nil)
		pool.Upsert(Item{ID: "a", Provider: "workbuddy", Runtime: string(providers.RuntimeInProcess), Models: []string{"glm-5.2"}})
		ex := NewChatExecutor(pool, "")
		ex.Providers = registry
		ex.StreamFirstByte = time.Second
		ex.StreamIdle = time.Second
		var attempts []accounts.RequestAttempt
		ex.OnAttempt = func(attempt accounts.RequestAttempt) { attempts = append(attempts, attempt) }
		if _, err := ex.ChatStreamProxy(WithRequestID(context.Background(), "req-terminal-stream"), translate.ChatRequest{Model: "glm-5.2", Stream: true}, "", ""); err == nil {
			t.Fatal("expected terminal stream rate_limit error")
		}
		if len(attempts) != 1 || attempts[0].Status != accounts.AttemptStatusError || attempts[0].ErrorKind != accounts.KindRateLimit {
			t.Fatalf("attempts = %+v, want single terminal error", attempts)
		}
	})

	t.Run("failover keeps failover status on first attempt", func(t *testing.T) {
		registry := providers.NewRegistry()
		registry.Register(providers.Adapter{ID: "workbuddy", Chat: fakeInProcessChatFunc(func(_ context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
			if accountID == "a" {
				return providers.ChatOutcome{}, rateLimit
			}
			return providers.ChatOutcome{Model: req.Model, Content: "ok", FinishReason: "stop"}, nil
		})})
		pool := NewPool(nil, nil)
		pool.Upsert(Item{ID: "a", Provider: "workbuddy", Runtime: string(providers.RuntimeInProcess), Models: []string{"glm-5.2"}})
		pool.Upsert(Item{ID: "b", Provider: "workbuddy", Runtime: string(providers.RuntimeInProcess), Models: []string{"glm-5.2"}})
		ex := NewChatExecutor(pool, "")
		ex.Providers = registry
		var attempts []accounts.RequestAttempt
		ex.OnAttempt = func(attempt accounts.RequestAttempt) { attempts = append(attempts, attempt) }
		result, err := ex.ChatNonStream(WithRequestID(context.Background(), "req-failover"), translate.ChatRequest{Model: "glm-5.2"}, "", "")
		if err != nil || result.AccountID != "b" {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		if len(attempts) != 2 ||
			attempts[0].Status != accounts.AttemptStatusFailover || attempts[0].ErrorKind != accounts.KindRateLimit ||
			attempts[1].Status != accounts.AttemptStatusOK {
			t.Fatalf("attempts = %+v", attempts)
		}
	})
}

func TestInProcessCanceledAttemptRecordsErrorKindCanceled(t *testing.T) {
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: fakeInProcessChatFunc(func(ctx context.Context, _ string, _ translate.ChatRequest) (providers.ChatOutcome, error) {
		<-ctx.Done()
		return providers.ChatOutcome{}, ctx.Err()
	})})
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a", Provider: "workbuddy", Runtime: string(providers.RuntimeInProcess), Models: []string{"glm-5.2"}})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	var attempts []accounts.RequestAttempt
	ex.OnAttempt = func(attempt accounts.RequestAttempt) { attempts = append(attempts, attempt) }
	ctx, cancel := context.WithCancel(WithRequestID(context.Background(), "req-canceled"))
	cancel()
	if _, err := ex.ChatNonStream(ctx, translate.ChatRequest{Model: "glm-5.2"}, "", ""); err == nil {
		t.Fatal("expected canceled request error")
	}
	if len(attempts) != 1 || attempts[0].Status != accounts.AttemptStatusError || attempts[0].ErrorKind != accounts.KindCanceled {
		t.Fatalf("attempts = %+v, want canceled error attempt", attempts)
	}
}

func TestClassifyCanceledHeaderMessageRedaction(t *testing.T) {
	got := ClassifyError(ClassifyUpstreamBody(499, `{"error":{"message":"canceled Bearer sk-live-ABCDEFGHijklmnop"}}`))
	if got.Kind != KindCanceled || strings.Contains(got.Message, "sk-live") {
		t.Fatalf("canceled redaction = %+v", got)
	}
}
