package admission

import (
	"context"
	"sync"
	"time"
)

// AccountAcquireFunc acquires one account slot. It matches executor.Pool.Acquire:
// true means the slot was acquired, false means the account is saturated or
// unavailable.
type AccountAcquireFunc func(accountID string) bool

// AccountReleaseFunc releases one account slot. It matches executor.Pool.Release.
type AccountReleaseFunc func(accountID string)

// AccountAdmission adapts the executor pool's account-slot authority into the
// admission package. The package deliberately does not duplicate account
// counters; the implementation remains responsible for atomic Acquire/Release
// and for keeping the account's configured MaxInFlight authoritative.
//
// AcquireAccount should return promptly: aggregate admission does not wait for
// account capacity because the pool has no change-notification channel. A
// rejected account should return an *Error (or ErrRateLimited) so the caller
// can fail over to another account or return HTTP 429.
type AccountAdmission interface {
	AcquireAccount(ctx context.Context, accountID string) (release func(), err error)
}

// AccountCallbacks is a callback-style AccountAdmission adapter. It is useful
// for wiring executor.Pool.Acquire/Release without importing executor here.
//
// A zero AcquireFunc disables account admission. A nil ReleaseFunc is treated
// as a no-op (useful only for tests or read-only probes). The returned release
// function is wrapped in sync.Once, so the raw callback is invoked at most once
// even if callers release repeatedly or concurrently.
type AccountCallbacks struct {
	AcquireFunc AccountAcquireFunc
	ReleaseFunc AccountReleaseFunc
	RetryAfter  time.Duration
}

// NewAccountCallbacks constructs an adapter around executor.Pool-style
// callbacks.
func NewAccountCallbacks(acquire AccountAcquireFunc, release AccountReleaseFunc) AccountCallbacks {
	return AccountCallbacks{
		AcquireFunc: acquire,
		ReleaseFunc: release,
		RetryAfter:  DefaultRetryAfter,
	}
}

// AcquireAccount implements AccountAdmission.
func (a AccountCallbacks) AcquireAccount(ctx context.Context, accountID string) (func(), error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return noopRelease, err
	}
	if accountID == "" || a.AcquireFunc == nil {
		return noopRelease, nil
	}
	if !a.AcquireFunc(accountID) {
		return noopRelease, newRateLimitError(LayerAccount, accountID, 0, 0, a.RetryAfter, nil)
	}
	releaseFunc := a.ReleaseFunc
	var once sync.Once
	return func() {
		once.Do(func() {
			if releaseFunc != nil {
				releaseFunc(accountID)
			}
		})
	}, nil
}
