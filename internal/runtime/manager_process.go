package runtime

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Child-process lifecycle. HOME/CLI/daemon spawn live in providers/qoder;
// this file owns process tables, restart, and pool upsert.

// allocatePortLocked hands out a worker port from the configured range,
// preferring released ports before advancing the cursor and wrapping at 65535.
// Caller must hold m.mu.
func (m *Manager) allocatePortLocked(accountID string) (int, error) {
	base := m.config.BasePort
	if base <= 0 || base > 65535 {
		base = 32100
	}
	if m.usedPorts == nil {
		m.usedPorts = map[int]string{}
	}
	if m.ports == nil {
		m.ports = map[string]int{}
	}
	for len(m.freePorts) > 0 {
		port := m.freePorts[len(m.freePorts)-1]
		m.freePorts = m.freePorts[:len(m.freePorts)-1]
		if port < base || port > 65535 {
			continue
		}
		if _, used := m.usedPorts[port]; used {
			continue
		}
		m.usedPorts[port] = accountID
		m.ports[accountID] = port
		return port, nil
	}
	span := 65536 - base
	start := m.nextPort
	if start < base || start > 65535 {
		start = base
	}
	for offset := 0; offset < span; offset++ {
		port := base + (start-base+offset)%span
		if _, used := m.usedPorts[port]; used {
			continue
		}
		m.usedPorts[port] = accountID
		m.ports[accountID] = port
		m.nextPort = base + (port-base+1)%span
		return port, nil
	}
	return 0, fmt.Errorf("no worker ports available in range %d-65535", base)
}

// releasePortLocked returns accountID's port to the allocator. Caller must hold m.mu.
func (m *Manager) releasePortLocked(accountID string) {
	port, ok := m.ports[accountID]
	if !ok {
		return
	}
	delete(m.ports, accountID)
	if owner, used := m.usedPorts[port]; used && owner == accountID {
		delete(m.usedPorts, port)
	}
	if len(m.freePorts) < 1024 {
		m.freePorts = append(m.freePorts, port)
	}
}

// releasePortValueLocked releases one specific reservation without touching a
// newer port another attempt may have stored for the same account.
func (m *Manager) releasePortValueLocked(accountID string, port int) {
	if owner, used := m.usedPorts[port]; used && owner == accountID {
		delete(m.usedPorts, port)
	}
	if current, ok := m.ports[accountID]; ok && current == port {
		delete(m.ports, accountID)
	}
	if len(m.freePorts) < 1024 {
		m.freePorts = append(m.freePorts, port)
	}
}

// stopChildProcess removes a child process from the table, stops it, and only
// then releases its port so a replacement cannot race the old listener.
func (m *Manager) stopChildProcess(id string) error {
	m.mu.Lock()
	process := m.processes[id]
	delete(m.processes, id)
	m.mu.Unlock()
	var stopErr error
	if process != nil {
		stopErr = process.Stop()
	}
	m.mu.Lock()
	m.releasePortLocked(id)
	m.mu.Unlock()
	return stopErr
}

func (m *Manager) ReplaceProxyAPIKey(ctx context.Context, key string) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	previousKey := m.config.ProxyAPIKey
	m.config.ProxyAPIKey = key
	ids := make([]string, 0, len(m.processes))
	for id := range m.processes {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	// Never call the store while holding the global Manager lock.
	accounts := make([]Account, 0, len(ids))
	for _, id := range ids {
		account, err := m.store.Get(ctx, id)
		if err != nil {
			m.restoreProxyAPIKeyConfig(previousKey)
			return err
		}
		if account.Enabled {
			accounts = append(accounts, account)
		}
	}
	// Push to the starter outside the manager lock; the default starter is the
	// pointer *ExecStarter, so assert the behavior interface rather than the
	// concrete (and never-matching) value type.
	if starter, ok := m.starter.(APIKeyConfigurableStarter); ok {
		starter.SetProxyAPIKey(key)
	}
	restarted := make([]Account, 0, len(accounts))
	for _, account := range accounts {
		restarted = append(restarted, account)
		if err := m.stopAccount(account.ID); err != nil {
			return m.rollbackProxyAPIKeyReload(ctx, previousKey, restarted, err)
		}
		if err := m.startAccountWithRecovery(ctx, account); err != nil {
			return m.rollbackProxyAPIKeyReload(ctx, previousKey, restarted, err)
		}
	}
	return nil
}

func (m *Manager) rollbackProxyAPIKeyReload(ctx context.Context, previousKey string, accounts []Account, cause error) error {
	m.restoreProxyAPIKeyConfig(previousKey)
	var rollbackErr error
	for i := len(accounts) - 1; i >= 0; i-- {
		account := accounts[i]
		if err := m.stopAccount(account.ID); err != nil {
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("stop account %s during proxy API key rollback: %w", account.ID, err))
			continue
		}
		if err := m.startAccountWithRecovery(ctx, account); err != nil {
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("restart account %s during proxy API key rollback: %w", account.ID, err))
		}
	}
	if rollbackErr != nil {
		return errors.Join(cause, fmt.Errorf("proxy API key rollback incomplete: %w", rollbackErr))
	}
	return cause
}

// restoreProxyAPIKeyConfig rolls the manager and starter configuration back
// after a partial ReplaceProxyAPIKey failure so future worker starts do not
// inherit a key that SQLite and the live verifier never committed.
func (m *Manager) restoreProxyAPIKeyConfig(previousKey string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.config.ProxyAPIKey = previousKey
	m.mu.Unlock()
	if starter, ok := m.starter.(APIKeyConfigurableStarter); ok {
		starter.SetProxyAPIKey(previousKey)
	}
}

func (m *Manager) startAccount(ctx context.Context, account Account) error {
	// A new run generation fences Probe results captured from the previous
	// item, including an explicit stop/start that reuses the same account ID.
	m.invalidateInProcessProbe(account.ID)
	if m.accountState != nil {
		m.accountState.SeedAccount(account)
	}
	// An explicit start takes ownership from any in-flight recovery pass. The
	// durable state-machine epoch is the floor so a restart never reuses an
	// epoch that persisted worker events still reference.
	epoch := m.nextStartEpoch(account.ID)
	if m.accountState != nil {
		m.accountState.AdvanceEpoch(account.ID, epoch)
	}
	return m.startAccountInternal(ctx, account)
}

func (m *Manager) ensureNoChildWorker(accountID string) error {
	if err := m.stopChildProcess(accountID); err != nil {
		return err
	}
	runtimeDir := filepath.Join(m.config.DataDir, "runtime", accountID)
	if err := os.RemoveAll(runtimeDir); err != nil {
		log.Printf("cleanup legacy worker home account=%s: %v", accountID, err)
	}
	return nil
}

func (m *Manager) startAccountInternal(ctx context.Context, account Account) error {
	descriptor, _, err := providers.Resolve(account.Provider, account.ProviderRegion)
	if err != nil {
		return err
	}
	epoch := m.currentStartEpoch(account.ID)
	if descriptor.Runtime == providers.RuntimeInProcess {
		if err := m.ensureNoChildWorker(account.ID); err != nil {
			return err
		}
		if m.runCtx.Err() != nil {
			return errManagerClosed
		}
		m.pool.Upsert(Item{
			ID: account.ID, Provider: descriptor.ID, Region: account.ProviderRegion,
			Runtime: string(descriptor.Runtime), NoCooldown: account.NoCooldown,
			AvailableStart: account.AvailableStart, AvailableEnd: account.AvailableEnd,
			AvailableTimezone: account.AvailableTimezone, AvailableDays: account.AvailableDays,
			Weight: NormalizeWeight(account.Priority), MaxInFlight: account.MaxInFlight, Quota: account.Quota, CreditFloor: account.CreditFloor, PercentFloor: account.PercentFloor,
			EnabledModels: account.EnabledModels, ModelsRestricted: account.ModelsRestricted,
			RuntimeState: "starting",
		})
		m.applyWorkerObservation(ctx, account.ID, epoch, AccountWorkerObservation{
			Runtime: string(descriptor.Runtime), State: "starting",
		})
		return nil
	}
	// Providers that keep a legacy child-process worker can declare a stored
	// credential format that runs fully in-process instead (Qoder PAT accounts
	// signing/fetching through the adapter). Skip the per-account Node+WASM
	// worker spawn for those accounts; legacy blobs fall through to the worker
	// path until the operator re-logs them. A live legacy worker for the same
	// account is stopped and its HOME removed so it cannot keep running or
	// leave credentials behind after the PAT conversion.
	worker := m.workerRuntimeFor(descriptor.ID)
	if worker != nil && m.accountUsesInProcessCredential(ctx, account.ID, worker) {
		log.Printf("[%s] account %s: in-process credential stored, skipping worker spawn", descriptor.ID, account.ID)
		if err := m.ensureNoChildWorker(account.ID); err != nil {
			return err
		}
		if m.runCtx.Err() != nil {
			return errManagerClosed
		}
		ready := true
		m.pool.Upsert(Item{
			ID: account.ID, Provider: descriptor.ID, Region: account.ProviderRegion,
			Runtime: string(providers.RuntimeInProcess), NoCooldown: account.NoCooldown,
			AvailableStart: account.AvailableStart, AvailableEnd: account.AvailableEnd,
			AvailableTimezone: account.AvailableTimezone, AvailableDays: account.AvailableDays,
			Weight: NormalizeWeight(account.Priority), MaxInFlight: account.MaxInFlight, Quota: account.Quota, CreditFloor: account.CreditFloor, PercentFloor: account.PercentFloor,
			EnabledModels: account.EnabledModels, ModelsRestricted: account.ModelsRestricted,
			Ready: &ready, RuntimeState: "ready",
		})
		m.applyWorkerObservation(ctx, account.ID, epoch, AccountWorkerObservation{
			Runtime: string(providers.RuntimeInProcess), State: "ready",
		})
		return nil
	}
	m.mu.Lock()
	if m.runCtx.Err() != nil {
		m.mu.Unlock()
		return errManagerClosed
	}
	if _, exists := m.processes[account.ID]; exists {
		m.mu.Unlock()
		return nil
	}
	// A port reservation without a process means another start for this
	// account is still spawning. Do not spawn a second worker.
	if _, reserved := m.ports[account.ID]; reserved {
		m.mu.Unlock()
		return nil
	}
	port, err := m.allocatePortLocked(account.ID)
	if err != nil {
		m.mu.Unlock()
		return fmt.Errorf("start account %s: %w", account.ID, err)
	}
	m.mu.Unlock()
	notReady := false
	m.pool.Upsert(Item{
		ID: account.ID, Provider: descriptor.ID, Region: account.ProviderRegion,
		Runtime: string(descriptor.Runtime), NoCooldown: account.NoCooldown,
		AvailableStart: account.AvailableStart, AvailableEnd: account.AvailableEnd,
		AvailableTimezone: account.AvailableTimezone, AvailableDays: account.AvailableDays,
		Weight: NormalizeWeight(account.Priority), MaxInFlight: account.MaxInFlight, Quota: account.Quota, CreditFloor: account.CreditFloor, PercentFloor: account.PercentFloor,
		EnabledModels: account.EnabledModels, ModelsRestricted: account.ModelsRestricted,
		Ready: &notReady, RuntimeState: "starting",
	})
	m.applyWorkerObservation(ctx, account.ID, epoch, AccountWorkerObservation{
		Runtime: string(descriptor.Runtime), State: "starting",
	})

	if worker == nil {
		m.mu.Lock()
		m.releasePortValueLocked(account.ID, port)
		m.mu.Unlock()
		return fmt.Errorf("start account %s: no child-process worker runtime registered", account.ID)
	}
	home := filepath.Join(m.config.DataDir, "runtime", account.ID)
	if err := worker.MaterializeHome(ctx, nativeCredentialStore{store: m.store}, account.ID, account.ProviderRegion, home); err != nil {
		m.mu.Lock()
		m.releasePortValueLocked(account.ID, port)
		m.mu.Unlock()
		return err
	}
	process, err := m.starter.Start(ctx, account, home, port)
	if err != nil {
		m.mu.Lock()
		m.releasePortValueLocked(account.ID, port)
		m.mu.Unlock()
		return fmt.Errorf("start account %s: %w", account.ID, err)
	}
	m.mu.Lock()
	if m.runCtx.Err() != nil {
		m.mu.Unlock()
		_ = process.Stop()
		m.mu.Lock()
		m.releasePortValueLocked(account.ID, port)
		m.mu.Unlock()
		return errManagerClosed
	}
	if _, exists := m.processes[account.ID]; exists {
		m.mu.Unlock()
		_ = process.Stop()
		m.mu.Lock()
		m.releasePortValueLocked(account.ID, port)
		m.mu.Unlock()
		return nil
	}
	m.processes[account.ID] = process
	restarts := m.restarts[account.ID]
	m.watchWG.Add(1)
	m.mu.Unlock()
	m.pool.Upsert(Item{
		ID: account.ID, URL: process.URL(), Provider: descriptor.ID,
		Region: account.ProviderRegion, Runtime: string(descriptor.Runtime), Restarts: restarts, NoCooldown: account.NoCooldown,
		AvailableStart: account.AvailableStart, AvailableEnd: account.AvailableEnd,
		AvailableTimezone: account.AvailableTimezone, AvailableDays: account.AvailableDays,
		Weight: NormalizeWeight(account.Priority), MaxInFlight: account.MaxInFlight, Quota: account.Quota, CreditFloor: account.CreditFloor, PercentFloor: account.PercentFloor,
		EnabledModels: account.EnabledModels, ModelsRestricted: account.ModelsRestricted,
		Ready: &notReady, RuntimeState: "starting",
	})
	m.applyWorkerObservation(ctx, account.ID, epoch, AccountWorkerObservation{
		Runtime: string(descriptor.Runtime), URL: process.URL(), Restarts: restarts, State: "starting",
	})
	go m.watchAccount(account.ID, process)
	return nil
}

type ExecStarter struct {
	mu sync.Mutex
	// Config is initial configuration; after first use access it through methods.
	Config ManagerConfig
	inner  providers.WorkerStarter
}

func NewExecStarter(config ManagerConfig) *ExecStarter {
	s := &ExecStarter{Config: config}
	if worker := providers.DefaultWorkerRuntime(); worker != nil {
		s.inner = worker.NewWorkerStarter(workerStartConfig(config))
	}
	return s
}

// ensureInnerLocked is called with s.mu held.
func (s *ExecStarter) ensureInnerLocked() providers.WorkerStarter {
	if s.inner == nil {
		if worker := providers.DefaultWorkerRuntime(); worker != nil {
			s.inner = worker.NewWorkerStarter(workerStartConfig(s.Config))
		}
	}
	return s.inner
}

func (s *ExecStarter) ConfigSnapshot() ManagerConfig {
	if s == nil {
		return ManagerConfig{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Config
}

func (s *ExecStarter) SetProxyURL(value string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Config.ProxyURL = strings.TrimSpace(value)
	if inner := s.ensureInnerLocked(); inner != nil {
		inner.SetProxyURL(value)
	}
}

func (s *ExecStarter) SetProxyAPIKey(value string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Config.ProxyAPIKey = value
	if inner := s.ensureInnerLocked(); inner != nil {
		inner.SetProxyAPIKey(value)
	}
}

func (s *ExecStarter) Start(ctx context.Context, account Account, home string, port int) (ManagedProcess, error) {
	if s == nil {
		s = NewExecStarter(ManagerConfig{})
	}
	s.mu.Lock()
	inner := s.ensureInnerLocked()
	s.mu.Unlock()
	if inner == nil {
		return nil, fmt.Errorf("no child-process worker runtime registered")
	}
	process, err := inner.Start(ctx, workerAccount(account), home, port)
	if err != nil {
		return nil, err
	}
	return process, nil
}

func StarterEnv(config ManagerConfig, account Account, home string, port int) ([]string, error) {
	worker := providers.DefaultWorkerRuntime()
	if worker == nil {
		return nil, fmt.Errorf("no child-process worker runtime registered")
	}
	return worker.StarterEnv(workerStartConfig(config), workerAccount(account), home, port)
}

func QoderRuntimeSpec(cfg ManagerConfig, account Account, home string) (cliPath, site, configDir, configEnv string, err error) {
	worker := providers.DefaultWorkerRuntime()
	if worker == nil {
		return "", "", "", "", fmt.Errorf("no child-process worker runtime registered")
	}
	spec, err := worker.RuntimePaths(workerStartConfig(cfg), account.ProviderRegion, home)
	if err != nil {
		return "", "", "", "", err
	}
	return spec.CLIPath, spec.Site, spec.ConfigDir, spec.ConfigEnv, nil
}

func (m *Manager) ReloadProxyURL(ctx context.Context, value string) error {
	// Serialize reloads so concurrent PATCHes cannot interleave stop/start.
	m.proxyReloadMu.Lock()
	defer m.proxyReloadMu.Unlock()

	value = strings.TrimSpace(value)

	m.mu.Lock()
	unchanged := strings.TrimSpace(m.config.ProxyURL) == value
	// Skip only when nothing changed AND the running workers already match the
	// desired value. A previous failure leaves proxyReloadPending set, so the
	// same value can be retried.
	if unchanged && !m.proxyReloadPending {
		m.mu.Unlock()
		return nil
	}
	m.config.ProxyURL = value
	m.proxyReloadPending = true
	m.mu.Unlock()

	// Push to the starter outside the manager lock so we never nest the
	// manager lock around the starter lock.
	if starter, ok := m.starter.(ProxyConfigurableStarter); ok {
		starter.SetProxyURL(value)
	}

	accounts, err := m.store.List(ctx)
	if err != nil {
		return err
	}
	var joined error
	for _, account := range accounts {
		if !m.shouldRestartForGlobalProxy(ctx, account) {
			continue
		}
		if err := m.stopAccount(account.ID); err != nil {
			joined = errors.Join(joined, fmt.Errorf("stop account %s: %w", account.ID, err))
			continue
		}
		if err := m.startAccountWithRecovery(ctx, account); err != nil {
			joined = errors.Join(joined, fmt.Errorf("restart account %s: %w", account.ID, err))
		}
	}

	// Clear the pending flag only when every worker switched successfully, so a
	// later identical PATCH retries the ones that failed.
	if joined == nil {
		m.mu.Lock()
		m.proxyReloadPending = false
		m.mu.Unlock()
	}
	return joined
}

// shouldRestartForGlobalProxy reports whether a global proxy change must
// restart the account's worker: only enabled child-process accounts with no
// per-account proxy inherit the global setting. PAT / in-process credentials
// (qoder-pat-v1) skip the restart — there is no worker process to recycle.
func (m *Manager) shouldRestartForGlobalProxy(ctx context.Context, account Account) bool {
	descriptor, _, err := providers.Resolve(account.Provider, account.ProviderRegion)
	if err != nil || !account.Enabled || strings.TrimSpace(account.ProxyURL) != "" {
		return false
	}
	if descriptor.Runtime != providers.RuntimeChildProcess {
		return false
	}
	worker := m.workerRuntimeFor(account.Provider)
	if worker != nil && m.accountUsesInProcessCredential(ctx, account.ID, worker) {
		return false
	}
	return true
}

func (m *Manager) SyncCredential(ctx context.Context, id, authType string) error {
	account, err := m.store.Get(ctx, id)
	if err != nil {
		return err
	}
	worker := m.workerRuntimeFor(account.Provider)
	if worker == nil {
		return fmt.Errorf("sync credential account %s: no child-process worker runtime registered", id)
	}
	home := filepath.Join(m.config.DataDir, "runtime", id)
	return worker.SyncCredential(ctx, nativeCredentialStore{store: m.store}, account.ID, account.ProviderRegion, home, authType)
}

func (m *Manager) stopAccount(id string) error {
	// A stop/disable/delete can race a Probe already waiting on the account
	// gate. Advance the generation and clear the repair schedule before removing
	// the live item so the old response cannot write readiness back afterwards.
	m.invalidateInProcessProbe(id)
	m.pool.Remove(id)
	m.applyWorkerObservation(context.Background(), id, m.currentStartEpoch(id), AccountWorkerObservation{State: "stopped"})
	return m.stopChildProcess(id)
}

func (m *Manager) AccountURL(id string) (string, bool) {
	item, ok := m.pool.ByID(id)
	return item.URL, ok
}

// accountUsesInProcessCredential reports whether the provider's worker seam
// declares a stored credential format that should run fully in-process
// instead of spawning a worker (for example Qoder's qoder-pat-v1 payload). A
// transient store error is treated as "no" so the worker spawns and serves as
// a fallback, matching the legacy behaviour.
func (m *Manager) accountUsesInProcessCredential(ctx context.Context, id string, worker providers.WorkerRuntime) bool {
	if m == nil || m.store == nil || worker == nil {
		return false
	}
	format := worker.InProcessCredentialFormat()
	if format == "" {
		return false
	}
	storedFormat, payload, err := m.store.LoadCredentialPayload(ctx, id)
	if err != nil {
		return false
	}
	return storedFormat == format && len(payload) > 0
}
