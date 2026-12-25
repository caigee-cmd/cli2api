package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Restart/backoff ownership: recovering, restarts, restartBackoff, recoverDone, runCtx.
// watchAccount is the Qoder child-exit path; in-process accounts have no watcher.

func (m *Manager) startAccountWithRecovery(ctx context.Context, account Account) error {
	err := m.startAccount(ctx, account)
	if err != nil && !errors.Is(err, errManagerClosed) && m.runCtx.Err() == nil {
		m.beginAccountRecovery(account.ID, err)
	}
	return err
}

func (m *Manager) beginAccountRecovery(id string, startErr error) {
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
	epoch := m.startEpoch[id]
	m.recoverDone.Add(1)
	go m.recoverAccount(id, epoch, restarts, backoffLevel, message)
	m.mu.Unlock()
	m.applyHealthObservation(context.Background(), id, 0, AccountHealthObservation{
		Restarts: restarts, LastError: message, Status: "dead", Kind: KindUnavailable,
	})
	m.setRecoveryState(id, epoch, "dead", time.Now().Add(m.restartDelay(backoffLevel)), backoffLevel, message)
}

// setRecoveryState writes recovery state only if no external start has
// claimed the account since this recovery pass captured epoch. The global
// Manager lock is never held while the state machine / pool projection runs;
// the state machine's epoch fence closes the check/apply race.
func (m *Manager) setRecoveryState(id string, epoch uint64, state string, nextRestartAt time.Time, backoffLevel int, message string) bool {
	m.mu.Lock()
	current := m.startEpoch[id] == epoch
	m.mu.Unlock()
	if !current {
		return false
	}
	if m.accountState != nil {
		_, accepted := m.accountState.Apply(context.Background(), AccountEvent{
			AccountID: id,
			Kind:      AccountEventWorker,
			Epoch:     epoch,
			Source:    AccountEventSourceWorker,
			Worker: &AccountWorkerObservation{
				State: state, NextRestartAt: nextRestartAt, BackoffLevel: backoffLevel, LastError: message,
			},
		})
		return accepted
	}
	m.pool.SetRuntimeState(id, state, nextRestartAt, backoffLevel, message)
	return true
}

func (m *Manager) recoveryEpochCurrent(id string, epoch uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.startEpoch[id] == epoch
}

func (m *Manager) recoverAccount(id string, epoch uint64, restarts, backoffLevel int, message string) {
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
			m.beginAccountRecovery(id, errors.New(pending))
		}
		m.recoverDone.Done()
	}()

	if !m.recoveryEpochCurrent(id, epoch) {
		return
	}
	_ = m.store.Observe(context.Background(), id, "", "dead", message, KindUnavailable)

	for {
		if m.runCtx.Err() != nil || !m.recoveryEpochCurrent(id, epoch) {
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

		if m.runCtx.Err() != nil || !m.recoveryEpochCurrent(id, epoch) {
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
			if m.startEpoch[id] != epoch {
				m.mu.Unlock()
				return
			}
			m.restarts[id]++
			restarts = m.restarts[id]
			m.mu.Unlock()
			continue
		}

		if m.runCtx.Err() != nil || !m.recoveryEpochCurrent(id, epoch) {
			return
		}
		// Recovery owns the attempt, so it calls the internal start without
		// bumping the epoch it is checking against.
		err = m.startAccountInternal(m.runCtx, account)
		if err == nil || errors.Is(err, errManagerClosed) || m.runCtx.Err() != nil {
			return
		}
		message = err.Error()
		m.mu.Lock()
		if m.startEpoch[id] != epoch {
			m.mu.Unlock()
			return
		}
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

const defaultWorkerStartupTimeout = 2 * time.Minute

func (m *Manager) watchAccount(id string, process ManagedProcess) {
	defer m.watchWG.Done()
	startupTimeout := m.config.StartupTimeout
	if startupTimeout <= 0 {
		startupTimeout = defaultWorkerStartupTimeout
	}
	startupTimer := time.NewTimer(startupTimeout)
	defer startupTimer.Stop()
	startupC := startupTimer.C
	var exitErr error
	for {
		select {
		case exitErr = <-process.Done():
			m.mu.Lock()
			if m.processes[id] != process {
				m.mu.Unlock()
				return
			}
			delete(m.processes, id)
			m.releasePortLocked(id)
			m.mu.Unlock()
			message := "account daemon exited"
			if exitErr != nil {
				message = exitErr.Error()
			}
			m.beginAccountRecovery(id, errors.New(message))
			return
		case <-m.runCtx.Done():
			return
		case <-startupC:
			startupC = nil
			item, ok := m.pool.ByID(id)
			if !ok || item.RuntimeState == "ready" || item.RuntimeState == "hot" || item.RuntimeState == "dead" ||
				(item.Ready != nil && *item.Ready) {
				continue
			}
			// The process may be alive and serving /health while still
			// warming up or waiting for login. Only restart when the port is
			// genuinely unreachable past the startup deadline.
			probeCtx, cancel := context.WithTimeout(m.runCtx, 2*time.Second)
			alive, _ := m.probeHealthOnly(probeCtx, item)
			cancel()
			if alive || m.runCtx.Err() != nil {
				continue
			}
			m.mu.Lock()
			if m.processes[id] != process {
				m.mu.Unlock()
				return
			}
			delete(m.processes, id)
			m.mu.Unlock()
			m.pool.Remove(id)
			m.applyWorkerObservation(context.Background(), id, m.currentStartEpoch(id), AccountWorkerObservation{
				State: "stopped", LastError: fmt.Sprintf("worker startup timed out after %s", startupTimeout),
			})
			_ = process.Stop()
			m.mu.Lock()
			m.releasePortLocked(id)
			m.mu.Unlock()
			m.beginAccountRecovery(id, fmt.Errorf("worker startup timed out after %s", startupTimeout))
			return
		}
	}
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
