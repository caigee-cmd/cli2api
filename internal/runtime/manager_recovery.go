package runtime

import (
	"context"
	"errors"
	"strings"
	"time"
)

// Restart/backoff ownership: recovering, restarts, restartBackoff, recoverDone, runCtx.
// watchAccount is the Qoder child-exit path; in-process accounts have no watcher.

func (m *Manager) startAccountWithRecovery(ctx context.Context, account Account) error {
	m.startMu.Lock()
	m.startEpoch[account.ID]++
	epoch := m.startEpoch[account.ID]
	m.startMu.Unlock()
	err := m.startAccount(ctx, account)
	if err != nil && !errors.Is(err, errManagerClosed) && m.runCtx.Err() == nil {
		m.beginAccountRecovery(account.ID, err, epoch)
	}
	return err
}

// recoveryOwns reports whether the recovery goroutine still owns this account.
// A control-path start bumps the epoch, which retires any older recovery loop.
func (m *Manager) recoveryOwns(id string, epoch uint64) bool {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	return m.startEpoch[id] == epoch
}

// setRecoveryState writes a dead/disabled state only while the recovery still
// owns the account. Holding startMu across the pool write makes the epoch check
// atomic with respect to a new control-path start: either the new start bumps
// first (this write is skipped), or it bumps after (its own Upsert wins).
func (m *Manager) setRecoveryState(id string, epoch uint64, state string, next time.Time, backoffLevel int, message string) bool {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	if m.startEpoch[id] != epoch {
		return false
	}
	m.pool.SetRuntimeState(id, state, next, backoffLevel, message)
	return true
}

func (m *Manager) beginAccountRecovery(id string, startErr error, epoch uint64) {
	if m == nil || m.store == nil || strings.TrimSpace(id) == "" {
		return
	}
	message := "account daemon failed to start"
	if startErr != nil {
		message = startErr.Error()
	}
	m.mu.Lock()
	if m.runCtx.Err() != nil {
		m.mu.Unlock()
		return
	}
	if m.recovering[id] {
		// A recovery goroutine is still unwinding (e.g. its startAccount just
		// registered a process that already exited). Remember the failure so
		// the goroutine re-enters recovery instead of dropping the crash.
		m.recoverPending[id] = message
		m.mu.Unlock()
		return
	}
	m.recovering[id] = true
	m.restarts[id]++
	restarts := m.restarts[id]
	if m.restartBackoff[id] < backoffMaxLevel {
		m.restartBackoff[id]++
	}
	backoffLevel := m.restartBackoff[id]
	m.recoverDone.Add(1)
	go m.recoverAccount(id, restarts, backoffLevel, message, epoch)
	m.mu.Unlock()
	m.setRecoveryState(id, epoch, "dead", time.Now().Add(m.restartDelay(backoffLevel)), backoffLevel, message)
}

func (m *Manager) currentStartEpoch(id string) uint64 {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	return m.startEpoch[id]
}

func (m *Manager) recoverAccount(id string, restarts, backoffLevel int, message string, epoch uint64) {
	defer func() {
		m.mu.Lock()
		hook := m.recoverUnwindHook
		m.mu.Unlock()
		if hook != nil {
			hook(id)
		}
		m.mu.Lock()
		delete(m.recovering, id)
		pending, again := m.recoverPending[id]
		delete(m.recoverPending, id)
		m.mu.Unlock()
		if again {
			m.beginAccountRecovery(id, errors.New(pending), m.currentStartEpoch(id))
		}
		m.recoverDone.Done()
	}()

	_ = m.store.Observe(context.Background(), id, "", "dead", message, KindUnavailable)

	for {
		if m.runCtx.Err() != nil || !m.recoveryOwns(id, epoch) {
			return
		}
		account, err := m.store.Get(m.runCtx, id)
		if errors.Is(err, ErrAccountNotFound) || (err == nil && !account.Enabled) {
			m.setRecoveryState(id, epoch, "disabled", time.Time{}, restarts, message)
			return
		}
		if err != nil {
			message = err.Error()
		}

		delay := m.restartDelay(backoffLevel)
		if !m.setRecoveryState(id, epoch, "dead", time.Now().Add(delay), backoffLevel, message) {
			return
		}
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-m.runCtx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return
		}

		if m.runCtx.Err() != nil || !m.recoveryOwns(id, epoch) {
			return
		}
		account, err = m.store.Get(m.runCtx, id)
		if errors.Is(err, ErrAccountNotFound) || (err == nil && !account.Enabled) {
			m.setRecoveryState(id, epoch, "disabled", time.Time{}, restarts, message)
			return
		}
		if err != nil {
			message = err.Error()
			m.mu.Lock()
			m.restarts[id]++
			restarts = m.restarts[id]
			m.mu.Unlock()
			continue
		}

		if m.runCtx.Err() != nil || !m.recoveryOwns(id, epoch) {
			return
		}
		err = m.startAccount(m.runCtx, account)
		if err == nil || errors.Is(err, errManagerClosed) || m.runCtx.Err() != nil {
			return
		}
		message = err.Error()
		m.mu.Lock()
		m.restarts[id]++
		restarts = m.restarts[id]
		if m.restartBackoff[id] < backoffMaxLevel {
			m.restartBackoff[id]++
		}
		backoffLevel = m.restartBackoff[id]
		m.mu.Unlock()
		_ = m.store.Observe(context.Background(), id, "", "dead", message, KindUnavailable)
	}
}
func (m *Manager) resetRestartBackoff(id string) {
	if m == nil || id == "" {
		return
	}
	m.mu.Lock()
	delete(m.restartBackoff, id)
	m.mu.Unlock()
}
func (m *Manager) watchAccount(id string, process ManagedProcess) {
	var exitErr error
	select {
	case exitErr = <-process.Done():
	case <-m.runCtx.Done():
		return
	}
	m.mu.Lock()
	if m.processes[id] != process {
		m.mu.Unlock()
		return
	}
	delete(m.processes, id)
	m.mu.Unlock()
	message := "account daemon exited"
	if exitErr != nil {
		message = exitErr.Error()
	}
	m.beginAccountRecovery(id, errors.New(message), m.currentStartEpoch(id))
}

func (m *Manager) restartDelay(level int) time.Duration {
	if level <= 0 {
		level = 1
	}
	delay := m.config.RestartDelay
	for step := 1; step < level && delay < m.config.RestartMaxDelay; step++ {
		if delay > m.config.RestartMaxDelay/2 {
			delay = m.config.RestartMaxDelay
			break
		}
		delay *= 2
	}
	if delay > m.config.RestartMaxDelay {
		return m.config.RestartMaxDelay
	}
	return delay
}
