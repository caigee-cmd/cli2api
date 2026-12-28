package admission

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"
)

// MemoryClaim describes the memory a request needs. DeclaredBytes is the
// caller's declaration (for example Content-Length or an explicit request
// field), while EstimatedBytes is the gateway's conservative estimate (for
// example decoded JSON plus buffers). The larger value wins so an understated
// declaration cannot bypass a larger estimate; either field may be zero when
// that source of information is unavailable.
type MemoryClaim struct {
	DeclaredBytes  int64
	EstimatedBytes int64
}

// Bytes returns the conservative reservation size for the claim.
func (c MemoryClaim) Bytes() int64 {
	if c.DeclaredBytes > c.EstimatedBytes {
		return c.DeclaredBytes
	}
	return c.EstimatedBytes
}

// Validate rejects negative sizes. Zero is valid and represents a request
// that reserves no memory.
func (c MemoryClaim) Validate() error {
	if c.DeclaredBytes < 0 || c.EstimatedBytes < 0 {
		return fmt.Errorf("%w: declared and estimated bytes must be >= 0", ErrInvalidClaim)
	}
	return nil
}

// MemorySnapshot is a point-in-time memory-budget view.
//
// Limit is zero when the budget is disabled (unlimited). Available is -1 in
// that case; otherwise it is the remaining positive capacity.
type MemorySnapshot struct {
	Limit     int64
	Used      int64
	Available int64
}

// MemoryBudget tracks reserved bytes and enforces a process-wide budget. A
// limit of zero disables rejection while still tracking used bytes for
// observability. The zero value is a usable unlimited budget.
type MemoryBudget struct {
	mu         sync.Mutex
	limit      int64
	used       int64
	retryAfter time.Duration
	changed    chan struct{}
}

// NewMemoryBudget creates a memory budget. limit == 0 disables the cap while
// retaining usage accounting; negative limits are rejected.
func NewMemoryBudget(limit int64) (*MemoryBudget, error) {
	if limit < 0 {
		return nil, fmt.Errorf("%w: memory budget must be >= 0", ErrInvalidConfig)
	}
	return newMemoryBudget(limit, DefaultRetryAfter), nil
}

func newMemoryBudget(limit int64, retryAfter time.Duration) *MemoryBudget {
	if retryAfter <= 0 {
		retryAfter = DefaultRetryAfter
	}
	return &MemoryBudget{
		limit:      limit,
		retryAfter: retryAfter,
		changed:    make(chan struct{}),
	}
}

// Limit returns the configured byte budget. Zero means unlimited/disabled.
func (m *MemoryBudget) Limit() int64 {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.limit
}

// Used returns the current reserved bytes.
func (m *MemoryBudget) Used() int64 {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.used
}

// Available returns the remaining bytes, or -1 when the budget is disabled.
func (m *MemoryBudget) Available() int64 {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.limit <= 0 {
		return -1
	}
	if m.used >= m.limit {
		return 0
	}
	return m.limit - m.used
}

// Snapshot returns a consistent point-in-time view of the budget.
func (m *MemoryBudget) Snapshot() MemorySnapshot {
	if m == nil {
		return MemorySnapshot{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	snap := MemorySnapshot{Limit: m.limit, Used: m.used}
	if m.limit <= 0 {
		snap.Available = -1
	} else if m.used >= m.limit {
		snap.Available = 0
	} else {
		snap.Available = m.limit - m.used
	}
	return snap
}

// TryReserve reserves claim.Bytes() bytes without waiting. It always returns a
// non-nil idempotent release function. A memory rejection is an *Error with
// HTTP 503 and CodeMemoryBudgetExceeded.
func (m *MemoryBudget) TryReserve(claim MemoryClaim) (func(), error) {
	if err := claim.Validate(); err != nil {
		return noopRelease, err
	}
	release, _, err := m.tryReserveBytes(claim.Bytes())
	return release, err
}

// TryReserveBytes is TryReserve for a raw byte count.
func (m *MemoryBudget) TryReserveBytes(bytes int64) (func(), error) {
	if bytes < 0 {
		return noopRelease, fmt.Errorf("%w: bytes must be >= 0", ErrInvalidClaim)
	}
	release, _, err := m.tryReserveBytes(bytes)
	return release, err
}

// Reserve waits until claim.Bytes() can be reserved or ctx is done. It always
// returns a non-nil idempotent release function, including on cancellation or
// rejection. A claim larger than the entire budget fails immediately with a
// permanent 503 memory error instead of waiting forever.
func (m *MemoryBudget) Reserve(ctx context.Context, claim MemoryClaim) (func(), error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return noopRelease, err
	}
	if err := claim.Validate(); err != nil {
		return noopRelease, err
	}
	return m.reserveBytes(ctx, claim.Bytes())
}

// ReserveBytes is Reserve for a raw byte count.
func (m *MemoryBudget) ReserveBytes(ctx context.Context, bytes int64) (func(), error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return noopRelease, err
	}
	if bytes < 0 {
		return noopRelease, fmt.Errorf("%w: bytes must be >= 0", ErrInvalidClaim)
	}
	return m.reserveBytes(ctx, bytes)
}

func (m *MemoryBudget) reserveBytes(ctx context.Context, bytes int64) (func(), error) {
	if bytes == 0 {
		return noopRelease, nil
	}
	if m == nil {
		return noopRelease, newUnavailableError(LayerMemory, DefaultRetryAfter, nil)
	}
	for {
		if err := ctx.Err(); err != nil {
			return noopRelease, err
		}
		release, changed, err := m.tryReserveBytes(bytes)
		if err == nil {
			return release, nil
		}
		var limitErr *Error
		if errors.As(err, &limitErr) && limitErr.IsPermanent() {
			return noopRelease, err
		}
		if changed == nil {
			return noopRelease, err
		}
		if err := waitFor(ctx, changed); err != nil {
			return noopRelease, err
		}
	}
}

// tryReserveUpToBytes reserves at most max bytes without waiting. It returns
// the amount actually charged. A caller that only needs to make progress can
// read the granted amount instead of waiting for the full max; if the budget
// is already full it gets a structured memory error without consuming input.
// On a transient full-budget rejection it also returns the change channel so a
// caller that already owns budget bytes can wait briefly for another owner to
// release instead of failing a concurrent end-of-body probe spuriously.
func (m *MemoryBudget) tryReserveUpToBytes(max int64) (int64, <-chan struct{}, error) {
	if max <= 0 {
		return 0, nil, nil
	}
	if m == nil {
		return 0, nil, newUnavailableError(LayerMemory, DefaultRetryAfter, nil)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.limit > 0 {
		free := m.limit - m.used
		if free <= 0 {
			return 0, m.changedLocked(), newMemoryError(m.limit, m.used, max, m.retryAfter, false, nil)
		}
		if max > free {
			max = free
		}
		m.used += max
		return max, nil, nil
	}
	if m.used > math.MaxInt64-max {
		return 0, nil, newMemoryError(0, m.used, max, m.retryAfter, true, nil)
	}
	m.used += max
	return max, nil, nil
}

// tryReserveBytes captures the notification channel under the same lock as
// the failed capacity check. That closes the lost-wakeup window between
// observing a full budget and starting to wait.
func (m *MemoryBudget) tryReserveBytes(bytes int64) (func(), <-chan struct{}, error) {
	if bytes < 0 {
		return noopRelease, nil, fmt.Errorf("%w: bytes must be >= 0", ErrInvalidClaim)
	}
	if bytes == 0 {
		return noopRelease, nil, nil
	}
	if m == nil {
		return noopRelease, nil, newUnavailableError(LayerMemory, DefaultRetryAfter, nil)
	}

	m.mu.Lock()
	if m.limit > 0 {
		if bytes > m.limit {
			limit, used, retry := m.limit, m.used, m.retryAfter
			m.mu.Unlock()
			return noopRelease, nil, newMemoryError(limit, used, bytes, retry, true, nil)
		}
		if m.used > m.limit-bytes {
			changed := m.changedLocked()
			limit, used, retry := m.limit, m.used, m.retryAfter
			m.mu.Unlock()
			return noopRelease, changed, newMemoryError(limit, used, bytes, retry, false, nil)
		}
	} else if m.used > math.MaxInt64-bytes {
		used, retry := m.used, m.retryAfter
		m.mu.Unlock()
		return noopRelease, nil, newMemoryError(0, used, bytes, retry, true, nil)
	}

	m.used += bytes
	m.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() { m.release(bytes) })
	}, nil, nil
}

func (m *MemoryBudget) release(bytes int64) {
	if m == nil || bytes <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if bytes >= m.used {
		m.used = 0
	} else {
		m.used -= bytes
	}
	m.notifyLocked()
}

func (m *MemoryBudget) changedLocked() chan struct{} {
	if m.changed == nil {
		m.changed = make(chan struct{})
	}
	return m.changed
}

func (m *MemoryBudget) notifyLocked() {
	if m.changed == nil {
		m.changed = make(chan struct{})
		return
	}
	close(m.changed)
	m.changed = make(chan struct{})
}
