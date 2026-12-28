package admission

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

const (
	defaultBodyBudgetChunk = int64(64 << 10)
	// bodyBudgetGrowthWait bounds how long a reader that already owns budget
	// bytes waits for another owner to release the last few bytes before
	// surfacing a transient memory rejection.
	bodyBudgetGrowthWait = 5 * time.Millisecond
)

// ErrBodyBudgetExhausted is returned when a body reader tries to grow past the
// per-request BodyBudget limit.
var ErrBodyBudgetExhausted = errors.New("request body memory budget exhausted")

// AdmissionController is the public name for the process-wide admission
// coordinator. Controller remains the concrete implementation for source
// compatibility with the first admission call sites.
type AdmissionController = Controller

// AdmissionLease owns the release of every layer and memory reservation
// acquired by one logical request. Release is idempotent and panic-safe across
// concurrent callers.
type AdmissionLease struct {
	release func()
	once    sync.Once
}

// Release returns all slots and bytes owned by the lease. It is safe to call
// on a nil or already released lease.
func (l *AdmissionLease) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.release != nil {
			l.release()
		}
	})
}

// AcquireLease is Acquire with an explicit lease object.
func (c *Controller) AcquireLease(ctx context.Context, req AcquireRequest) (*AdmissionLease, error) {
	release, err := c.Acquire(ctx, req)
	if release == nil {
		release = noopRelease
	}
	return &AdmissionLease{release: release}, err
}

// TryAcquireLease is TryAcquire with an explicit lease object.
func (c *Controller) TryAcquireLease(req AcquireRequest) (*AdmissionLease, error) {
	release, err := c.TryAcquire(req)
	if release == nil {
		release = noopRelease
	}
	return &AdmissionLease{release: release}, err
}

// BodyBudget reserves ingress memory progressively as a request body is read.
// It never pre-reserves the whole declared body: each read charges only the
// bytes it is about to hand to the caller, so a slow or hostile upload cannot
// pin a large allocation merely by declaring a Content-Length.
//
// BodyBudget is safe for concurrent use. Release (or Close) is idempotent.
type BodyBudget struct {
	mu sync.Mutex
	// reserveMu serializes shared-budget reservations for this request. It is
	// separate from mu because waiting for the process-wide MemoryBudget may
	// block while Release must remain able to close and wake the caller.
	reserveMu sync.Mutex
	budget    *MemoryBudget
	limit     int64
	chunk     int64
	reserved  int64 // total bytes charged to the shared budget
	available int64 // charged bytes not yet served to a reader
	served    int64 // bytes already handed to the caller
	closed    bool
}

// NewBodyBudget creates a budget for one request. limit is the maximum number
// of body bytes this request may charge (a zero limit disables the per-request
// ceiling and still charges the shared MemoryBudget). budget may be nil, in
// which case only local accounting is performed.
func NewBodyBudget(budget *MemoryBudget, limit int64) (*BodyBudget, error) {
	if limit < 0 {
		return nil, fmt.Errorf("%w: body budget limit must be >= 0", ErrInvalidClaim)
	}
	return &BodyBudget{budget: budget, limit: limit, chunk: defaultBodyBudgetChunk}, nil
}

// Limit returns the per-request byte ceiling. Zero means unlimited.
func (b *BodyBudget) Limit() int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.limit
}

// Reserved returns the number of bytes currently charged by this budget.
func (b *BodyBudget) Reserved() int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reserved
}

// Served returns the number of body bytes handed to callers so far.
func (b *BodyBudget) Served() int64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.served
}

// SetChunkSize changes the maximum growth unit used by Wrap. It is primarily
// useful for deterministic tests; values <= 0 restore the default.
func (b *BodyBudget) SetChunkSize(size int64) {
	if b == nil {
		return
	}
	if size <= 0 {
		size = defaultBodyBudgetChunk
	}
	b.mu.Lock()
	b.chunk = size
	b.mu.Unlock()
}

// Reserve charges additional bytes immediately. It blocks until the shared
// memory budget can satisfy the request or ctx is done. Unused reservations
// remain owned by the BodyBudget until Release.
func (b *BodyBudget) Reserve(ctx context.Context, additional int64) error {
	if b == nil || additional <= 0 {
		return nil
	}
	return b.reserve(ctx, additional)
}

// ReserveAnalysisBytes ensures that the request owns at least bytes of shared
// memory budget for its decoded body and parsed request scaffolding. The body
// reader has already charged the bytes it handed to the caller, so charging
// those same bytes again would double-count one request and make the process
// budget reject healthy traffic. bytes is a target (not an additive delta):
// repeated calls for the same request are idempotent, while a larger estimate
// reserves only the difference.
func (b *BodyBudget) ReserveAnalysisBytes(ctx context.Context, bytes int64) error {
	if b == nil || bytes <= 0 {
		return nil
	}
	b.reserveMu.Lock()
	defer b.reserveMu.Unlock()

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return io.EOF
	}
	if bytes <= b.reserved {
		b.mu.Unlock()
		return nil
	}
	limit := b.limit
	reserved := b.reserved
	b.mu.Unlock()
	additional := bytes - reserved
	if limit > 0 && additional > limit-reserved {
		// A target above the per-request ceiling is permanently impossible;
		// reject it before calling the shared budget so no partial reservation
		// is left behind.
		return ErrBodyBudgetExhausted
	}
	// A target reservation is all-or-nothing and must not hold the bytes this
	// request already owns while waiting for more shared capacity. Two requests
	// doing that can each hold half of a full pool and wait forever. Fail closed
	// with a retryable memory rejection instead; Release still returns every
	// byte already owned by this BodyBudget.
	if err := ctxErr(ctx); err != nil {
		return err
	}
	if err := b.reserveExactLocked(additional); err != nil {
		return err
	}
	return nil
}

// Release returns every byte owned by this budget to the shared MemoryBudget.
// BodyBudget owns one aggregate reservation count; partial releases (short
// reads) adjust b.reserved first and then return only that delta here. This is
// equivalent to holding every underlying ReserveBytes closure, but supports
// releasing unused growth before the request ends.
func (b *BodyBudget) Release() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	budget := b.budget
	owned := b.reserved
	b.available = 0
	b.reserved = 0
	b.served = 0
	b.mu.Unlock()
	if budget != nil && owned > 0 {
		budget.release(owned)
	}
}

// Close is an alias for Release.
func (b *BodyBudget) Close() error {
	b.Release()
	return nil
}

// Wrap returns a reader that grows the BodyBudget before exposing bytes. The
// returned reader implements io.ReadCloser; closing it releases the body
// budget, making it safe to attach to requestBodyReader.
//
// A BodyBudget is intended for one request body. Wrapping more than once
// shares the same per-request ceiling and memory reservation.
func (b *BodyBudget) Wrap(ctx context.Context, r io.Reader) io.ReadCloser {
	if r == nil {
		r = strings.NewReader("")
	}
	return &bodyBudgetReader{budget: b, ctx: normalizeContext(ctx), reader: r}
}

type bodyBudgetReader struct {
	budget *BodyBudget
	ctx    context.Context
	reader io.Reader
	once   sync.Once
	readMu sync.Mutex
}

func (r *bodyBudgetReader) Read(p []byte) (int, error) {
	if r == nil || r.reader == nil {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	r.readMu.Lock()
	defer r.readMu.Unlock()

	b := r.budget
	if b == nil {
		return r.reader.Read(p)
	}

	b.reserveMu.Lock()
	defer b.reserveMu.Unlock()
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return 0, io.EOF
	}
	limit, served, available, chunk := b.limit, b.served, b.available, b.chunk
	b.mu.Unlock()

	if limit > 0 && served >= limit {
		return r.probeBodyEnd(ErrBodyBudgetExhausted)
	}

	take := int64(len(p))
	if chunk > 0 && take > chunk {
		take = chunk
	}
	if limit > 0 && served+take > limit {
		take = limit - served
	}
	if take <= 0 {
		return r.probeBodyEnd(ErrBodyBudgetExhausted)
	}

	// Consume bytes this BodyBudget already owns before reserving growth. The
	// growth is reserved non-blockingly BEFORE calling the source: a waiting
	// reader never holds an unspent chunk while another request waits for the
	// same capacity, so two full-ish requests cannot deadlock each other.
	preAvailable := available
	if preAvailable < 0 {
		preAvailable = 0
	}
	preUsed := preAvailable
	if preUsed > take {
		preUsed = take
	}
	newlyReserved := take - preUsed
	if newlyReserved > 0 {
		granted, reserveErr := b.reserveBodyGrowth(r.ctx, newlyReserved, served > 0)
		if reserveErr != nil {
			// No shared byte is available to authorize another read. Fail
			// closed without inspecting or consuming the source: a one-byte
			// probe would itself be an uncounted read.
			return 0, reserveErr
		}
		newlyReserved = granted
		take = preUsed + granted
	}

	n, err := r.reader.Read(p[:int(take)])
	// The shared reservation made above can be larger than the bytes the
	// underlying reader actually returned (short read). Return the unused part
	// in the same accounting transaction below while retaining enough budget
	// for any already-reserved bytes the caller has not consumed yet.
	used := int64(n)
	if used < 0 {
		used = 0
	}
	if used > take {
		used = take
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return 0, io.EOF
	}
	// Consume the oldest pre-reserved bytes first, then this read's growth.
	// Any unused part of the growth is returned immediately rather than pinned
	// until Close.
	if used > b.available {
		used = b.available
	}
	preUsedNow := preUsed
	if preUsedNow > used {
		preUsedNow = used
	}
	if preUsedNow > b.available {
		preUsedNow = b.available
	}
	b.available -= preUsedNow
	b.served += preUsedNow
	growthUsed := used - preUsedNow
	if growthUsed > b.available {
		growthUsed = b.available
	}
	b.available -= growthUsed
	b.served += growthUsed
	growthUnused := newlyReserved - growthUsed
	if growthUnused > 0 {
		if growthUnused > b.reserved {
			growthUnused = b.reserved
		}
		if growthUnused > b.available {
			// This can only happen if a concurrent Release raced; b.closed is
			// checked above, so keep the accounting monotonic regardless.
			growthUnused = b.available
		}
		b.reserved -= growthUnused
		b.available -= growthUnused
	}
	budget := b.budget
	b.mu.Unlock()
	if budget != nil && growthUnused > 0 {
		budget.release(growthUnused)
	}
	return n, err
}

// reserveBodyGrowth reserves growth for one body read. When the shared budget
// is momentarily full because another reader is holding the last few bytes
// (for example while it probes EOF), a reader that already owns budget bytes
// waits briefly for a release instead of failing the request spuriously. The
// wait is bounded and skipped when this budget owns every used byte, so a
// single request can never deadlock on its own reservation.
func (b *BodyBudget) reserveBodyGrowth(ctx context.Context, max int64, alreadyServed bool) (int64, error) {
	granted, changed, err := b.reserveUpToLocked(max)
	if err == nil || !alreadyServed || changed == nil || !b.hasOtherBudgetOwners() {
		return granted, err
	}
	deadline := time.NewTimer(bodyBudgetGrowthWait)
	defer deadline.Stop()
	for {
		select {
		case <-changed:
		case <-deadline.C:
			if granted, _, retryErr := b.reserveUpToLocked(max); retryErr == nil {
				return granted, nil
			}
			return 0, err
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		granted, changed, err = b.reserveUpToLocked(max)
		if err == nil || changed == nil || !b.hasOtherBudgetOwners() {
			return granted, err
		}
	}
}

func (b *BodyBudget) hasOtherBudgetOwners() bool {
	if b == nil || b.budget == nil {
		return false
	}
	b.mu.Lock()
	reserved := b.reserved
	b.mu.Unlock()
	return b.budget.Used() > reserved
}

func (r *bodyBudgetReader) probeBodyEnd(endErr error) (int, error) {
	var one [1]byte
	for attempts := 0; attempts < 2; attempts++ {
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		n, err := r.reader.Read(one[:])
		if n > 0 {
			return 0, endErr
		}
		if err != nil {
			return 0, err
		}
	}
	return 0, io.ErrNoProgress
}

func (r *bodyBudgetReader) Close() error {
	if r == nil {
		return nil
	}
	r.once.Do(r.budget.Release)
	return nil
}

func (b *BodyBudget) reserve(ctx context.Context, additional int64) error {
	if additional <= 0 {
		return nil
	}
	b.reserveMu.Lock()
	defer b.reserveMu.Unlock()
	if err := ctxErr(ctx); err != nil {
		return err
	}
	return b.reserveExactLocked(additional)
}

// reserveUpToLocked reserves as much as the shared budget currently allows up
// to max. This is used by body reads, which may make progress with a smaller
// grant and release any short-read remainder immediately.
func (b *BodyBudget) reserveUpToLocked(max int64) (int64, <-chan struct{}, error) {
	if max <= 0 {
		return 0, nil, nil
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return 0, nil, io.EOF
	}
	limit, reserved := b.limit, b.reserved
	if limit > 0 {
		room := limit - reserved
		if room <= 0 {
			b.mu.Unlock()
			return 0, nil, ErrBodyBudgetExhausted
		}
		if max > room {
			max = room
		}
	}
	b.mu.Unlock()
	if b.budget == nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.closed {
			return 0, nil, io.EOF
		}
		b.reserved += max
		b.available += max
		return max, nil, nil
	}
	granted, changed, err := b.budget.tryReserveUpToBytes(max)
	if err != nil {
		return 0, changed, err
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		b.budget.release(granted)
		return 0, nil, io.EOF
	}
	b.reserved += granted
	b.available += granted
	b.mu.Unlock()
	return granted, nil, nil
}

// reserveExactLocked reserves exactly additional bytes without waiting. The
// caller holds reserveMu and has already validated the per-request target.
func (b *BodyBudget) reserveExactLocked(additional int64) error {
	if additional <= 0 {
		return nil
	}
	if b.budget == nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.closed {
			return io.EOF
		}
		if b.limit > 0 && b.reserved+additional > b.limit {
			return ErrBodyBudgetExhausted
		}
		b.reserved += additional
		b.available += additional
		return nil
	}
	_, _, err := b.budget.tryReserveBytes(additional)
	if err != nil {
		return err
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		b.budget.release(additional)
		return io.EOF
	}
	b.reserved += additional
	b.available += additional
	b.mu.Unlock()
	return nil
}

func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}
