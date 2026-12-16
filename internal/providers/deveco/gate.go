package deveco

import (
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The DevEco gateway allows one upstream generation per account at a time and
// throttles bursts. The adapter therefore carries its own per-account gate:
// one slot, at most three waiting requests, and a one-second cooldown before
// a queued request is admitted. A request arriving at a full queue is refused
// with 429 rather than stacking an unbounded backlog.
//
// The gate is internal to the provider so the executor's MaxInFlight (which
// fails over instead of queueing) is not the mechanism that expresses this
// limit.
const (
	defaultMaxConcurrency = 1
	defaultMaxQueue       = 3
	defaultQueueCooldown  = time.Second

	maxConcurrencyEnv = "DEVECO_MAX_CONCURRENCY"
	maxQueueEnv       = "DEVECO_MAX_QUEUE"
	queueCooldownEnv  = "DEVECO_QUEUE_COOLDOWN_SEC"
)

type gateConfig struct {
	concurrency int
	maxQueue    int
	cooldown    time.Duration
}

func gateConfigFromEnv() gateConfig {
	cfg := gateConfig{concurrency: defaultMaxConcurrency, maxQueue: defaultMaxQueue, cooldown: defaultQueueCooldown}
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(maxConcurrencyEnv))); err == nil && n >= 1 {
		cfg.concurrency = n
	}
	if raw := strings.TrimSpace(os.Getenv(maxQueueEnv)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			cfg.maxQueue = n
		}
	}
	if raw := strings.TrimSpace(os.Getenv(queueCooldownEnv)); raw != "" {
		if sec, err := strconv.ParseFloat(raw, 64); err == nil && sec >= 0 {
			cfg.cooldown = time.Duration(sec * float64(time.Second))
		}
	}
	return cfg
}

// gateOutcome is how one gate acquire ended.
type gateOutcome int

const (
	gateAdmitted  gateOutcome = iota // slot granted, caller owes one release
	gateQueueFull                    // queue at capacity; refuse with 429
	gateAbandoned                    // caller gave up while queued
)

// accountGate is a FIFO semaphore per account with a bounded queue and a
// cooldown before a queued request is admitted.
type accountGate struct {
	cfg gateConfig

	mu      sync.Mutex
	active  map[string]int
	waiters map[string][]*gateWaiter
}

type gateWaiter struct {
	ch      chan struct{}
	granted bool
	timer   *time.Timer
	abandon bool
}

func newAccountGate(cfg gateConfig) *accountGate {
	if cfg.concurrency < 1 {
		cfg.concurrency = defaultMaxConcurrency
	}
	return &accountGate{cfg: cfg, active: map[string]int{}, waiters: map[string][]*gateWaiter{}}
}

// acquire takes a slot for accountID or waits in its queue.
func (g *accountGate) acquire(ctx context.Context, accountID string) (gateOutcome, func()) {
	if g == nil {
		return gateAdmitted, func() {}
	}
	g.mu.Lock()
	if g.active[accountID] < g.cfg.concurrency {
		g.active[accountID]++
		g.mu.Unlock()
		return gateAdmitted, g.releaseFunc(accountID)
	}
	if len(g.waiters[accountID]) >= g.cfg.maxQueue {
		g.mu.Unlock()
		return gateQueueFull, nil
	}
	w := &gateWaiter{ch: make(chan struct{})}
	g.waiters[accountID] = append(g.waiters[accountID], w)
	g.mu.Unlock()

	select {
	case <-w.ch:
		return gateAdmitted, g.releaseFunc(accountID)
	case <-ctx.Done():
		g.mu.Lock()
		if w.granted {
			// A slot was already handed to us: pass it on like a release.
			g.mu.Unlock()
			g.release(accountID)
			return gateAbandoned, nil
		}
		g.removeWaiterLocked(accountID, w)
		g.mu.Unlock()
		return gateAbandoned, nil
	}
}

func (g *accountGate) releaseFunc(accountID string) func() {
	var once sync.Once
	return func() { once.Do(func() { g.release(accountID) }) }
}

func (g *accountGate) release(accountID string) {
	g.mu.Lock()
	waiters := g.waiters[accountID]
	if len(waiters) == 0 {
		if g.active[accountID] > 0 {
			g.active[accountID]--
		}
		g.mu.Unlock()
		return
	}
	next := waiters[0]
	g.waiters[accountID] = waiters[1:]
	next.granted = true
	g.mu.Unlock()
	// The slot stays counted as active (we did not decrement) so a request
	// arriving during the cooldown queues behind the one already promised.
	if g.cfg.cooldown > 0 {
		next.timer = time.AfterFunc(g.cfg.cooldown, func() { close(next.ch) })
	} else {
		close(next.ch)
	}
}

func (g *accountGate) removeWaiterLocked(accountID string, target *gateWaiter) {
	waiters := g.waiters[accountID]
	for i, w := range waiters {
		if w == target {
			g.waiters[accountID] = append(waiters[:i], waiters[i+1:]...)
			return
		}
	}
}
