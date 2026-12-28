package admission

import (
	"fmt"
	"time"
)

// DefaultConfig only configures the ingress memory budget and retry hint.
// Request concurrency is intentionally not capped here: the executor Pool's
// per-account MaxInFlight is the sole configurable concurrency authority.
const (
	DefaultMemoryBudgetBytes = int64(256 << 20) // 256 MiB
	DefaultRetryAfter        = time.Second
)

// Config is the admission policy supplied to New.
//
// MemoryBudgetBytes uses the explicit zero-value rule: zero disables the
// ingress memory budget, a positive value enforces it, and a negative value
// fails closed. RetryAfter is a header suggestion rather than a cap; zero
// selects DefaultRetryAfter and negative values are invalid.
type Config struct {
	// MemoryBudgetBytes is the process-wide memory budget for admitted work.
	MemoryBudgetBytes int64
	// RetryAfter is the suggested Retry-After delay for 429/503 rejections.
	RetryAfter time.Duration
}

// DefaultConfig returns the built-in ingress memory budget.
func DefaultConfig() Config {
	return Config{
		MemoryBudgetBytes: DefaultMemoryBudgetBytes,
		RetryAfter:        DefaultRetryAfter,
	}
}

// Validate rejects negative limits instead of silently turning them into an
// unlimited layer.
func (c Config) Validate() error {
	if c.MemoryBudgetBytes < 0 {
		return fmt.Errorf("%w: MemoryBudgetBytes must be >= 0", ErrInvalidConfig)
	}
	if c.RetryAfter < 0 {
		return fmt.Errorf("%w: RetryAfter must be >= 0", ErrInvalidConfig)
	}
	return nil
}

func (c Config) effectiveRetryAfter() time.Duration {
	if c.RetryAfter <= 0 {
		return DefaultRetryAfter
	}
	return c.RetryAfter
}
