package admission

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"
)

// Layer identifies the admission control that rejected a request.
type Layer string

const (
	LayerGlobal   Layer = "global"
	LayerAPIKey   Layer = "api_key"
	LayerProvider Layer = "provider"
	LayerAccount  Layer = "account"
	LayerMemory   Layer = "memory"
)

// HTTP status values and error codes intended for the gateway error mapper.
// This package deliberately avoids importing net/http so it stays a pure core
// primitive; gateway code can compare HTTPStatus() with its HTTP constants.
const (
	StatusRateLimited        = 429
	StatusServiceUnavailable = 503
)

const (
	CodeRateLimit            = "rate_limit"
	CodeMemoryBudgetExceeded = "memory_budget_exceeded"
	CodeServiceUnavailable   = "service_unavailable"
)

var (
	// ErrRateLimited identifies concurrency/rate-limit rejections (HTTP 429).
	ErrRateLimited = errors.New("admission: rate limited")
	// ErrMemoryBudgetExceeded identifies memory-budget rejections (HTTP 503).
	ErrMemoryBudgetExceeded = errors.New("admission: memory budget exceeded")
	// ErrServiceUnavailable identifies unavailable admission dependencies
	// (HTTP 503).
	ErrServiceUnavailable = errors.New("admission: service unavailable")
	// ErrInvalidConfig identifies an invalid Config.
	ErrInvalidConfig = errors.New("admission: invalid config")
	// ErrInvalidClaim identifies an invalid MemoryClaim or byte count.
	ErrInvalidClaim = errors.New("admission: invalid memory claim")
)

// Error is the structured rejection returned by admission operations.
//
// Cause preserves an underlying error and makes errors.Is work with the
// package sentinels. RetryAfter is a suggestion for the Retry-After header;
// zero values are normalized to DefaultRetryAfter by constructors.
type Error struct {
	// Layer is the admission layer that rejected the request.
	Layer Layer
	// Limit is the configured cap in requests or bytes. Zero means the cap is
	// unknown or not applicable (for example an account callback rejection).
	Limit int64
	// InUse is the observed usage when the request was rejected.
	InUse int64
	// Requested is the requested byte count for memory errors.
	Requested int64
	// RetryAfter is the suggested delay before retrying.
	RetryAfter time.Duration
	// Scope is a non-secret identifier for a keyed layer (API key ID, provider
	// name, or account ID). It is never an API key secret.
	Scope string
	// Permanent is true when retrying the same request cannot succeed without
	// changing the request or configuration, such as a memory claim larger than
	// the whole budget.
	Permanent bool
	// Cause is the underlying sentinel or dependency error.
	Cause error
}

// Error implements error.
func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	switch e.Code() {
	case CodeMemoryBudgetExceeded:
		return fmt.Sprintf("admission: memory budget exceeded (limit=%d, used=%d, requested=%d)", e.Limit, e.InUse, e.Requested)
	case CodeServiceUnavailable:
		if e.Cause != nil && !errors.Is(e.Cause, ErrServiceUnavailable) {
			return fmt.Sprintf("admission: service unavailable: %v", e.Cause)
		}
		return "admission: service unavailable"
	default:
		layer := e.Layer
		if layer == "" {
			layer = LayerGlobal
		}
		if e.Limit > 0 {
			if e.Scope != "" {
				return fmt.Sprintf("admission: %s concurrency limit reached for %q (limit=%d, in_use=%d)", layer, e.Scope, e.Limit, e.InUse)
			}
			return fmt.Sprintf("admission: %s concurrency limit reached (limit=%d, in_use=%d)", layer, e.Limit, e.InUse)
		}
		if e.Scope != "" {
			return fmt.Sprintf("admission: %s concurrency limit reached for %q", layer, e.Scope)
		}
		return fmt.Sprintf("admission: %s concurrency limit reached", layer)
	}
}

// Unwrap exposes the underlying cause to errors.Is/errors.As.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// Is makes the package sentinels match Error values even when a caller built
// one directly rather than through an internal constructor.
func (e *Error) Is(target error) bool {
	if e == nil || target == nil {
		return false
	}
	switch target {
	case ErrRateLimited:
		return e.Code() == CodeRateLimit
	case ErrMemoryBudgetExceeded:
		return e.Code() == CodeMemoryBudgetExceeded
	case ErrServiceUnavailable:
		return e.Code() == CodeServiceUnavailable
	default:
		return false
	}
}

// Code returns the gateway-facing error code for this rejection.
func (e *Error) Code() string {
	if e == nil {
		return CodeServiceUnavailable
	}
	if errors.Is(e.Cause, ErrServiceUnavailable) {
		return CodeServiceUnavailable
	}
	if e.Layer == LayerMemory || errors.Is(e.Cause, ErrMemoryBudgetExceeded) {
		return CodeMemoryBudgetExceeded
	}
	return CodeRateLimit
}

// HTTPStatus returns the suggested HTTP status for this rejection.
func (e *Error) HTTPStatus() int {
	if e.Code() == CodeRateLimit {
		return StatusRateLimited
	}
	return StatusServiceUnavailable
}

// RetryAfterSeconds returns the Retry-After header suggestion in whole
// seconds, rounded up and at least one.
func (e *Error) RetryAfterSeconds() int {
	delay := DefaultRetryAfter
	if e != nil && e.RetryAfter > 0 {
		delay = e.RetryAfter
	}
	seconds := int(math.Ceil(delay.Seconds()))
	if seconds < 1 {
		return 1
	}
	return seconds
}

// RetryAfterHeader returns the suggested Retry-After header value.
func (e *Error) RetryAfterHeader() string {
	return strconv.Itoa(e.RetryAfterSeconds())
}

// IsPermanent reports whether retrying the same request cannot succeed.
func (e *Error) IsPermanent() bool {
	return e != nil && e.Permanent
}

func newRateLimitError(layer Layer, scope string, limit, inUse int64, retryAfter time.Duration, cause error) *Error {
	if retryAfter <= 0 {
		retryAfter = DefaultRetryAfter
	}
	if cause == nil {
		cause = ErrRateLimited
	} else if !errors.Is(cause, ErrRateLimited) {
		cause = fmt.Errorf("%w: %w", ErrRateLimited, cause)
	}
	return &Error{
		Layer:      layer,
		Limit:      limit,
		InUse:      inUse,
		RetryAfter: retryAfter,
		Scope:      scope,
		Cause:      cause,
	}
}

func newMemoryError(limit, used, requested int64, retryAfter time.Duration, permanent bool, cause error) *Error {
	if retryAfter <= 0 {
		retryAfter = DefaultRetryAfter
	}
	if cause == nil {
		cause = ErrMemoryBudgetExceeded
	} else if !errors.Is(cause, ErrMemoryBudgetExceeded) {
		cause = fmt.Errorf("%w: %w", ErrMemoryBudgetExceeded, cause)
	}
	return &Error{
		Layer:      LayerMemory,
		Limit:      limit,
		InUse:      used,
		Requested:  requested,
		RetryAfter: retryAfter,
		Permanent:  permanent,
		Cause:      cause,
	}
}

func newUnavailableError(layer Layer, retryAfter time.Duration, cause error) *Error {
	if retryAfter <= 0 {
		retryAfter = DefaultRetryAfter
	}
	if cause == nil {
		cause = ErrServiceUnavailable
	} else if !errors.Is(cause, ErrServiceUnavailable) {
		cause = fmt.Errorf("%w: %w", ErrServiceUnavailable, cause)
	}
	return &Error{
		Layer:      layer,
		RetryAfter: retryAfter,
		Cause:      cause,
	}
}
