package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// WorkerAdmin coordinates worker readiness and authoritative credential sync.
// HTTP status/body are opaque worker protocol results, not public handlers.
func (m *Manager) WorkerAdmin(ctx context.Context, input providers.AdminRequest) (providers.AdminResponse, error) {
	fail := func(code string, err error) (providers.AdminResponse, error) {
		return providers.AdminResponse{}, &providers.ActionError{Code: code, Err: err}
	}
	providerID := ""
	if item, ok := m.pool.ByID(input.AccountID); ok {
		providerID = item.Provider
	}
	worker := m.workerRuntimeFor(providerID)
	if worker == nil {
		return fail("worker_unavailable", errors.New("no child-process worker runtime registered"))
	}
	spec, ok := worker.AdminAction(input.Action)
	if !ok {
		return fail("not_found", fmt.Errorf("unknown account action"))
	}
	url, running := m.AccountURL(input.AccountID)
	if !running || strings.TrimSpace(url) == "" {
		return fail("account_not_running", providers.ErrAccountNotRunning)
	}
	if spec.WaitForAuthManager {
		ready, err := worker.WaitForAuthManager(ctx, func() (string, bool) { return url, true }, m.ProxyAPIKey(), 90*time.Second, 200*time.Millisecond)
		if err != nil {
			return fail("not_ready", err)
		}
		url = ready
	}
	status, header, body, err := worker.WorkerAdmin(ctx, url, input.AccountID, m.ProxyAPIKey(), input.Method, spec.Path, input.ContentType, input.Body)
	if err != nil {
		var transport providers.TransportError
		if errors.As(err, &transport) {
			return fail("worker_unavailable", err)
		}
		return fail("worker_request_failed", err)
	}
	if status < 300 {
		if authType := worker.LoginCompleteAuthType(spec.SyncAuth, body); authType != "" {
			if err := m.SyncCredential(ctx, input.AccountID, authType); err != nil {
				return fail("credential_sync_failed", err)
			}
		}
	}
	return providers.AdminResponse{Status: status, Header: header, Body: body}, nil
}
