package runtime

import (
	"context"
	"errors"
	"strings"
	"sync"
)

var errInProcessProbeObsolete = errors.New("in-process probe became obsolete")

// inProcessProbeGate serializes Probe/apply cycles for one account. refs counts
// the holder plus all waiters so the manager map is bounded by participants,
// not by account history. generation fences a waiter that was queued before a
// stop, disable, or delete.
type inProcessProbeGate struct {
	ch         chan struct{}
	applyMu    sync.Mutex
	refs       int
	generation uint64
}

type inProcessProbeLease struct {
	manager    *Manager
	accountID  string
	gate       *inProcessProbeGate
	generation uint64
	releaseOne sync.Once
}

// acquireInProcessProbe waits until this account's refresh gate is free or ctx
// ends. Cancellation while queued must not issue an upstream Probe.
func (m *Manager) acquireInProcessProbe(ctx context.Context, accountID string) (*inProcessProbeLease, bool) {
	accountID = strings.TrimSpace(accountID)
	if m == nil || accountID == "" {
		return nil, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, false
	}

	m.inProcessProbeMu.Lock()
	if m.inProcessProbeGates == nil {
		m.inProcessProbeGates = make(map[string]*inProcessProbeGate)
	}
	gate := m.inProcessProbeGates[accountID]
	if gate == nil {
		gate = &inProcessProbeGate{ch: make(chan struct{}, 1)}
		m.inProcessProbeGates[accountID] = gate
	}
	gate.refs++
	m.inProcessProbeMu.Unlock()
	gate.applyMu.Lock()
	generation := gate.generation
	gate.applyMu.Unlock()

	releaseRef := func() {
		m.releaseInProcessProbeRef(accountID, gate)
	}
	select {
	case gate.ch <- struct{}{}:
		// Both cases can be ready after cancellation. Re-check before handing out
		// the lease so a canceled waiter never reaches the upstream Probe.
		if err := ctx.Err(); err != nil {
			<-gate.ch
			releaseRef()
			return nil, false
		}
		return &inProcessProbeLease{
			manager: m, accountID: accountID, gate: gate, generation: generation,
		}, true
	case <-ctx.Done():
		releaseRef()
		return nil, false
	}
}

func (m *Manager) releaseInProcessProbeRef(accountID string, gate *inProcessProbeGate) {
	m.inProcessProbeMu.Lock()
	gate.refs--
	if gate.refs == 0 {
		if current, ok := m.inProcessProbeGates[accountID]; ok && current == gate {
			delete(m.inProcessProbeGates, accountID)
		}
	}
	m.inProcessProbeMu.Unlock()
}

func (l *inProcessProbeLease) release() {
	if l == nil || l.manager == nil || l.gate == nil {
		return
	}
	l.releaseOne.Do(func() {
		<-l.gate.ch
		l.manager.releaseInProcessProbeRef(l.accountID, l.gate)
	})
}

// isCurrent reports whether a stop/delete has not superseded this queued or
// active lease.
func (l *inProcessProbeLease) isCurrent() bool {
	if l == nil || l.manager == nil || l.gate == nil {
		return false
	}
	l.gate.applyMu.Lock()
	defer l.gate.applyMu.Unlock()
	return l.gate.generation == l.generation
}

// applyIfCurrent atomically fences a stop/delete against the short result-apply
// section. Network I/O stays outside both this per-account mutex and the map
// mutex.
func (l *inProcessProbeLease) applyIfCurrent(apply func() error) error {
	if l == nil || l.gate == nil {
		return errInProcessProbeObsolete
	}
	l.gate.applyMu.Lock()
	defer l.gate.applyMu.Unlock()
	if l.gate.generation != l.generation {
		return errInProcessProbeObsolete
	}
	return apply()
}

// invalidateInProcessProbe advances the account generation, invalidating both
// in-flight and queued leases. It deliberately does not remove the gate while
// references remain; releaseInProcessProbeRef removes it when the last
// participant leaves.
func (m *Manager) invalidateInProcessProbe(accountID string) {
	accountID = strings.TrimSpace(accountID)
	if m == nil || accountID == "" {
		return
	}
	m.inProcessProbeMu.Lock()
	gate := m.inProcessProbeGates[accountID]
	m.inProcessProbeMu.Unlock()
	if gate != nil {
		gate.applyMu.Lock()
		gate.generation++
		gate.applyMu.Unlock()
	}
	m.clearInProcessRecovery(accountID)
}
