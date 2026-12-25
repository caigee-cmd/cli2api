package admission

import (
	"context"
	"errors"
	"time"
)

var noopRelease = func() {}

// AcquireRequest is the input for TryAcquire and Acquire. Concurrency is
// intentionally absent: the executor Pool's account MaxInFlight is the sole
// request concurrency limit. Memory is only reserved when positive.
type AcquireRequest struct {
	Memory MemoryClaim
}

// Controller coordinates the ingress memory budget. It is safe for concurrent
// use. Request concurrency is deliberately not coordinated here: account
// MaxInFlight lives exclusively in executor.Pool.
type Controller struct {
	cfg        Config
	retryAfter time.Duration
	memory     *MemoryBudget
}

// New builds a Controller from cfg. A zero MemoryBudgetBytes disables the
// budget; a negative value fails closed with ErrInvalidConfig. The account
// parameter is retained only for source compatibility with older wiring and is
// ignored: account capacity is exclusively owned by executor.Pool.
func New(cfg Config, account AccountAdmission) (*Controller, error) {
	_ = account
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	cfg.RetryAfter = cfg.effectiveRetryAfter()
	return &Controller{
		cfg:        cfg,
		retryAfter: cfg.RetryAfter,
		memory:     newMemoryBudget(cfg.MemoryBudgetBytes, cfg.RetryAfter),
	}, nil
}

// NewDefault builds a Controller with DefaultConfig. The defaults are always
// valid, so no error can occur.
func NewDefault(account AccountAdmission) *Controller {
	c, _ := New(DefaultConfig(), account)
	return c
}

// Limits returns a copy of the resolved configuration.
func (c *Controller) Limits() Config {
	if c == nil {
		return Config{}
	}
	return c.cfg
}

// HasAccountAdmission always reports false. Account slots are owned by the
// executor Pool and are not part of the ingress admission controller.
func (c *Controller) HasAccountAdmission() bool { return false }

// Memory returns the shared memory budget. It may be nil on a manually
// constructed zero-value Controller; New always installs one.
func (c *Controller) Memory() *MemoryBudget {
	if c == nil {
		return nil
	}
	return c.memory
}

// MemoryLimit returns the configured memory budget in bytes. Zero means
// disabled/unlimited.
func (c *Controller) MemoryLimit() int64 {
	if c == nil || c.memory == nil {
		return 0
	}
	return c.memory.Limit()
}

// MemoryUsed returns the currently reserved memory bytes.
func (c *Controller) MemoryUsed() int64 {
	if c == nil || c.memory == nil {
		return 0
	}
	return c.memory.Used()
}

// MemoryAvailable returns remaining memory bytes, or -1 when the budget is
// disabled.
func (c *Controller) MemoryAvailable() int64 {
	if c == nil || c.memory == nil {
		return -1
	}
	return c.memory.Available()
}

// MemorySnapshot returns a consistent view of the memory budget.
func (c *Controller) MemorySnapshot() MemorySnapshot {
	if c == nil || c.memory == nil {
		return MemorySnapshot{Available: -1}
	}
	return c.memory.Snapshot()
}

// TryReserveMemory reserves claim.Bytes() bytes without waiting.
func (c *Controller) TryReserveMemory(claim MemoryClaim) (func(), error) {
	if c == nil {
		return noopRelease, newUnavailableError(LayerMemory, DefaultRetryAfter, nil)
	}
	if err := claim.Validate(); err != nil {
		return noopRelease, err
	}
	release, _, err := c.tryReserveMemory(claim)
	if err != nil {
		return noopRelease, err
	}
	return release, nil
}

// TryReserveMemoryBytes is TryReserveMemory for a raw byte count.
func (c *Controller) TryReserveMemoryBytes(bytes int64) (func(), error) {
	return c.TryReserveMemory(MemoryClaim{EstimatedBytes: bytes})
}

// ReserveMemory waits until the claim fits in the memory budget or ctx is
// done.
func (c *Controller) ReserveMemory(ctx context.Context, claim MemoryClaim) (func(), error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return noopRelease, err
	}
	if c == nil {
		return noopRelease, newUnavailableError(LayerMemory, DefaultRetryAfter, nil)
	}
	if err := claim.Validate(); err != nil {
		return noopRelease, err
	}
	return c.reserveMemory(ctx, claim)
}

// ReserveMemoryBytes is ReserveMemory for a raw byte count.
func (c *Controller) ReserveMemoryBytes(ctx context.Context, bytes int64) (func(), error) {
	return c.ReserveMemory(ctx, MemoryClaim{EstimatedBytes: bytes})
}

// TryAcquire reserves the request's ingress memory without waiting. The
// returned release function is non-nil and idempotent in every outcome.
func (c *Controller) TryAcquire(req AcquireRequest) (func(), error) {
	if c == nil {
		return noopRelease, newUnavailableError(LayerMemory, DefaultRetryAfter, nil)
	}
	if err := req.Memory.Validate(); err != nil {
		return noopRelease, err
	}
	release, _, err := c.tryReserveMemory(req.Memory)
	if err != nil {
		return noopRelease, err
	}
	return release, nil
}

// Acquire waits for ingress memory capacity. The returned release function is
// non-nil and idempotent in every outcome.
func (c *Controller) Acquire(ctx context.Context, req AcquireRequest) (func(), error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return noopRelease, err
	}
	if c == nil {
		return noopRelease, newUnavailableError(LayerMemory, DefaultRetryAfter, nil)
	}
	if err := req.Memory.Validate(); err != nil {
		return noopRelease, err
	}
	for {
		release, changed, err := c.tryReserveMemory(req.Memory)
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

func (c *Controller) tryReserveMemory(claim MemoryClaim) (func(), <-chan struct{}, error) {
	if c == nil {
		return noopRelease, nil, newUnavailableError(LayerMemory, DefaultRetryAfter, nil)
	}
	if c.memory == nil {
		// A zero-value Controller disables memory admission; New always
		// installs a budget so usage remains observable.
		return noopRelease, nil, nil
	}
	return c.memory.tryReserveBytes(claim.Bytes())
}

func (c *Controller) reserveMemory(ctx context.Context, claim MemoryClaim) (func(), error) {
	if c.memory == nil {
		return noopRelease, nil
	}
	return c.memory.Reserve(ctx, claim)
}

func normalizeContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func waitFor(ctx context.Context, changed <-chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if changed == nil {
		<-ctx.Done()
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-changed:
		return nil
	}
}
