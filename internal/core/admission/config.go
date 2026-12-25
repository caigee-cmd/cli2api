package admission

import (
	"fmt"
	"time"
)

// Built-in limits used by DefaultConfig and NewDefault. They are intentionally
// conservative because the gateway can be reached from public clients while
// the upstream accounts are personal subscriptions.
const (
	DefaultGlobalMaxInFlight   = 128
	DefaultAPIKeyMaxInFlight   = 16
	DefaultProviderMaxInFlight = 32
	DefaultMemoryBudgetBytes   = int64(256 << 20) // 256 MiB
	DefaultRetryAfter          = time.Second
)

// Config is the admission policy supplied to New.
//
// Each concurrency or memory field uses the same explicit zero-value rule:
//
//   - zero disables that layer (no cap is enforced);
//   - a positive value enforces the cap;
//   - a negative value is invalid and makes New fail closed.
//
// A zero-value Config therefore disables all admission caps. Call
// DefaultConfig() or NewDefault to opt into the built-in defaults. RetryAfter
// is a header suggestion rather than a cap; zero selects DefaultRetryAfter and
// negative values are invalid.
type Config struct {
	// GlobalMaxInFlight caps concurrent admitted requests across the process.
	GlobalMaxInFlight int
	// APIKeyMaxInFlight caps concurrent requests for each API key ID.
	APIKeyMaxInFlight int
	// ProviderMaxInFlight caps concurrent requests for each provider name.
	ProviderMaxInFlight int
	// MemoryBudgetBytes is the process-wide memory budget for admitted work.
	MemoryBudgetBytes int64
	// RetryAfter is the suggested Retry-After delay for 429/503 rejections.
	RetryAfter time.Duration
}

// DefaultConfig returns the built-in admission limits.
func DefaultConfig() Config {
	return Config{
		GlobalMaxInFlight:   DefaultGlobalMaxInFlight,
		APIKeyMaxInFlight:   DefaultAPIKeyMaxInFlight,
		ProviderMaxInFlight: DefaultProviderMaxInFlight,
		MemoryBudgetBytes:   DefaultMemoryBudgetBytes,
		RetryAfter:          DefaultRetryAfter,
	}
}

// Validate rejects negative limits instead of silently turning them into an
// unlimited layer.
func (c Config) Validate() error {
	if c.GlobalMaxInFlight < 0 {
		return fmt.Errorf("%w: GlobalMaxInFlight must be >= 0", ErrInvalidConfig)
	}
	if c.APIKeyMaxInFlight < 0 {
		return fmt.Errorf("%w: APIKeyMaxInFlight must be >= 0", ErrInvalidConfig)
	}
	if c.ProviderMaxInFlight < 0 {
		return fmt.Errorf("%w: ProviderMaxInFlight must be >= 0", ErrInvalidConfig)
	}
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
