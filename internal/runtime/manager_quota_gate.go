package runtime

import (
	"context"
	"sync"
)

// quotaFetchGate serializes quota samples for one account. Every entry point
// (boot probe, manual/console refresh, maintenance sweep, check-in, forced
// post-check-in snapshot, legacy worker, and the FEFO after-use refresher)
// funnels through this gate and the same publishQuotaSample order.
type quotaFetchGate struct {
	ch chan struct{}
	// refs counts the holder plus all waiters. The map entry is dropped when
	// the last participant leaves, keeping the table bounded by active probes.
	refs int
}

// acquireQuotaFetch blocks until this account's gate is free or ctx ends.
// The returned release must be called exactly once after the fetch completes.
func (m *Manager) acquireQuotaFetch(ctx context.Context, accountID string) (func(), bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.quotaFetchMu.Lock()
	if m.quotaFetchGates == nil {
		m.quotaFetchGates = make(map[string]*quotaFetchGate)
	}
	gate := m.quotaFetchGates[accountID]
	if gate == nil {
		gate = &quotaFetchGate{ch: make(chan struct{}, 1)}
		m.quotaFetchGates[accountID] = gate
	}
	gate.refs++
	m.quotaFetchMu.Unlock()

	select {
	case gate.ch <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() {
				<-gate.ch
				m.releaseQuotaFetchRef(accountID, gate)
			})
		}, true
	case <-ctx.Done():
		m.releaseQuotaFetchRef(accountID, gate)
		return func() {}, false
	}
}

func (m *Manager) releaseQuotaFetchRef(accountID string, gate *quotaFetchGate) {
	m.quotaFetchMu.Lock()
	gate.refs--
	if gate.refs == 0 {
		if current, ok := m.quotaFetchGates[accountID]; ok && current == gate {
			delete(m.quotaFetchGates, accountID)
		}
	}
	m.quotaFetchMu.Unlock()
}
