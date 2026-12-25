// Package admission provides in-process, fail-closed admission control for the
// gateway request path.
//
// The package owns three concurrency layers (global, per API key, and per
// provider), one weighted memory budget, and an adapter interface for account
// admission. Account slots are intentionally not counted here: the executor
// pool remains the single authority for account capacity. The package has no
// dependency on HTTP, storage, or the executor package, so it can be used from
// the gateway or tested in isolation.
//
// # Configuration semantics
//
// A zero value in Config disables that specific layer. Use DefaultConfig or
// NewDefault to opt into the built-in caps. RetryAfter is a suggestion only;
// zero selects DefaultRetryAfter. Negative values are rejected by New.
//
// # Acquisition and release
//
// Try* methods never wait. Acquire and Reserve wait for capacity until the
// supplied context is done. Every method returns a non-nil release function,
// including when acquisition fails or the context is cancelled. The release
// function is idempotent and safe to call concurrently, so callers can always
// use:
//
//	release, err := controller.Acquire(ctx, req)
//	defer release()
//	if err != nil {
//		// map *admission.Error to HTTP 429 or 503
//	}
//
// Release functions decrement only what the corresponding acquisition added.
// A failed aggregate acquisition releases any layers it acquired before the
// failure, and an account callback panic is cleaned up before the panic is
// re-raised.
//
// # Gateway error mapping
//
// Concurrency rejections implement ErrRateLimited, HTTPStatus() == 429 and
// Code() == "rate_limit"; Error.RetryAfterHeader() returns the suggested
// Retry-After value. Memory-budget failures and unavailable dependencies are
// HTTP 503, with Code() "memory_budget_exceeded" or "service_unavailable".
package admission
