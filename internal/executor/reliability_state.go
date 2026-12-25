package executor

import (
	"sync/atomic"
	"time"
)

// ReliabilityState is the live retry / wall-clock pair shared by executor
// copies. The gateway handler and the console both hold a ChatExecutor by
// value, so writing RetryPolicy / RouteWallClock on one copy never reaches the
// other. Console updates go through this pointer instead, and every copy
// reads it on each request.
type ReliabilityState struct {
	ready atomic.Bool
	retry atomic.Pointer[RetryPolicy]
	wallN atomic.Int64 // nanoseconds; meaningful once ready is set
}

// Set publishes a normalized retry policy and failover wall clock. A zero
// wall clock means "derive from StreamFirstByte", matching the struct field.
func (s *ReliabilityState) Set(retry RetryPolicy, wall time.Duration) {
	if s == nil {
		return
	}
	policy := retry
	s.retry.Store(&policy)
	s.wallN.Store(int64(wall))
	s.ready.Store(true)
}

// Snapshot returns the published values. ok is false before the first Set so
// callers fall back to their own struct fields (tests and embedders).
func (s *ReliabilityState) Snapshot() (RetryPolicy, time.Duration, bool) {
	if s == nil || !s.ready.Load() {
		return RetryPolicy{}, 0, false
	}
	policy := s.retry.Load()
	if policy == nil {
		return RetryPolicy{}, 0, false
	}
	return *policy, time.Duration(s.wallN.Load()), true
}
