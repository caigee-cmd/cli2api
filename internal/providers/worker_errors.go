package providers

import (
	"context"
	"fmt"
)

// TransportError wraps a failed hop to a child-process worker (or similar
// upstream transport). Runtime catalog/login logging type-asserts this without
// importing a concrete provider package.
type TransportError struct {
	Err error
}

func (e TransportError) Error() string {
	if e.Err == nil {
		return "worker transport error"
	}
	return e.Err.Error()
}

func (e TransportError) Unwrap() error { return e.Err }

// HTTPStatusError is a non-2xx worker/admin response with an optional body
// snippet for operators.
type HTTPStatusError struct {
	Op     string
	Status int
	Body   string
}

func (e HTTPStatusError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("worker %s status %d body=%q", e.Op, e.Status, RedactUpstreamBody(e.Body, 256))
	}
	return fmt.Sprintf("worker %s status %d", e.Op, e.Status)
}

// WorkerLiveness is optional on Prober-backed adapters that still run a
// child-process worker. Alive means the daemon answered /health with ok=true;
// ready=false still counts as alive (warming / waiting for login).
type WorkerLiveness interface {
	WorkerAlive(ctx context.Context, accountID string) (alive bool, err error)
}
