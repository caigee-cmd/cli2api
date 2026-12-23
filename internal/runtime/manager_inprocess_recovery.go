package runtime

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

const (
	inProcessRecoveryProbeTimeout = 15 * time.Second
	inProcessRecoveryPerTick      = 2
)

// inProcessRecoveryBackoff is indexed after a failed recovery probe. The first
// attempt waits two minutes so it does not race the startup/manual refresh that
// observed the outage. Repeated failures then back off to a 30-minute ceiling.
var inProcessRecoveryBackoff = [...]time.Duration{
	2 * time.Minute,
	5 * time.Minute,
	15 * time.Minute,
	30 * time.Minute,
}

type inProcessRecoveryState struct {
	next     time.Time
	failures int
}

func inProcessRecoveryDelay(failures int) time.Duration {
	if failures <= 0 {
		return inProcessRecoveryBackoff[0]
	}
	index := failures
	if index >= len(inProcessRecoveryBackoff) {
		index = len(inProcessRecoveryBackoff) - 1
	}
	return inProcessRecoveryBackoff[index]
}

// recoverUnreadyInProcess repairs the one lifecycle gap left by the worker
// watchdog: in-process adapters have no child process to ping, so a transient
// DNS/timeout/5xx Probe error used to leave the pool item unready until an
// operator clicked Refresh. This sweep is deliberately maintenance-only. It
// examines at most two due accounts per tick, probes sequentially, and applies
// per-account exponential backoff, so failures cannot create a hot-path retry
// or upstream storm.
//
// A persisted login_required/auth account is never automatically probed here.
// Re-authentication remains an explicit credential change followed by the
// normal start/manual-refresh path; a transient outage is the only state this
// sweep may promote back to ready.
func (manager *Manager) recoverUnreadyInProcess(ctx context.Context, now time.Time) {
	if manager == nil || manager.pool == nil || manager.store == nil || manager.providers == nil || ctx.Err() != nil {
		return
	}
	if !manager.inProcessRecoveryMu.TryLock() {
		return
	}
	defer manager.inProcessRecoveryMu.Unlock()

	type candidate struct {
		id string
	}
	seen := make(map[string]struct{}, manager.pool.Counts().Items)
	ready := make([]string, 0)
	candidates := make([]candidate, 0)
	manager.pool.ForEach(func(item Item) bool {
		if item.Runtime != string(providers.RuntimeInProcess) {
			return true
		}
		seen[item.ID] = struct{}{}
		if item.Ready == nil || *item.Ready || (item.Hot != nil && *item.Hot) {
			ready = append(ready, item.ID)
			return true
		}
		candidates = append(candidates, candidate{id: item.ID})
		return true
	})

	manager.mu.Lock()
	for _, id := range ready {
		delete(manager.inProcessRecovery, id)
	}
	for id := range manager.inProcessRecovery {
		if _, ok := seen[id]; !ok {
			delete(manager.inProcessRecovery, id)
		}
	}
	manager.mu.Unlock()

	examined := 0
	probed := 0
	for _, candidate := range candidates {
		if examined >= inProcessRecoveryPerTick || ctx.Err() != nil {
			return
		}

		manager.mu.Lock()
		state, scheduled := manager.inProcessRecovery[candidate.id]
		manager.mu.Unlock()
		if scheduled && now.Before(state.next) {
			continue
		}

		item, ok := manager.pool.ByID(candidate.id)
		if !ok || item.Runtime != string(providers.RuntimeInProcess) {
			manager.clearInProcessRecovery(candidate.id)
			continue
		}
		adapter, ok := manager.providers.Get(item.Provider)
		if !ok || adapter.Prober == nil {
			manager.clearInProcessRecovery(candidate.id)
			continue
		}

		examined++
		account, err := manager.store.Get(ctx, candidate.id)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("in-process recovery: load account %s: %v", candidate.id, err)
			manager.deferInProcessRecovery(candidate.id, now.Add(30*time.Second), state.failures)
			continue
		}
		if !account.Enabled || account.Status == "login_required" || account.LastErrorKind == KindAuth {
			manager.clearInProcessRecovery(candidate.id)
			continue
		}

		// A manual refresh may have recovered the account while this sweep was
		// loading the stored row. Re-read the live item before any upstream I/O.
		item, ok = manager.pool.ByID(candidate.id)
		if !ok || item.Runtime != string(providers.RuntimeInProcess) ||
			(item.Ready != nil && (*item.Ready || (item.Hot != nil && *item.Hot))) {
			manager.clearInProcessRecovery(candidate.id)
			continue
		}

		if !scheduled {
			// The startup/manual refresh just failed. Give it a quiet window
			// before the first automatic repair attempt.
			manager.deferInProcessRecovery(candidate.id, now.Add(inProcessRecoveryDelay(0)), 0)
			continue
		}

		if probed > 0 && !sleepMaintenanceGap(ctx, candidate.id, maintenanceAccountGap) {
			return
		}
		probeCtx, cancel := context.WithTimeout(ctx, inProcessRecoveryProbeTimeout)
		probeErr := manager.refreshInProcessAutomatic(probeCtx, item)
		cancel()
		probed++
		if ctx.Err() != nil {
			return
		}

		recovered, stillPresent := manager.pool.ByID(candidate.id)
		if !stillPresent || recovered.Runtime != string(providers.RuntimeInProcess) {
			manager.clearInProcessRecovery(candidate.id)
			continue
		}
		if recovered.Ready != nil && (*recovered.Ready || (recovered.Hot != nil && *recovered.Hot)) {
			manager.clearInProcessRecovery(candidate.id)
			log.Printf("in-process recovery: account %s recovered after a transient probe failure", candidate.id)
			continue
		}
		if providers.IsAuthFailure(probeErr) || inProcessLastErrorIsAuth(adapter, recovered.LastError) {
			manager.clearInProcessRecovery(candidate.id)
			continue
		}

		nextFailures := state.failures + 1
		manager.deferInProcessRecovery(candidate.id, now.Add(inProcessRecoveryDelay(nextFailures)), nextFailures)
	}
}

func inProcessLastErrorIsAuth(adapter providers.Adapter, lastError string) bool {
	if strings.TrimSpace(lastError) == "" || adapter.Classifier == nil {
		return false
	}
	return adapter.Classifier.Classify(0, lastError).Kind == KindAuth
}

func (manager *Manager) clearInProcessRecovery(accountID string) {
	if manager == nil || strings.TrimSpace(accountID) == "" {
		return
	}
	manager.mu.Lock()
	delete(manager.inProcessRecovery, accountID)
	manager.mu.Unlock()
}

func (manager *Manager) deferInProcessRecovery(accountID string, next time.Time, failures int) {
	if manager == nil || strings.TrimSpace(accountID) == "" {
		return
	}
	manager.mu.Lock()
	if manager.inProcessRecovery == nil {
		manager.inProcessRecovery = map[string]inProcessRecoveryState{}
	}
	manager.inProcessRecovery[accountID] = inProcessRecoveryState{next: next, failures: failures}
	manager.mu.Unlock()
}
