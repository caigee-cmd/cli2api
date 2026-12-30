package qoder

import (
	"context"
	"time"

	legacy "github.com/caigee-cmd/cli2api/internal/providers/qoder"
)

// Re-export worker-wait helpers so app/api do not import providers/qoder.

var ErrWorkerNotWarm = legacy.ErrWorkerNotWarm

const PATCredentialFormat = legacy.PATCredentialFormat

func WaitForAuthManager(ctx context.Context, lookup func() (string, bool), proxyAPIKey string, timeout, interval time.Duration) (string, error) {
	return legacy.WaitForAuthManager(ctx, lookup, proxyAPIKey, timeout, interval)
}
