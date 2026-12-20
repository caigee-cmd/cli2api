package trae

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type cumulativeTurn struct {
	prompt     int
	completion int
	cacheRead  int
	cacheWrite int
	credits    float64
}

type cumulativeSessionState struct {
	totals sessionUsageTotals
	turn   int
}

type cumulativeBackend struct {
	mu           sync.Mutex
	sessions     map[string]*cumulativeSessionState
	history      sessionUsageTotals
	turns        []cumulativeTurn
	billing      func(call int, sessionID string, current sessionUsageTotals) (sessionUsageTotals, bool)
	billingCalls int
}

func (b *cumulativeBackend) setBilling(fn func(call int, sessionID string, current sessionUsageTotals) (sessionUsageTotals, bool)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.billing = fn
}

func (b *cumulativeBackend) calls() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.billingCalls
}

func (b *cumulativeBackend) handler(t *testing.T) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathModels:
			_ = json.NewEncoder(w).Encode(map[string]any{"config_info_list": []map[string]any{{
				"config_name": "deepseek-v4.1-flash", "display_config": map[string]any{"display_name": "DS"},
			}}})
		case pathChat:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			sid, _ := body["session_id"].(string)
			if strings.TrimSpace(sid) == "" {
				t.Errorf("chat request missing session_id")
				http.Error(w, "missing session", http.StatusBadRequest)
				return
			}
			b.mu.Lock()
			if b.sessions == nil {
				b.sessions = map[string]*cumulativeSessionState{}
			}
			st := b.sessions[sid]
			if st == nil {
				st = &cumulativeSessionState{totals: b.history}
				b.sessions[sid] = st
			}
			if st.turn >= len(b.turns) {
				b.mu.Unlock()
				t.Errorf("unexpected chat turn %d for session %s", st.turn, sid)
				http.Error(w, "no turn", http.StatusInternalServerError)
				return
			}
			turn := b.turns[st.turn]
			st.turn++
			st.totals.input += int64(turn.prompt)
			st.totals.output += int64(turn.completion)
			st.totals.cacheRead += int64(turn.cacheRead)
			st.totals.cacheWrite += int64(turn.cacheWrite)
			if turn.credits != 0 || st.totals.hasCredits {
				st.totals.credits += turn.credits
				st.totals.hasCredits = true
			}
			b.mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, cacheTestSSE(sid, "deepseek-v4.1-flash", cacheTestZeroUsage(turn.prompt, turn.completion)))
		case pathSessionUsage:
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			sid := body["session_id"]
			b.mu.Lock()
			current := sessionUsageTotals{}
			if st := b.sessions[sid]; st != nil {
				current = st.totals
			}
			b.billingCalls++
			call := b.billingCalls
			fn := b.billing
			b.mu.Unlock()
			if fn != nil {
				if override, ok := fn(call, sid, current); ok {
					current = override
				}
			}
			w.Header().Set("Content-Type", "application/json")
			var credits *float64
			if current.hasCredits {
				value := current.credits
				credits = &value
			}
			_, _ = io.WriteString(w, cacheTestBillingJSONCredits(sid, int(current.input), int(current.output), int(current.cacheRead), int(current.cacheWrite), credits))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
}

func newCumulativeClient(t *testing.T, backend *cumulativeBackend) *Client {
	t.Helper()
	client, store := newTestClient(t, backend.handler(t))
	store.items = map[string][]byte{"acc1": cacheTestPayload(t)}
	return client
}

func tuneCumulativeTimeouts(client *Client) {
	client.cacheEnrichTotalTimeout = 500 * time.Millisecond
	client.cacheEnrichAttemptTimeout = 200 * time.Millisecond
	client.cacheEnrichRetryDelays = []time.Duration{time.Millisecond}
}

func runCumulativeChat(t *testing.T, client *Client, conversation string) providers.ChatOutcome {
	t.Helper()
	ctx := context.Background()
	if conversation != "" {
		ctx = providers.WithConversation(ctx, conversation)
	}
	out, err := client.ChatNonStream(ctx, "acc1", translate.ChatRequest{Model: "deepseek-v4.1-flash"})
	if err != nil {
		t.Fatalf("chat failed: %v", err)
	}
	return out
}

func assertFallbackOutcome(t *testing.T, out providers.ChatOutcome) {
	t.Helper()
	if out.UsageSource != "upstream" {
		t.Fatalf("usage source = %q, want upstream", out.UsageSource)
	}
	if out.CacheReadTokens == nil || *out.CacheReadTokens != 0 {
		t.Fatalf("cache read = %v, want 0", out.CacheReadTokens)
	}
	if out.CacheWriteTokens == nil || *out.CacheWriteTokens != 0 {
		t.Fatalf("cache write = %v, want 0", out.CacheWriteTokens)
	}
}

func assertEnrichedOutcome(t *testing.T, out providers.ChatOutcome, wantRead, wantWrite int) {
	t.Helper()
	if out.UsageSource != sessionUsageSource {
		t.Fatalf("usage source = %q, want %q", out.UsageSource, sessionUsageSource)
	}
	if out.CacheReadTokens == nil || *out.CacheReadTokens != wantRead {
		t.Fatalf("cache read = %v, want %d", out.CacheReadTokens, wantRead)
	}
	if out.CacheWriteTokens == nil || *out.CacheWriteTokens != wantWrite {
		t.Fatalf("cache write = %v, want %d", out.CacheWriteTokens, wantWrite)
	}
}

func assertCredits(t *testing.T, out providers.ChatOutcome, want float64) {
	t.Helper()
	if out.Credits == nil {
		t.Fatalf("credits = nil, want %v", want)
	}
	if *out.Credits != want {
		t.Fatalf("credits = %v, want %v", *out.Credits, want)
	}
}

func assertNoCredits(t *testing.T, out providers.ChatOutcome) {
	t.Helper()
	if out.Credits != nil {
		t.Fatalf("credits = %v, want nil", *out.Credits)
	}
}

func TestTraeCacheEnrichCumulativeFirstSeenFallbackThenDelta(t *testing.T) {
	backend := &cumulativeBackend{
		history: sessionUsageTotals{input: 5000, output: 200, cacheRead: 4000, cacheWrite: 100, credits: 1.5, hasCredits: true},
		turns: []cumulativeTurn{
			{prompt: 1000, completion: 50, cacheRead: 900, cacheWrite: 10, credits: 0.12},
			{prompt: 1200, completion: 60, cacheRead: 1100, cacheWrite: 5, credits: 0.08},
			{prompt: 1300, completion: 70, cacheRead: 1000, cacheWrite: 0, credits: 0.05},
		},
	}
	client := newCumulativeClient(t, backend)
	tuneCumulativeTimeouts(client)

	first := runCumulativeChat(t, client, "conv-cumulative")
	assertFallbackOutcome(t, first)
	assertNoCredits(t, first)
	if backend.calls() != defaultCacheEnrichAttempts {
		t.Fatalf("billing calls after first request = %d, want %d retry attempts", backend.calls(), defaultCacheEnrichAttempts)
	}

	second := runCumulativeChat(t, client, "conv-cumulative")
	assertEnrichedOutcome(t, second, 1100, 5)
	assertCredits(t, second, 0.08)

	third := runCumulativeChat(t, client, "conv-cumulative")
	assertEnrichedOutcome(t, third, 1000, 0)
	assertCredits(t, third, 0.05)

	wantCalls := defaultCacheEnrichAttempts + 2
	if backend.calls() != wantCalls {
		t.Fatalf("billing calls = %d, want %d", backend.calls(), wantCalls)
	}
}

func TestTraeCacheEnrichCumulativeLaggingBillingRetry(t *testing.T) {
	backend := &cumulativeBackend{
		turns: []cumulativeTurn{
			{prompt: 1000, completion: 50, cacheRead: 900, cacheWrite: 0},
			{prompt: 1100, completion: 60, cacheRead: 1000, cacheWrite: 10},
		},
	}
	var seenMu sync.Mutex
	seen := map[int64]int{}
	backend.setBilling(func(call int, sessionID string, current sessionUsageTotals) (sessionUsageTotals, bool) {
		// Second request: first attempt still returns the previous cumulative
		// total (unchanged), the retry sees the settled total.
		if current.input == 2100 {
			seenMu.Lock()
			seen[current.input]++
			attempt := seen[current.input]
			seenMu.Unlock()
			if attempt == 1 {
				return sessionUsageTotals{input: 1000, output: 50, cacheRead: 900, cacheWrite: 0}, true
			}
		}
		return current, false
	})
	client := newCumulativeClient(t, backend)
	tuneCumulativeTimeouts(client)

	first := runCumulativeChat(t, client, "conv-lagging")
	assertEnrichedOutcome(t, first, 900, 0)

	second := runCumulativeChat(t, client, "conv-lagging")
	assertEnrichedOutcome(t, second, 1000, 10)
	if backend.calls() != 3 {
		t.Fatalf("billing calls = %d, want 3 (1 + 2 attempts)", backend.calls())
	}
}

func TestTraeCacheEnrichCumulativeUnchangedRetryExhaustedThenRealigns(t *testing.T) {
	staleFirst := sessionUsageTotals{input: 1000, output: 50, cacheRead: 900, cacheWrite: 0}
	backend := &cumulativeBackend{
		turns: []cumulativeTurn{
			{prompt: 1000, completion: 50, cacheRead: 900, cacheWrite: 0},
			{prompt: 1100, completion: 60, cacheRead: 1000, cacheWrite: 5},
			{prompt: 1200, completion: 70, cacheRead: 1100, cacheWrite: 0},
			{prompt: 1300, completion: 80, cacheRead: 1200, cacheWrite: 10},
		},
	}
	backend.setBilling(func(call int, sessionID string, current sessionUsageTotals) (sessionUsageTotals, bool) {
		// Request 2's billing row stays stuck on request 1's totals for every
		// retry. Request 3 then catches up with requests 2+3 merged, which
		// must fail closed and realign the baseline instead of misattributing.
		if current.input == 2100 {
			return staleFirst, true
		}
		return current, false
	})
	client := newCumulativeClient(t, backend)
	tuneCumulativeTimeouts(client)

	first := runCumulativeChat(t, client, "conv-unchanged")
	assertEnrichedOutcome(t, first, 900, 0)

	second := runCumulativeChat(t, client, "conv-unchanged")
	assertFallbackOutcome(t, second)

	third := runCumulativeChat(t, client, "conv-unchanged")
	assertFallbackOutcome(t, third)

	fourth := runCumulativeChat(t, client, "conv-unchanged")
	assertEnrichedOutcome(t, fourth, 1200, 10)

	if backend.calls() != 8 {
		t.Fatalf("billing calls = %d, want 8 (1 + 3 + 3 + 1)", backend.calls())
	}
}

func TestTraeCacheEnrichCumulativeInvalidDeltaCacheFallbackAndRealigns(t *testing.T) {
	backend := &cumulativeBackend{
		turns: []cumulativeTurn{
			{prompt: 1000, completion: 50, cacheRead: 0, cacheWrite: 0},
			// Cumulative bill stays internally consistent (1500 <= 2000) but
			// the delta cache read (1500) exceeds this request's input delta.
			{prompt: 1000, completion: 60, cacheRead: 1500, cacheWrite: 0},
			{prompt: 1200, completion: 70, cacheRead: 1100, cacheWrite: 5},
		},
	}
	client := newCumulativeClient(t, backend)
	tuneCumulativeTimeouts(client)

	first := runCumulativeChat(t, client, "conv-invalid-cache")
	assertEnrichedOutcome(t, first, 0, 0)

	second := runCumulativeChat(t, client, "conv-invalid-cache")
	assertFallbackOutcome(t, second)

	third := runCumulativeChat(t, client, "conv-invalid-cache")
	assertEnrichedOutcome(t, third, 1100, 5)

	if backend.calls() != 5 {
		t.Fatalf("billing calls = %d, want 5 (1 + 3 + 1)", backend.calls())
	}
}

func TestEvaluateSessionUsageBillCumulativeDelta(t *testing.T) {
	prev := &sessionUsageTotals{input: 1000, output: 50, cacheRead: 900, cacheWrite: 0}
	cases := []struct {
		name       string
		prev       *sessionUsageTotals
		bill       sessionUsageBill
		prompt     int
		completion int
		wantOK     bool
		wantRead   int
		wantWrite  int
		wantReason string
		wantDetail string
		wantMode   string
		wantDelta  *sessionUsageTotals
	}{
		{
			name:   "first seen exact match",
			bill:   sessionUsageBill{input: 1000, output: 50, cacheRead: 900, cacheWrite: 10, hasCacheWrite: true},
			prompt: 1000, completion: 50, wantOK: true, wantRead: 900, wantWrite: 10, wantMode: "per_request",
		},
		{
			name:   "first seen cumulative mismatch",
			bill:   sessionUsageBill{input: 1500, output: 60, cacheRead: 1200, cacheWrite: 0},
			prompt: 1000, completion: 50, wantReason: cacheEnrichReasonTokenMismatch,
			wantDetail: "both", wantMode: "per_request",
		},
		{
			name:   "first seen negative cache read",
			bill:   sessionUsageBill{input: 1000, output: 50, cacheRead: -1, cacheWrite: 0},
			prompt: 1000, completion: 50, wantReason: cacheEnrichReasonInvalidValues,
			wantDetail: "cache_read_token", wantMode: "per_request",
		},
		{
			name:   "first seen cache read over input",
			bill:   sessionUsageBill{input: 1000, output: 50, cacheRead: 1001, cacheWrite: 0},
			prompt: 1000, completion: 50, wantReason: cacheEnrichReasonInvalidValues,
			wantDetail: "cache_read_token", wantMode: "per_request",
		},
		{
			name:   "first seen negative cache write",
			bill:   sessionUsageBill{input: 1000, output: 50, cacheRead: 900, cacheWrite: -1, hasCacheWrite: true},
			prompt: 1000, completion: 50, wantReason: cacheEnrichReasonInvalidValues,
			wantDetail: "cache_write_token", wantMode: "per_request",
		},
		{
			name:   "delta success",
			prev:   prev,
			bill:   sessionUsageBill{input: 2000, output: 110, cacheRead: 1900, cacheWrite: 5, hasCacheWrite: true},
			prompt: 1000, completion: 60, wantOK: true, wantRead: 1000, wantWrite: 5, wantMode: "delta",
			wantDelta: &sessionUsageTotals{input: 1000, output: 60, cacheRead: 1000, cacheWrite: 5},
		},
		{
			name:   "delta input mismatch",
			prev:   prev,
			bill:   sessionUsageBill{input: 2200, output: 110, cacheRead: 1900, cacheWrite: 0},
			prompt: 1000, completion: 60, wantReason: cacheEnrichReasonTokenMismatch,
			wantDetail: "input", wantMode: "delta",
			wantDelta: &sessionUsageTotals{input: 1200, output: 60, cacheRead: 1000, cacheWrite: 0},
		},
		{
			name:   "delta output mismatch",
			prev:   prev,
			bill:   sessionUsageBill{input: 2000, output: 120, cacheRead: 1900, cacheWrite: 0},
			prompt: 1000, completion: 60, wantReason: cacheEnrichReasonTokenMismatch,
			wantDetail: "output", wantMode: "delta",
			wantDelta: &sessionUsageTotals{input: 1000, output: 70, cacheRead: 1000, cacheWrite: 0},
		},
		{
			name:   "delta both mismatch",
			prev:   prev,
			bill:   sessionUsageBill{input: 2200, output: 120, cacheRead: 1900, cacheWrite: 0},
			prompt: 1000, completion: 60, wantReason: cacheEnrichReasonTokenMismatch,
			wantDetail: "both", wantMode: "delta",
			wantDelta: &sessionUsageTotals{input: 1200, output: 70, cacheRead: 1000, cacheWrite: 0},
		},
		{
			name:   "unchanged cumulative",
			prev:   prev,
			bill:   sessionUsageBill{input: 1000, output: 50, cacheRead: 900, cacheWrite: 0},
			prompt: 1000, completion: 60, wantReason: cacheEnrichReasonTokenMismatch,
			wantDetail: "both", wantMode: "delta",
			wantDelta: &sessionUsageTotals{input: 0, output: 0, cacheRead: 0, cacheWrite: 0},
		},
		{
			name:   "negative cache read delta",
			prev:   prev,
			bill:   sessionUsageBill{input: 2000, output: 110, cacheRead: 800, cacheWrite: 0},
			prompt: 1000, completion: 60, wantReason: cacheEnrichReasonInvalidValues,
			wantDetail: "cache_read_token", wantMode: "delta",
			wantDelta: &sessionUsageTotals{input: 1000, output: 60, cacheRead: -100, cacheWrite: 0},
		},
		{
			name:   "cache read delta over input",
			prev:   &sessionUsageTotals{input: 1000, output: 50, cacheRead: 0, cacheWrite: 0},
			bill:   sessionUsageBill{input: 2000, output: 110, cacheRead: 1500, cacheWrite: 0},
			prompt: 1000, completion: 60, wantReason: cacheEnrichReasonInvalidValues,
			wantDetail: "cache_read_token", wantMode: "delta",
			wantDelta: &sessionUsageTotals{input: 1000, output: 60, cacheRead: 1500, cacheWrite: 0},
		},
		{
			name:   "negative cache write delta",
			prev:   &sessionUsageTotals{input: 1000, output: 50, cacheRead: 900, cacheWrite: 10},
			bill:   sessionUsageBill{input: 2000, output: 110, cacheRead: 1900, cacheWrite: 5, hasCacheWrite: true},
			prompt: 1000, completion: 60, wantReason: cacheEnrichReasonInvalidValues,
			wantDetail: "cache_write_token", wantMode: "delta",
			wantDelta: &sessionUsageTotals{input: 1000, output: 60, cacheRead: 1000, cacheWrite: -5},
		},
		{
			name:   "cache write delta over input",
			prev:   &sessionUsageTotals{input: 1000, output: 50, cacheRead: 900, cacheWrite: 0},
			bill:   sessionUsageBill{input: 2000, output: 110, cacheRead: 1900, cacheWrite: 1500, hasCacheWrite: true},
			prompt: 1000, completion: 60, wantReason: cacheEnrichReasonInvalidValues,
			wantDetail: "cache_write_token", wantMode: "delta",
			wantDelta: &sessionUsageTotals{input: 1000, output: 60, cacheRead: 1000, cacheWrite: 1500},
		},
		{
			name:   "negative bill input",
			prev:   prev,
			bill:   sessionUsageBill{input: -1, output: 110, cacheRead: 0, cacheWrite: 0},
			prompt: 1000, completion: 60, wantReason: cacheEnrichReasonInvalidValues,
			wantDetail: "input_token", wantMode: "delta",
		},
		{
			name:   "negative bill cache read no overflow",
			prev:   prev,
			bill:   sessionUsageBill{input: 2000, output: 110, cacheRead: -1 << 63, cacheWrite: 0},
			prompt: 1000, completion: 60, wantReason: cacheEnrichReasonInvalidValues,
			wantDetail: "cache_read_token", wantMode: "delta",
		},
		{
			name:   "negative bill cache write no overflow",
			prev:   &sessionUsageTotals{input: 1000, output: 50, cacheRead: 900, cacheWrite: 10},
			bill:   sessionUsageBill{input: 2000, output: 110, cacheRead: 1900, cacheWrite: -1 << 63, hasCacheWrite: true},
			prompt: 1000, completion: 60, wantReason: cacheEnrichReasonInvalidValues,
			wantDetail: "cache_write_token", wantMode: "delta",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eval := evaluateSessionUsageBill(tc.prev, tc.bill, tc.prompt, tc.completion)
			if eval.ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (eval=%+v)", eval.ok, tc.wantOK, eval)
			}
			if eval.mode != tc.wantMode {
				t.Fatalf("mode = %q, want %q", eval.mode, tc.wantMode)
			}
			if tc.wantOK {
				if eval.tokens.Read != tc.wantRead || eval.tokens.Write != tc.wantWrite {
					t.Fatalf("tokens = %+v, want read=%d write=%d", eval.tokens, tc.wantRead, tc.wantWrite)
				}
			} else {
				if eval.reason != tc.wantReason || eval.detail != tc.wantDetail {
					t.Fatalf("reason/detail = %s/%s, want %s/%s", eval.reason, eval.detail, tc.wantReason, tc.wantDetail)
				}
			}
			if tc.wantDelta != nil {
				if !eval.hasDelta || eval.delta != *tc.wantDelta {
					t.Fatalf("delta = %+v (has=%v), want %+v", eval.delta, eval.hasDelta, *tc.wantDelta)
				}
			}
		})
	}
}

func TestSessionUsageCacheBoundsTTLAndLocks(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cache := newSessionUsageCache()
	cache.now = func() time.Time { return now }
	cache.maxEntries = 2
	cache.ttl = time.Hour

	cache.put("a", sessionUsageTotals{input: 1})
	now = now.Add(time.Second)
	cache.put("b", sessionUsageTotals{input: 2})
	now = now.Add(time.Second)
	cache.put("c", sessionUsageTotals{input: 3})

	if _, ok := cache.get("a"); ok {
		t.Fatal("oldest entry a must be evicted at maxEntries")
	}
	if _, ok := cache.get("b"); !ok {
		t.Fatal("entry b must remain")
	}
	if _, ok := cache.get("c"); !ok {
		t.Fatal("entry c must remain")
	}

	now = now.Add(2 * time.Hour)
	if _, ok := cache.get("b"); ok {
		t.Fatal("expired entry b must be dropped")
	}

	unlock, ok := cache.tryLock("same")
	if !ok {
		t.Fatal("first tryLock must succeed")
	}
	if _, ok := cache.tryLock("same"); ok {
		t.Fatal("concurrent tryLock for the same key must fail")
	}
	otherUnlock, ok := cache.tryLock("other")
	if !ok {
		t.Fatal("tryLock for a different key must succeed")
	}
	otherUnlock()
	unlock()
	againUnlock, ok := cache.tryLock("same")
	if !ok {
		t.Fatal("tryLock must succeed after unlock")
	}
	againUnlock()
}

func TestTraeCacheEnrichCumulativeConcurrentSessions(t *testing.T) {
	backend := &cumulativeBackend{
		history: sessionUsageTotals{input: 5000, output: 200, cacheRead: 4000, cacheWrite: 100},
		turns: []cumulativeTurn{
			{prompt: 1000, completion: 50, cacheRead: 900, cacheWrite: 10},
			{prompt: 1100, completion: 60, cacheRead: 1000, cacheWrite: 5},
		},
	}
	client := newCumulativeClient(t, backend)
	tuneCumulativeTimeouts(client)

	const workers = 4
	errCh := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx := providers.WithConversation(context.Background(), fmt.Sprintf("conv-parallel-%d", i))
			first, err := client.ChatNonStream(ctx, "acc1", translate.ChatRequest{Model: "deepseek-v4.1-flash"})
			if err != nil {
				errCh <- fmt.Errorf("worker %d first: %w", i, err)
				return
			}
			if first.UsageSource != "upstream" || first.CacheReadTokens == nil || *first.CacheReadTokens != 0 {
				errCh <- fmt.Errorf("worker %d first should fall back: %+v", i, first)
				return
			}
			second, err := client.ChatNonStream(ctx, "acc1", translate.ChatRequest{Model: "deepseek-v4.1-flash"})
			if err != nil {
				errCh <- fmt.Errorf("worker %d second: %w", i, err)
				return
			}
			if second.UsageSource != sessionUsageSource ||
				second.CacheReadTokens == nil || *second.CacheReadTokens != 1000 ||
				second.CacheWriteTokens == nil || *second.CacheWriteTokens != 5 {
				errCh <- fmt.Errorf("worker %d second not enriched: %+v", i, second)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	wantCalls := workers * (defaultCacheEnrichAttempts + 1)
	if backend.calls() != wantCalls {
		t.Fatalf("billing calls = %d, want %d", backend.calls(), wantCalls)
	}
}

func TestTraeCacheEnrichCumulativeConcurrentSameSessionSkipsSafely(t *testing.T) {
	var billingCalls int32
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	client, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathSessionUsage {
			t.Errorf("unexpected path %s", r.URL.Path)
			return
		}
		call := int(atomic.AddInt32(&billingCalls, 1))
		w.Header().Set("Content-Type", "application/json")
		switch call {
		case 1:
			_, _ = io.WriteString(w, cacheTestBillingJSON("sess-busy", 1000, 50, 900, 0))
		case 2:
			startedOnce.Do(func() { close(started) })
			<-release
			_, _ = io.WriteString(w, cacheTestBillingJSON("sess-busy", 2100, 110, 1900, 5))
		default:
			t.Errorf("unexpected billing call %d", call)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	client.cacheEnrichTotalTimeout = 500 * time.Millisecond
	client.cacheEnrichAttemptTimeout = 200 * time.Millisecond
	client.cacheEnrichRetryDelays = []time.Duration{time.Millisecond}

	credential := Credential{AccessToken: "at", UID: "u1", Domain: DomainCN}
	now := time.Unix(1700000000, 0)
	diagA, linesA := newCapturedCacheEnrichDiagnostics(&now)
	diagB, linesB := newCapturedCacheEnrichDiagnostics(&now)
	enricherA := client.newSessionUsageEnricher(context.Background(), client.http, credential, "acc1")
	enricherA.diag = diagA
	if tokens, ok := enricherA.enrich("sess-busy", 1000, 50); !ok || tokens.Read != 900 {
		t.Fatalf("baseline enrich = %+v ok=%v, want read=900", tokens, ok)
	}

	enricherB := client.newSessionUsageEnricher(context.Background(), client.http, credential, "acc1")
	enricherB.diag = diagB
	type result struct {
		tokens sessionCacheTokens
		ok     bool
	}
	doneA := make(chan result, 1)
	go func() {
		tokens, ok := enricherA.enrich("sess-busy", 1100, 60)
		doneA <- result{tokens: tokens, ok: ok}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first same-session enrichment did not reach billing")
	}

	startedB := time.Now()
	tokensB, okB := enricherB.enrich("sess-busy", 1200, 70)
	if okB {
		t.Fatalf("concurrent same-session enrichment must skip, got %+v", tokensB)
	}
	if time.Since(startedB) > 200*time.Millisecond {
		t.Fatalf("session_busy fallback took %s, want immediate", time.Since(startedB))
	}
	if atomic.LoadInt32(&billingCalls) != 2 {
		t.Fatalf("billing calls while busy = %d, want 2 (baseline + in-flight)", billingCalls)
	}
	if len(*linesB) != 1 || !strings.Contains((*linesB)[0], "reason=session_busy") {
		t.Fatalf("busy diagnostics = %v, want reason=session_busy", *linesB)
	}

	close(release)
	select {
	case res := <-doneA:
		if !res.ok || res.tokens.Read != 1000 || res.tokens.Write != 5 {
			t.Fatalf("in-flight enrichment = %+v ok=%v, want read=1000 write=5", res.tokens, res.ok)
		}
	case <-time.After(time.Second):
		t.Fatal("first same-session enrichment did not finish")
	}
	if len(*linesA) != 1 || !strings.Contains((*linesA)[0], "trae cache enrich: ok") {
		t.Fatalf("first enricher lines = %v, want throttled baseline ok line", *linesA)
	}
}

func TestTraeCacheEnrichCumulativeProcessRestart(t *testing.T) {
	backend := &cumulativeBackend{
		history: sessionUsageTotals{input: 5000, output: 200, cacheRead: 4000, cacheWrite: 100},
		turns: []cumulativeTurn{
			{prompt: 1000, completion: 50, cacheRead: 900, cacheWrite: 10},
			{prompt: 1200, completion: 60, cacheRead: 1100, cacheWrite: 5},
			{prompt: 1300, completion: 70, cacheRead: 1000, cacheWrite: 0},
			{prompt: 1400, completion: 80, cacheRead: 1200, cacheWrite: 10},
		},
	}
	client1 := newCumulativeClient(t, backend)
	tuneCumulativeTimeouts(client1)
	client2, store2 := newTestClient(t, backend.handler(t))
	store2.items = map[string][]byte{"acc1": cacheTestPayload(t)}
	tuneCumulativeTimeouts(client2)

	first := runCumulativeChat(t, client1, "conv-restart")
	assertFallbackOutcome(t, first)
	second := runCumulativeChat(t, client1, "conv-restart")
	assertEnrichedOutcome(t, second, 1100, 5)

	// Memory-only restart (no shared SecretWriter snapshot): the cache is
	// empty, so the first request after restart falls back and re-baselines.
	third := runCumulativeChat(t, client2, "conv-restart")
	assertFallbackOutcome(t, third)
	fourth := runCumulativeChat(t, client2, "conv-restart")
	assertEnrichedOutcome(t, fourth, 1200, 10)

	wantCalls := 2 * (defaultCacheEnrichAttempts + 1)
	if backend.calls() != wantCalls {
		t.Fatalf("billing calls = %d, want %d", backend.calls(), wantCalls)
	}
}

func TestTraeCacheEnrichCumulativeProcessRestartPersisted(t *testing.T) {
	backend := &cumulativeBackend{
		history: sessionUsageTotals{input: 5000, output: 200, cacheRead: 4000, cacheWrite: 100, credits: 2.0, hasCredits: true},
		turns: []cumulativeTurn{
			{prompt: 1000, completion: 50, cacheRead: 900, cacheWrite: 10, credits: 0.12},
			{prompt: 1200, completion: 60, cacheRead: 1100, cacheWrite: 5, credits: 0.08},
			{prompt: 1300, completion: 70, cacheRead: 1000, cacheWrite: 0, credits: 0.05},
			{prompt: 1400, completion: 80, cacheRead: 1200, cacheWrite: 10, credits: 0.09},
		},
	}
	handler := backend.handler(t)
	client1, store := newTestClient(t, handler)
	store.items = map[string][]byte{"acc1": cacheTestPayload(t)}
	tuneCumulativeTimeouts(client1)

	first := runCumulativeChat(t, client1, "conv-restart-persist")
	assertFallbackOutcome(t, first)
	assertNoCredits(t, first)
	second := runCumulativeChat(t, client1, "conv-restart-persist")
	assertEnrichedOutcome(t, second, 1100, 5)
	assertCredits(t, second, 0.08)
	client1.sessionUsageState().flushSessionUsagePersist()

	payload, found, err := store.GetSecret(context.Background(), sessionUsageCacheSecretName)
	if err != nil || !found || strings.TrimSpace(payload) == "" {
		t.Fatalf("expected persisted session usage cache, found=%v err=%v payload=%q", found, err, payload)
	}
	if !strings.Contains(payload, `"c":`) {
		t.Fatalf("persisted payload missing credits: %s", payload)
	}

	// New client + shared store simulates process restart with hydrated baselines.
	client2 := NewClient(store)
	client2.http = client1.http
	tuneCumulativeTimeouts(client2)

	third := runCumulativeChat(t, client2, "conv-restart-persist")
	assertEnrichedOutcome(t, third, 1000, 0)
	assertCredits(t, third, 0.05)
	fourth := runCumulativeChat(t, client2, "conv-restart-persist")
	assertEnrichedOutcome(t, fourth, 1200, 10)
	assertCredits(t, fourth, 0.09)
}

func TestSessionUsageCachePersistRoundTrip(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	cache := newSessionUsageCache()
	cache.now = func() time.Time { return now }
	cache.put("acc|uid|sess", sessionUsageTotals{
		input: 5000, output: 200, cacheRead: 4000, cacheWrite: 100,
		credits: 3.25, hasCredits: true,
	})
	payload := cache.encodePersisted()
	if payload == "" {
		t.Fatal("encodePersisted returned empty payload")
	}

	restored := newSessionUsageCache()
	restored.now = func() time.Time { return now }
	restored.loadPersisted(payload)
	got, ok := restored.get("acc|uid|sess")
	if !ok {
		t.Fatal("hydrated cache missing entry")
	}
	if got.input != 5000 || got.output != 200 || got.cacheRead != 4000 || got.cacheWrite != 100 {
		t.Fatalf("hydrated totals = %+v", got)
	}
	if !got.hasCredits || got.credits != 3.25 {
		t.Fatalf("hydrated credits = %+v", got)
	}
}

func TestCacheEnrichDiagnosticsResponseShapeAndDelta(t *testing.T) {
	now := time.Unix(1700000000, 0)
	diag, lines := newCapturedCacheEnrichDiagnostics(&now)
	var phase atomic.Int32
	phase.Store(1)
	client, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathSessionUsage {
			t.Errorf("unexpected path %s", r.URL.Path)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if phase.Load() == 1 {
			_, _ = io.WriteString(w, `{"code":0,"data":{"user_usage_group_by_session":{`+
				`"session_id":"sess-shape-123456",`+
				`"credits_float":0.12,"model_name":"DeepSeek","secret_field":"TOPSECRET2",`+
				`"extra_info":{"input_token":1000,"output_token":50,"cache_read_token":900,"cache_write_token":10,"secret_value":"TOPSECRET"}}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"user_usage_group_by_session":{`+
			`"session_id":"sess-shape-123456",`+
			`"extra_info":{"input_token":3500,"output_token":110,"cache_read_token":2400,"cache_write_token":20}}}`)
	}))
	client.cacheEnrichTotalTimeout = 200 * time.Millisecond
	client.cacheEnrichAttemptTimeout = 50 * time.Millisecond
	client.cacheEnrichRetryDelays = []time.Duration{time.Millisecond}

	credential := Credential{AccessToken: "at", UID: "u1", Domain: DomainCN}
	enricher := client.newSessionUsageEnricher(context.Background(), client.http, credential, "acc1")
	enricher.diag = diag

	if _, ok := enricher.enrich("sess-shape-123456", 2000, 50); ok {
		t.Fatal("first-seen cumulative mismatch must fail closed")
	}
	if len(*lines) != 1 {
		t.Fatalf("first diagnostic lines = %v, want 1", *lines)
	}
	firstLine := (*lines)[0]
	for _, want := range []string{
		"reason=token_mismatch", "detail=input", "mode=per_request",
		"sse_prompt=2000", "sse_completion=50",
		"bill_input=1000", "bill_output=50", "bill_cache_read=900", "bill_cache_write=10",
		"root_keys=code,data",
		"session_keys=credits_float,extra_info,model_name,secret_field,session_id",
		"extra_keys=cache_read_token,cache_write_token,input_token,output_token,secret_value",
	} {
		if !strings.Contains(firstLine, want) {
			t.Fatalf("first diagnostic %q missing %q", firstLine, want)
		}
	}
	if strings.Contains(firstLine, "TOPSECRET") {
		t.Fatalf("first diagnostic leaked a value: %q", firstLine)
	}
	if strings.Contains(firstLine, "sess-shape-123456") {
		t.Fatalf("first diagnostic leaked full session id: %q", firstLine)
	}

	phase.Store(2)
	if _, ok := enricher.enrich("sess-shape-123456", 2000, 50); ok {
		t.Fatal("delta mismatch must fail closed")
	}
	if len(*lines) != 2 {
		t.Fatalf("diagnostic lines = %v, want 2", *lines)
	}
	secondLine := (*lines)[1]
	for _, want := range []string{
		"reason=token_mismatch", "detail=both", "mode=delta",
		"bill_input=3500", "bill_output=110", "bill_cache_read=2400", "bill_cache_write=20",
		"prev_input=1000", "prev_output=50", "prev_cache_read=900", "prev_cache_write=10",
		"delta_input=2500", "delta_output=60", "delta_cache_read=1500", "delta_cache_write=10",
		"root_keys=user_usage_group_by_session",
		"extra_keys=cache_read_token,cache_write_token,input_token,output_token",
	} {
		if !strings.Contains(secondLine, want) {
			t.Fatalf("second diagnostic %q missing %q", secondLine, want)
		}
	}
}

func TestCacheEnrichDiagnosticsModeSeparatesThrottle(t *testing.T) {
	now := time.Unix(1700000000, 0)
	diag, lines := newCapturedCacheEnrichDiagnostics(&now)
	rec := cacheEnrichLogRecord{
		reason: cacheEnrichReasonTokenMismatch, detail: "both", sessionID: "sess-mode-1234",
		ssePrompt: 1000, sseCompletion: 50, billInput: 5000, billOutput: 200,
		billCacheRead: 4000, billCacheWrite: 10, mode: "per_request", attempts: 3,
	}
	diag.logOutcome("acc1", rec)
	rec.mode = "delta"
	rec.hasPrev = true
	rec.prev = sessionUsageTotals{input: 4000, output: 150, cacheRead: 3000, cacheWrite: 10}
	rec.hasDelta = true
	rec.delta = sessionUsageTotals{input: 1000, output: 50, cacheRead: 1000, cacheWrite: 0}
	diag.logOutcome("acc1", rec)
	diag.logOutcome("acc1", rec)

	if len(*lines) != 2 {
		t.Fatalf("lines = %d, want 2 (per_request + delta, repeat suppressed): %v", len(*lines), *lines)
	}
	if !strings.Contains((*lines)[0], "mode=per_request") || !strings.Contains((*lines)[1], "mode=delta") {
		t.Fatalf("lines = %q / %q", (*lines)[0], (*lines)[1])
	}
	for _, want := range []string{
		"prev_input=4000", "prev_output=150", "prev_cache_read=3000", "prev_cache_write=10",
		"delta_input=1000", "delta_output=50", "delta_cache_read=1000", "delta_cache_write=0",
	} {
		if !strings.Contains((*lines)[1], want) {
			t.Fatalf("delta line %q missing %q", (*lines)[1], want)
		}
	}
}

func TestFormatDiagKeySetBoundsAndSanitizes(t *testing.T) {
	many := map[string]any{}
	for i := 0; i < 12; i++ {
		many[fmt.Sprintf("k%02d", i)] = "secret"
	}
	got := formatDiagKeySet(many)
	if len(got) > maxDiagKeySetChars {
		t.Fatalf("key set length = %d, want <= %d", len(got), maxDiagKeySetChars)
	}
	if !strings.HasSuffix(got, "+4") {
		t.Fatalf("key set = %q, want +4 overflow marker", got)
	}
	if strings.Contains(got, "secret") {
		t.Fatalf("key set leaked a value: %q", got)
	}

	long := strings.Repeat("x", 60)
	weird := map[string]any{
		"a b\"c":    1,
		"line\nkey": 2,
		long:        3,
		"":          4,
	}
	got = formatDiagKeySet(weird)
	for _, bad := range []string{" ", "\"", "\n"} {
		if strings.Contains(got, bad) {
			t.Fatalf("sanitized key set %q contains %q", got, bad)
		}
	}
	if !strings.Contains(got, "..") {
		t.Fatalf("long key should be truncated: %q", got)
	}
	if len(got) > maxDiagKeySetChars {
		t.Fatalf("key set length = %d, want bounded", len(got))
	}
	if formatDiagKeySet(nil) != "-" {
		t.Fatalf("nil key set = %q, want -", formatDiagKeySet(nil))
	}
}
