package app

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caigee-cmd/cli2api/internal/config"
	"github.com/caigee-cmd/cli2api/internal/executor"
)

// idleSelfTest sends a tiny one-token probe only after a long quiet period.
// It prefers confirmed zero-priced models, never runs while a live request is
// in flight, and never applies cooldowns or writes request logs.
type idleSelfTest struct {
	enabled   bool
	idleAfter time.Duration
	interval  time.Duration
	dailyMax  int
	allowPaid bool
	pool      *executor.Pool
	probe     func(context.Context, executor.IdleProbeCandidate) executor.ProbeAccountResult
	now       func() time.Time

	lastRequest atomic.Int64
	lastProbe   atomic.Int64

	mu          sync.Mutex
	day         string
	count       int
	lastKey     string
	lastSkipLog time.Time
}

func newIdleSelfTest(cfg config.Config, pool *executor.Pool, exec executor.ChatExecutor) *idleSelfTest {
	idleAfter := cfg.IdleSelfTestIdleAfter
	if idleAfter <= 0 {
		idleAfter = config.DefaultIdleSelfTestIdleAfter
	}
	interval := cfg.IdleSelfTestInterval
	if interval <= 0 {
		interval = config.DefaultIdleSelfTestInterval
	}
	dailyMax := cfg.IdleSelfTestDailyMax
	if dailyMax < 0 {
		dailyMax = 0
	}
	s := &idleSelfTest{
		enabled:   cfg.IdleSelfTestEnabled && dailyMax > 0,
		idleAfter: idleAfter,
		interval:  interval,
		dailyMax:  dailyMax,
		allowPaid: cfg.IdleSelfTestAllowPaid,
		pool:      pool,
		probe:     exec.ProbeIdleCandidate,
		now:       time.Now,
	}
	s.lastRequest.Store(s.now().UnixNano())
	return s
}

func (a *App) noteGatewayRequest() {
	if a != nil && a.idleSelfTest != nil {
		a.idleSelfTest.Touch()
	}
}

// Touch records real inference activity. Health checks, catalog reads, and the
// idle probes themselves intentionally do not call it.
func (s *idleSelfTest) Touch() {
	if s == nil {
		return
	}
	s.lastRequest.Store(s.now().UnixNano())
}

func (s *idleSelfTest) Run(ctx context.Context, stop <-chan struct{}) {
	if s == nil || !s.enabled {
		return
	}
	tick := s.idleAfter / 4
	if tick > time.Minute {
		tick = time.Minute
	}
	if tick < time.Second {
		tick = time.Second
	}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.runOnce(ctx, s.now())
		}
	}
}

func (s *idleSelfTest) runOnce(ctx context.Context, now time.Time) bool {
	if s == nil || !s.enabled || s.dailyMax <= 0 || ctx == nil || ctx.Err() != nil {
		return false
	}
	if s.pool != nil && s.pool.AnyInFlight() {
		return false
	}
	lastRequest := s.lastRequest.Load()
	if lastRequest == 0 {
		s.lastRequest.Store(now.UnixNano())
		return false
	}
	if now.Sub(time.Unix(0, lastRequest)) < s.idleAfter {
		return false
	}
	if lastProbe := s.lastProbe.Load(); lastProbe != 0 && now.Sub(time.Unix(0, lastProbe)) < s.interval {
		return false
	}

	s.mu.Lock()
	day := now.UTC().Format("2006-01-02")
	if s.day != day {
		s.day = day
		s.count = 0
	}
	if s.count >= s.dailyMax {
		s.mu.Unlock()
		return false
	}
	lastKey := s.lastKey
	s.mu.Unlock()

	candidates := s.pool.IdleProbeCandidates(s.allowPaid)
	if len(candidates) == 0 {
		s.logSkip(now)
		return false
	}
	candidate, ok := nextIdleCandidate(candidates, lastKey)
	if !ok {
		return false
	}

	s.lastProbe.Store(now.UnixNano())
	s.mu.Lock()
	s.count++
	s.lastKey = candidate.Key
	s.mu.Unlock()

	probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	result := s.probe(probeCtx, candidate)
	cancel()
	if ctx.Err() == nil {
		log.Printf("idle self-test model=%s provider=%s free=%t ok=%t status=%d code=%s latency_ms=%d",
			candidate.Model, candidate.Provider, candidate.Free, result.OK, result.Status, result.Code, result.LatencyMS)
	}
	return true
}

func nextIdleCandidate(candidates []executor.IdleProbeCandidate, lastKey string) (executor.IdleProbeCandidate, bool) {
	if len(candidates) == 0 {
		return executor.IdleProbeCandidate{}, false
	}
	if lastKey == "" {
		return candidates[0], true
	}
	for i := range candidates {
		if candidates[i].Key == lastKey {
			return candidates[(i+1)%len(candidates)], true
		}
	}
	return candidates[0], true
}

func (s *idleSelfTest) logSkip(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.lastSkipLog.IsZero() && now.Sub(s.lastSkipLog) < time.Hour {
		return
	}
	s.lastSkipLog = now
	if s.allowPaid {
		log.Printf("idle self-test skipped: no routable probe candidate")
	} else {
		log.Printf("idle self-test skipped: no routable confirmed free model")
	}
}
