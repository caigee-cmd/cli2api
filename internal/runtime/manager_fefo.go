package runtime

import (
	"context"
	"time"
)

// RefreshFEFOQuotaAfterUse is the legacy entry point for a public model under
// the global FEFO strategy.
func (m *Manager) RefreshFEFOQuotaAfterUse(accountID, publicModel string) {
	if m == nil || m.pool == nil || !m.pool.HasFEFOQuota(accountID, publicModel) {
		return
	}
	m.queueFEFOQuotaAfterUse(accountID)
}

// RefreshRouteQuotaAfterUse requests an asynchronous refresh after the whole
// response (including any SSE body) finishes. The model key and aggregate
// FEFO flag describe the actual dispatch, not the public model or other seats.
func (m *Manager) RefreshRouteQuotaAfterUse(accountID, concreteModel string, aggregateFEFO bool) {
	if m == nil || m.pool == nil || !m.pool.HasRouteFEFOQuota(accountID, concreteModel, aggregateFEFO) {
		return
	}
	m.queueFEFOQuotaAfterUse(accountID)
}

// Admission is per completion; fetching and coalescing are per account. An
// admitted completion during a fetch requests one trailing fetch, even if its
// model or strategy differs from the one that started the worker.
func (m *Manager) queueFEFOQuotaAfterUse(accountID string) {
	if m.runCtx == nil {
		return
	}
	m.mu.Lock()
	if m.runCtx.Err() != nil {
		m.mu.Unlock()
		return
	}
	if m.quotaAfterUse == nil {
		m.quotaAfterUse = map[string]bool{}
	}
	if _, running := m.quotaAfterUse[accountID]; running {
		m.quotaAfterUse[accountID] = true
		m.mu.Unlock()
		return
	}
	m.quotaAfterUse[accountID] = false
	m.quotaAfterUseDone.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.quotaAfterUseDone.Done()
		for {
			if item, ok := m.pool.FEFOQuotaAccount(accountID); ok {
				ctx, cancel := context.WithTimeout(m.runCtx, 10*time.Second)
				m.refreshQuotaOnly(ctx, item)
				cancel()
			}
			m.mu.Lock()
			if !m.quotaAfterUse[accountID] || m.runCtx.Err() != nil {
				delete(m.quotaAfterUse, accountID)
				m.mu.Unlock()
				return
			}
			m.quotaAfterUse[accountID] = false
			m.mu.Unlock()
		}
	}()
}
