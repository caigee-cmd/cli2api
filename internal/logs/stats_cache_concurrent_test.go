package logs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// Block the actual query until all callers are waiting. A fast mock only
// exercises warm hits and can pass even when every overlapping miss queries.
type stubQueryStore struct {
	RequestStore
	calls    atomic.Int64
	canceled atomic.Int64
	gate     chan struct{}
	err      error
}

func (s *stubQueryStore) load(ctx context.Context) error {
	s.calls.Add(1)
	if s.gate != nil {
		select {
		case <-s.gate:
		case <-ctx.Done():
			s.canceled.Add(1)
			return ctx.Err()
		}
	}
	return s.err
}

func (s *stubQueryStore) SummarizeRequestLogsWith(ctx context.Context, _ accounts.RequestStatsOptions) (accounts.RequestStats, error) {
	return accounts.RequestStats{Totals: accounts.RequestStatsTotals{Requests: 42}}, s.load(ctx)
}

func (s *stubQueryStore) SummarizeRequestUsage(ctx context.Context, _, _ time.Time, _ string) (accounts.RequestUsage, error) {
	return accounts.RequestUsage{Totals: accounts.RequestUsageTotals{Requests: 42}}, s.load(ctx)
}

func statsQuery24h() StatsQuery {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	return StatsQuery{From: &from, To: &to}
}

func queryCount(ctx context.Context, r *RequestRecorder, usage bool, q StatsQuery) (int, error) {
	if usage {
		result, err := r.Usage(ctx, q)
		return result.Totals.Requests, err
	}
	result, err := r.Stats(ctx, q)
	return result.Totals.Requests, err
}

func TestStatsCacheOverlappingMisses(t *testing.T) {
	for _, name := range []string{"stats", "usage"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := &stubQueryStore{gate: make(chan struct{})}
				r := NewRequestRecorder(store)
				defer r.Close()
				q := statsQuery24h()
				fetch := func(ctx context.Context) error {
					count, err := queryCount(ctx, r, name == "usage", q)
					if err == nil && count != 42 {
						t.Errorf("requests = %d", count)
					}
					return err
				}
				leader, cancel := context.WithCancel(t.Context())
				defer cancel()
				first := make(chan error, 1)
				go func() { first <- fetch(leader) }()
				synctest.Wait()
				others := make(chan error, 15)
				for range cap(others) {
					go func() { others <- fetch(t.Context()) }()
				}
				synctest.Wait()
				if got := store.calls.Load(); got != 1 {
					t.Errorf("16 concurrent misses issued %d queries, want 1", got)
				}
				cancel()
				synctest.Wait()
				select {
				case err := <-first:
					if !errors.Is(err, context.Canceled) {
						t.Errorf("leader cancellation: %v", err)
					}
				default:
					t.Error("canceled leader is still waiting")
				}
				close(store.gate)
				for range cap(others) {
					if err := <-others; err != nil {
						t.Error(err)
					}
				}
				if err := fetch(t.Context()); err != nil || store.calls.Load() != 1 || store.canceled.Load() != 0 {
					t.Errorf("expected one successful shared query: %v", err)
				}
				time.Sleep(10 * time.Second)
				if err := fetch(t.Context()); err != nil || store.calls.Load() != 2 {
					t.Errorf("expired cache did not refresh once: %v", err)
				}
			})
		})
	}
}

func TestStatsCacheLastWaiterAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &stubQueryStore{gate: make(chan struct{})}
		r := NewRequestRecorder(store)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		for _, usage := range []bool{true, false} {
			go func() {
				if _, err := queryCount(ctx, r, usage, statsQuery24h()); !errors.Is(err, context.Canceled) {
					t.Errorf("query returned %v", err)
				}
			}()
		}
		synctest.Wait()
		cancel()
		synctest.Wait()
		if store.canceled.Load() != 2 {
			t.Error("abandoned work not canceled")
		}
		go func() {
			if _, err := r.Stats(t.Context(), statsQuery24h()); !errors.Is(err, context.Canceled) {
				t.Errorf("active query after Close: %v", err)
			}
		}()
		synctest.Wait()
		r.Close()
		if store.calls.Load() != 3 || store.canceled.Load() != 3 {
			t.Error("Close did not drain running queries")
		}
		if _, err := r.Stats(t.Context(), statsQuery24h()); !errors.Is(err, context.Canceled) {
			t.Errorf("new query after Close: %v", err)
		}
	})
}

func TestStatsCacheErrorsAndKeyIsolation(t *testing.T) {
	for _, usage := range []bool{true, false} {
		store := &stubQueryStore{err: errors.New("simulated store failure")}
		r := NewRequestRecorder(store)
		defer r.Close()
		q := statsQuery24h()
		if _, err := queryCount(t.Context(), r, usage, q); !errors.Is(err, store.err) {
			t.Fatal(err)
		}
		store.err = nil
		for _, id := range []string{"", "key:A", "key:B", "key:A"} {
			q.APIKeyID = id
			if n, err := queryCount(t.Context(), r, usage, q); err != nil || n != 42 {
				t.Fatalf("retry: count=%d error=%v", n, err)
			}
		}
		if got := store.calls.Load(); got != 4 {
			t.Fatalf("calls=%d, want error + 3 distinct keys", got)
		}
	}
}

func (s *stubQueryStore) ClearRequestLogs(context.Context) (int64, error) { return 42, nil }

func TestStatsCacheClearAndDimensions(t *testing.T) {
	store := &stubQueryStore{}
	r := NewRequestRecorder(store)
	defer r.Close()
	q := statsQuery24h()
	for _, dims := range [][]string{{"account", "model"}, {"model", "account"}, {"model"}} {
		q.Dims = dims
		if _, err := r.Stats(t.Context(), q); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Usage(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if store.calls.Load() != 3 || r.StatsCacheSize() != 2 {
		t.Fatal("expected two distinct stats keys and one usage key")
	}
	if deleted, err := r.ClearRequestLogs(t.Context()); err != nil || deleted != 42 || r.StatsCacheSize() != 0 {
		t.Fatalf("clear: deleted=%d err=%v", deleted, err)
	}
	if _, err := r.Usage(t.Context(), q); err != nil || store.calls.Load() != 4 {
		t.Fatalf("usage after clear: %v", err)
	}
}

func BenchmarkStatsCacheHit(b *testing.B) {
	r := NewRequestRecorder(&stubQueryStore{})
	defer r.Close()
	q := statsQuery24h()
	if _, err := r.Stats(b.Context(), q); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := r.Stats(b.Context(), q); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkUsageCacheHit(b *testing.B) {
	r := NewRequestRecorder(&stubQueryStore{})
	defer r.Close()
	q := statsQuery24h()
	if _, err := r.Usage(b.Context(), q); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := r.Usage(b.Context(), q); err != nil {
			b.Fatal(err)
		}
	}
}
