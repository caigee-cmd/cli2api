package logs

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

const (
	statsCacheMaxEntries = 256
	summaryTTL           = 10 * time.Second
)

// Keep keys typed: identity and dimensions must never alias via delimiters.
type summaryKey struct {
	from, to                 time.Time
	apiKeyID                 string
	limit                    int
	model, account, provider bool
}

func (q StatsQuery) options() accounts.RequestStatsOptions {
	var from, to time.Time
	if q.To != nil {
		to = q.To.UTC()
	} else {
		to = time.Now().UTC().Truncate(summaryTTL)
	}
	if q.From != nil {
		from = q.From.UTC()
	} else {
		from = to.Add(-time.Duration(NormalizeStatsHours(q.Hours)) * time.Hour)
	}
	return accounts.RequestStatsOptions{From: from, To: to, Dims: q.Dims, Limit: q.Limit, APIKeyID: strings.TrimSpace(q.APIKeyID)}
}

type summaryCall[T any] struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	value   T
	err     error
	expires time.Time
}

// Only one query owns a cold key. Each caller waits with its own context;
// abandoning the last waiter detaches the call before canceling the store.
// A later request may start immediately and never inherits the stale result.
type summaryCache[T any] struct {
	mu      sync.Mutex
	cached  map[summaryKey]*summaryCall[T]
	pending map[summaryKey]*summaryCall[T]
	workers sync.WaitGroup
	closed  bool
}

type loadSummary[T any] func(RequestQuery, context.Context, accounts.RequestStatsOptions) (T, error)

func (c *summaryCache[T]) get(ctx context.Context, store RequestQuery, opts accounts.RequestStatsOptions, load loadSummary[T]) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	key := summaryKey{
		from: opts.From, to: opts.To, apiKeyID: opts.APIKeyID, limit: opts.EffectiveLimit(),
		model: opts.WantsDim(accounts.RequestStatsDimModel), account: opts.WantsDim(accounts.RequestStatsDimAccount),
		provider: opts.WantsDim(accounts.RequestStatsDimProvider),
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return zero, context.Canceled
	}
	if hit := c.cached[key]; hit != nil && time.Now().Before(hit.expires) {
		c.mu.Unlock()
		return hit.value, nil
	}
	call := c.pending[key]
	if call == nil {
		if c.pending == nil {
			c.pending = make(map[summaryKey]*summaryCall[T])
			c.cached = make(map[summaryKey]*summaryCall[T])
		}
		work, cancel := context.WithCancel(context.WithoutCancel(ctx))
		call = &summaryCall[T]{done: make(chan struct{}), cancel: cancel}
		c.pending[key] = call
		opts.Dims = slices.Clone(opts.Dims)
		c.workers.Go(func() {
			defer cancel()
			value, err := load(store, work, opts)
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.pending[key] == call {
				delete(c.pending, key)
				if err == nil && !c.closed {
					call.value = value
					c.publish(key, call)
				}
			}
			if err == nil {
				err = work.Err()
			}
			call.err = err
			close(call.done)
		})
	}
	call.waiters++
	c.mu.Unlock()

	select {
	case <-call.done:
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		return call.value, call.err
	case <-ctx.Done():
		c.mu.Lock()
		call.waiters--
		if call.waiters == 0 && c.pending[key] == call {
			delete(c.pending, key)
			call.cancel()
		}
		c.mu.Unlock()
		return zero, ctx.Err()
	}
}

// publish runs under mu. Never retain the first request's context in the cache.
func (c *summaryCache[T]) publish(key summaryKey, call *summaryCall[T]) {
	now := time.Now()
	call.cancel = nil
	call.expires = now.Add(summaryTTL)
	for k, entry := range c.cached {
		if !now.Before(entry.expires) {
			delete(c.cached, k)
		}
	}
	if len(c.cached) >= statsCacheMaxEntries {
		for k := range c.cached {
			delete(c.cached, k)
			break
		}
	}
	c.cached[key] = call
}

func (c *summaryCache[T]) reset(closing bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = c.closed || closing
	clear(c.cached)
	for key, call := range c.pending {
		delete(c.pending, key)
		call.cancel()
	}
}
