package runtime

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/events"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func (manager *Manager) CheckinAccount(ctx context.Context, accountID string) (Account, error) {
	return manager.checkinAccount(ctx, accountID, false, false)
}

// accountCheckinCommitLock returns the per-account mutex that serializes
// check-in claim and status SQLite commits. It replaces holding the global
// Manager lock across store I/O while preserving claim-wins ordering.
func (manager *Manager) accountCheckinCommitLock(accountID string) *sync.Mutex {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if manager.checkinCommitMu == nil {
		manager.checkinCommitMu = map[string]*sync.Mutex{}
	}
	lock := manager.checkinCommitMu[accountID]
	if lock == nil {
		lock = &sync.Mutex{}
		manager.checkinCommitMu[accountID] = lock
	}
	return lock
}

func (manager *Manager) ClaimStudentCredit(ctx context.Context, accountID string) (providers.CheckinResult, error) {
	if manager == nil {
		return providers.CheckinResult{}, fmt.Errorf("account manager unavailable")
	}
	// Student benefit is a monthly campaign claim, distinct from the daily
	// check-in calendar: it must never write last_checkin_at. It still shares
	// the per-account busy flag and epoch fence so a concurrent status sync or
	// daily claim cannot overwrite its state mid-flight.
	manager.mu.Lock()
	if manager.checkinRunning == nil {
		manager.checkinRunning = make(map[string]bool)
	}
	if manager.checkinRunning[accountID] {
		manager.mu.Unlock()
		return providers.CheckinResult{}, fmt.Errorf("check-in is already running for this account")
	}
	manager.checkinRunning[accountID] = true
	if manager.checkinEpoch == nil {
		manager.checkinEpoch = map[string]uint64{}
	}
	manager.checkinEpoch[accountID]++
	manager.mu.Unlock()
	defer func() {
		manager.mu.Lock()
		delete(manager.checkinRunning, accountID)
		manager.mu.Unlock()
	}()
	account, err := manager.store.Get(ctx, accountID)
	if err != nil {
		return providers.CheckinResult{}, err
	}
	adapter, registered := manager.providers.Get(account.Provider)
	if !registered || adapter.StudentCredit == nil {
		return providers.CheckinResult{}, providers.ErrUnsupported
	}
	claimCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	stop := context.AfterFunc(manager.runCtx, cancel)
	defer stop()
	result, err := adapter.StudentCredit.ClaimStudentCredit(claimCtx, accountID)
	if err == nil && !result.Valid() {
		err = fmt.Errorf("provider returned an invalid student-credit result")
	}
	if err == nil && result.Status == "success" {
		refreshCtx, cancelRefresh := manager.checkinRefreshContext(claimCtx)
		manager.refreshCheckinQuota(refreshCtx, accountID, adapter)
		cancelRefresh()
	}
	return result, err
}

// CheckinAll runs a manual all-account pass on the server. It selects from the
// full store instead of the browser's current page/filter, honors the system
// "check in disabled accounts" setting, and reports every account outcome.
// Manual passes use bounded concurrency instead of the scheduled loop's
// inter-account gap: waiting on the UI for 13 sequential network check-ins is
// unacceptable, while four in flight keeps upstream bursts modest.
func (manager *Manager) CheckinAll(ctx context.Context, force, includeDisabled bool) ([]accounts.CheckinAllResult, error) {
	if manager == nil {
		return nil, fmt.Errorf("account manager unavailable")
	}
	items, err := manager.store.List(ctx)
	if err != nil {
		return nil, err
	}
	targets := make([]accounts.Account, 0, len(items))
	for _, item := range items {
		if !includeDisabled && !item.Enabled {
			continue
		}
		if _, supported := providers.CheckinFor(item.Provider, item.ProviderRegion); !supported {
			continue
		}
		if adapter, registered := manager.providers.Get(item.Provider); !registered || adapter.Checkin == nil {
			continue
		}
		targets = append(targets, item)
	}
	results := make([]accounts.CheckinAllResult, len(targets))
	var wg sync.WaitGroup
	sem := make(chan struct{}, manualCheckinConcurrency)
	started := 0
loop:
	for i, item := range targets {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			break loop
		}
		started = i + 1
		wg.Add(1)
		go func(index int, account accounts.Account) {
			defer wg.Done()
			defer func() { <-sem }()
			updated, checkErr := manager.checkinAccount(ctx, account.ID, includeDisabled, force)
			result := accounts.CheckinAllResult{
				AccountID: account.ID,
				Provider:  account.Provider,
				Region:    account.ProviderRegion,
				Status:    updated.LastCheckinStatus,
				Message:   updated.LastCheckinMsg,
			}
			if result.Status == "" {
				result.Status = "success"
			}
			if checkErr != nil {
				result.Status = "error"
				if result.Message == "" {
					result.Message = checkErr.Error()
				}
			}
			results[index] = result
		}(i, item)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return results[:started], ctx.Err()
	}
	// Verify the claims against upstream after the pass; this refreshes the
	// true today flag and the derived auto schedule without delaying the UI.
	syncCtx, cancelSync := context.WithCancel(context.WithoutCancel(ctx))
	stopSync := context.AfterFunc(manager.runCtx, cancelSync)
	manager.goBackground(func() {
		defer stopSync()
		defer cancelSync()
		manager.SyncCheckinStatuses(syncCtx)
	})
	return results, nil
}

// checkinContractFromClaim adapts a legacy provider result into the explicit
// check-in contract. A real success is authoritative; only an "already" answer
// around the provider day rollover is provisional because it can still describe
// yesterday's claim. Pending/error states carry a failure reason instead of
// fake claim time.
func (manager *Manager) checkinContractFromClaim(result providers.CheckinResult, claimErr error, claimedAt time.Time) providers.CheckinContract {
	contract := providers.CheckinContractFromResult(result, providers.CheckinSourceClaim)
	if claimErr != nil {
		contract.Status = providers.CheckinStatusError
		contract.FailureReason = claimErr.Error()
		if contract.Message == "" {
			contract.Message = claimErr.Error()
		}
	}
	switch contract.Status {
	case providers.CheckinStatusSuccess:
		contract.VerifiedAt = claimedAt.UTC().Format(time.RFC3339Nano)
	case providers.CheckinStatusAlready:
		if providers.CheckinClaimProvisional(claimedAt) {
			contract.FailureReason = firstNonEmptyString(contract.FailureReason, "claim provisional around provider day rollover")
		} else {
			contract.VerifiedAt = claimedAt.UTC().Format(time.RFC3339Nano)
		}
	}
	if contract.Status == providers.CheckinStatusError && contract.FailureReason == "" {
		contract.FailureReason = contract.Message
	}
	return contract
}

func (manager *Manager) checkinRewardPtr(reward float64) *float64 {
	if reward == 0 {
		return nil
	}
	return &reward
}
func (manager *Manager) checkinAccount(ctx context.Context, accountID string, allowDisabled, force bool) (Account, error) {
	if manager == nil {
		return Account{}, fmt.Errorf("account manager unavailable")
	}
	manager.mu.Lock()
	if manager.checkinRunning == nil {
		manager.checkinRunning = make(map[string]bool)
	}
	if manager.checkinRunning[accountID] {
		manager.mu.Unlock()
		return Account{}, fmt.Errorf("check-in is already running for this account")
	}
	manager.checkinRunning[accountID] = true
	if manager.checkinEpoch == nil {
		manager.checkinEpoch = map[string]uint64{}
	}
	manager.checkinEpoch[accountID]++
	manager.mu.Unlock()
	defer func() {
		manager.mu.Lock()
		delete(manager.checkinRunning, accountID)
		manager.mu.Unlock()
	}()
	account, err := manager.store.Get(ctx, accountID)
	if err != nil {
		return Account{}, err
	}
	if !account.Enabled && !allowDisabled {
		return account, fmt.Errorf("account is disabled")
	}
	policy, supported := providers.CheckinFor(account.Provider, account.ProviderRegion)
	adapter, registered := manager.providers.Get(account.Provider)
	if !supported || !registered || adapter.Checkin == nil {
		return account, providers.ErrUnsupported
	}
	location, err := time.LoadLocation(policy.Timezone)
	if err != nil {
		return account, fmt.Errorf("invalid check-in timezone: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	stop := context.AfterFunc(manager.runCtx, cancel)
	defer stop()
	now := time.Now().In(location)
	if !force && (CheckedInLocalDay(account.LastCheckinAt, account.LastCheckinStatus, now) ||
		checkedInUpstreamLocalDay(account.LastCheckinStatus, account.LastCheckinSource, account.LastCheckinSyncedAt, now) ||
		checkedInClaimLocalDay(account.LastCheckinStatus, account.LastCheckinSource, account.LastCheckinSyncedAt, now)) {
		if account.Provider == "workbuddy" {
			if err := manager.clearCheckinCooldown(ctx, accountID); err != nil {
				return account, fmt.Errorf("clear cooldown after check-in: %w", err)
			}
		}
		refreshCtx, cancelRefresh := manager.checkinRefreshContext(ctx)
		manager.refreshCheckinQuota(refreshCtx, accountID, adapter)
		cancelRefresh()
		return manager.store.Get(ctx, accountID)
	}
	claimVersion := manager.nextAccountObservation(accountID, AccountEventCheckin)
	result, checkErr := adapter.Checkin.Checkin(ctx, accountID)
	if checkErr == nil && !result.Valid() {
		checkErr = fmt.Errorf("provider returned an invalid check-in result")
	}
	if checkErr != nil {
		result = providers.CheckinResult{Status: "error", Message: checkErr.Error()}
	}
	claimedAt := time.Now().UTC()
	contract := manager.checkinContractFromClaim(result, checkErr, claimedAt)
	commit := manager.accountCheckinCommitLock(accountID)
	commit.Lock()
	recordCtx, stopRecording := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	recordErr := manager.store.RecordCheckinWithContract(recordCtx, accountID, accounts.CheckinContractRecord{
		Status:            string(contract.Status),
		Message:           contract.Message,
		At:                claimedAt,
		ProviderRequestID: contract.ProviderRequestID,
		Reward:            manager.checkinRewardPtr(contract.Reward),
		VerifiedAt:        contract.VerifiedAt,
		FailureReason:     contract.FailureReason,
		Source:            "local",
		CanWriteClaimTime: contract.CanWriteClaimTime(),
	})
	if recordErr == nil {
		checkinAt := ""
		if contract.CanWriteClaimTime() {
			checkinAt = firstNonEmptyString(contract.VerifiedAt, claimedAt.Format(time.RFC3339Nano))
		}
		manager.applyCheckinObservation(recordCtx, accountID, AccountEventCheckin, claimVersion, AccountCheckinObservation{
			Status:        string(contract.Status),
			Message:       contract.Message,
			Source:        "local",
			At:            claimedAt,
			SyncedAt:      claimedAt,
			CheckinAt:     checkinAt,
			RewardCredits: contract.Reward,
			Streak:        result.Streak,
			Contract:      &contract,
		}, claimedAt)
	}
	stopRecording()
	commit.Unlock()
	if recordErr == nil && manager.events != nil {
		manager.events.Publish(events.TypeCheckin, accountID, "", events.CheckinState{
			AccountID:     accountID,
			Status:        result.Status,
			Message:       result.Message,
			RewardCredits: result.RewardCredits,
			At:            claimedAt.Format(time.RFC3339Nano),
		})
	}
	if recordErr != nil {
		return account, errors.Join(checkErr, fmt.Errorf("save check-in result: %w", recordErr))
	}
	if account.Provider == "workbuddy" && (result.Status == "success" || result.Status == "already") {
		if err := manager.clearCheckinCooldown(ctx, accountID); err != nil {
			return account, errors.Join(checkErr, fmt.Errorf("clear cooldown after check-in: %w", err))
		}
	}
	if result.Status != "skipped" {
		refreshCtx, cancelRefresh := manager.checkinRefreshContext(ctx)
		manager.refreshCheckinQuota(refreshCtx, accountID, adapter)
		cancelRefresh()
	}
	readCtx, stopReading := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stopReading()
	updated, err := manager.store.Get(readCtx, accountID)
	return updated, errors.Join(checkErr, err)
}

// checkinRefreshContext detaches post-claim work from the client request. A
// successful claim is durable even when the console tab closes or the HTTP
// request is canceled; quota/catalog refresh must still run so the account
// card reflects the newly granted credits promptly.
func (manager *Manager) checkinRefreshContext(ctx context.Context) (context.Context, context.CancelFunc) {
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	if manager == nil || manager.runCtx == nil {
		return refreshCtx, cancel
	}
	stop := context.AfterFunc(manager.runCtx, cancel)
	return refreshCtx, func() {
		stop()
		cancel()
	}
}

const (
	// checkinStatusInterval is how often the console refreshes the true
	// upstream check-in state. Verification is read-only and bounded; it never
	// claims a reward.
	checkinStatusInterval    = 15 * time.Minute
	checkinStatusTimeout     = 75 * time.Second
	checkinStatusConcurrency = 4
	// A real check-in can take a few seconds to become visible upstream. Do not
	// downgrade a local success inside this grace window.
	checkinStatusGrace = 15 * time.Minute
)

// SyncCheckinStatuses refreshes every check-in-capable account from upstream.
// It is safe to call concurrently; only one pass runs at a time.
func (manager *Manager) SyncCheckinStatuses(ctx context.Context) {
	if manager == nil {
		return
	}
	manager.mu.Lock()
	if manager.checkinStatusRunning {
		manager.mu.Unlock()
		return
	}
	manager.checkinStatusRunning = true
	manager.mu.Unlock()
	defer func() {
		manager.mu.Lock()
		manager.checkinStatusRunning = false
		manager.mu.Unlock()
	}()
	items, err := manager.store.List(ctx)
	if err != nil {
		log.Printf("checkin status list: %v", err)
		return
	}
	candidates := make([]Account, 0, len(items))
	for _, account := range items {
		policy, supported := providers.CheckinFor(account.Provider, account.ProviderRegion)
		adapter, registered := manager.providers.Get(account.Provider)
		if !supported || !registered || adapter.CheckinStatus == nil {
			continue
		}
		if policy.Timezone == "" {
			continue
		}
		candidates = append(candidates, account)
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, checkinStatusConcurrency)
	for _, account := range candidates {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		wg.Add(1)
		go func(account Account) {
			defer wg.Done()
			defer func() { <-sem }()
			manager.syncCheckinStatus(ctx, account)
		}(account)
	}
	wg.Wait()
}

func (manager *Manager) syncCheckinStatus(ctx context.Context, account Account) {
	manager.mu.Lock()
	busy := manager.checkinRunning[account.ID]
	checkinEpoch := manager.checkinEpoch[account.ID]
	manager.mu.Unlock()
	if busy {
		return
	}
	adapter, ok := manager.providers.Get(account.Provider)
	if !ok || adapter.CheckinStatus == nil {
		return
	}
	policy, ok := providers.CheckinFor(account.Provider, account.ProviderRegion)
	if !ok {
		return
	}
	location, err := time.LoadLocation(policy.Timezone)
	if err != nil {
		return
	}
	syncCtx, cancel := context.WithTimeout(ctx, checkinStatusTimeout)
	defer cancel()
	stop := context.AfterFunc(manager.runCtx, cancel)
	defer stop()
	statusVersion := manager.nextAccountObservation(account.ID, AccountEventCheckinStatus)

	// Observe the upstream before taking the final local snapshot. The final
	// snapshot happens under the per-account commit lock together with the
	// epoch fence and write; a claim can therefore either finish before this
	// snapshot (and wins) or start after it (and advances checkinEpoch).
	result, readErr := adapter.CheckinStatus.CheckinStatus(syncCtx, account.ID)
	now := time.Now().UTC()
	// Read the latest local snapshot before acquiring the per-account commit
	// lock. A concurrent manual claim either completed before this read (and
	// its local state wins below) or starts after it (and advances
	// checkinEpoch, which the epoch fence below rejects).
	current, currentErr := manager.store.Get(ctx, account.ID)
	if currentErr != nil {
		log.Printf("checkin status account=%s refresh: %v", account.ID, currentErr)
		return
	}
	account = current
	persistCtx, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelPersist()
	commit := manager.accountCheckinCommitLock(account.ID)
	commit.Lock()
	defer commit.Unlock()
	manager.mu.Lock()
	epochChanged := manager.checkinEpoch[account.ID] != checkinEpoch
	running := manager.checkinRunning[account.ID]
	manager.mu.Unlock()
	if running || epochChanged {
		return
	}
	earliest := strings.TrimSpace(result.EarliestCheckin)
	if earliest == "" {
		earliest = accounts.EarliestCheckinClock(account.Provider)
	}
	update := accounts.CheckinStatusUpdate{
		Source:   "upstream",
		AutoTime: accounts.AutoCheckinTimeFromEarliest(earliest),
		SyncedAt: now,
	}
	if readErr != nil {
		update.Status = "unknown"
		update.Message = "上游状态同步失败：" + readErr.Error()
	} else {
		switch result.Status {
		case "already":
			update.Status = "already"
			update.Message = strings.TrimSpace(result.Message)
			if update.Message == "" {
				update.Message = "上游显示今日已签到"
			}
		case "pending":
			update.Status = "pending"
			update.Message = strings.TrimSpace(result.Message)
			if update.Message == "" {
				update.Message = "上游显示今日未签到"
			}
		case "skipped":
			update.Status = "skipped"
			update.Message = strings.TrimSpace(result.Message)
		default:
			update.Status = "unknown"
			update.Message = strings.TrimSpace(result.Message)
			if update.Message == "" {
				update.Message = "上游签到状态未知"
			}
		}
	}
	// An upstream lag right after a real check-in must not erase a fresh local
	// success. An "unknown" answer is not evidence that today's check-in is
	// missing, so a real local success stands for the rest of the provider day;
	// pending/skipped may still replace it after the grace window.
	if update.Status != "already" && CheckedInLocalDay(account.LastCheckinAt, account.LastCheckinStatus, now.In(location)) {
		preserveLocal := update.Status == "unknown"
		if last, err := time.Parse(time.RFC3339Nano, account.LastCheckinAt); err == nil && now.Sub(last) < checkinStatusGrace {
			preserveLocal = true
		}
		if preserveLocal {
			update.Status = account.LastCheckinStatus
			update.Message = account.LastCheckinMsg
			update.CheckinAt = ""
			update.Source = account.LastCheckinSource
			if update.Source == "" {
				update.Source = "local"
			}
		}
	}
	err = manager.store.RecordCheckinStatus(persistCtx, account.ID, update)
	if err == nil {
		manager.applyCheckinObservation(persistCtx, account.ID, AccountEventCheckinStatus, statusVersion, AccountCheckinObservation{
			Status:    update.Status,
			Message:   update.Message,
			Source:    update.Source,
			SyncedAt:  update.SyncedAt,
			CheckinAt: update.CheckinAt,
			AutoTime:  update.AutoTime,
		}, now)
	}
	if err != nil {
		log.Printf("checkin status account=%s: %v", account.ID, err)
		return
	}
	if manager.events != nil {
		manager.events.Publish(events.TypeCheckinStatus, account.ID, "", events.CheckinStatusState{
			AccountID: account.ID,
			Status:    update.Status,
			Message:   update.Message,
			SyncedAt:  now.UTC().Format(time.RFC3339),
		})
	}
}

func (manager *Manager) clearCheckinCooldown(ctx context.Context, accountID string) error {
	if manager.pool != nil {
		if _, ok := manager.pool.ByID(accountID); ok {
			release := manager.suppressPoolRequestOutcomes(accountID)
			manager.pool.ClearAccountAuthCooldown(accountID)
			release()
			manager.Flush()
			return nil
		}
	}

	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	rows, err := manager.poolState.LoadCooldowns(persistCtx)
	if err != nil {
		return err
	}
	kept := make([]accounts.CooldownRow, 0, len(rows))
	state := accounts.PoolState{ID: accountID}
	for _, row := range rows {
		if row.AccountID != accountID {
			continue
		}
		if row.Model == "" && accounts.NormalizeCooldownSource(row.Source) == accounts.CooldownSourceUpstream && row.Kind == accounts.KindAuth {
			continue
		}
		kept = append(kept, row)
		if row.Model == "" && (state.DownUntil.IsZero() || row.DownUntil.After(state.DownUntil)) {
			state.DownUntil = row.DownUntil
			state.LastError = row.Message
			state.LastErrorKind = row.Kind
		}
	}
	if err := manager.poolState.RecordPoolState(persistCtx, state); err != nil {
		return err
	}
	return manager.poolState.SaveCooldowns(persistCtx, accountID, kept)
}

func (manager *Manager) refreshCheckinQuota(ctx context.Context, accountID string, adapter providers.Adapter) {
	if ctx.Err() != nil {
		return
	}
	// A successful claim (or same-day replay) proves the stored session still
	// works. Refresh the model snapshot as well, so the console "catalog stale"
	// state clears as part of check-in itself — including bulk and scheduled
	// passes that never run the browser's per-account force refresh. A failed
	// catalog fetch leaves ModelsAt untouched and the stale chip in place.
	defer manager.refreshCheckinCatalog(ctx, accountID)
	account, err := manager.store.Get(ctx, accountID)
	if err != nil {
		return
	}
	// Qoder check-in lands its reward in the OpenAPI add-on bucket. Refresh the
	// real upstream OpenAPI quota in-process without type-asserting
	// *qoder.Client. The forced fetch joins the normal quota gate, then reads
	// after any older sample so the grant cannot be overwritten by stale data.
	if account.Provider == "qoder" {
		if registered, ok := manager.providers.Get(account.Provider); ok {
			if snapper, ok := registered.Chat.(forcedQuotaSnapshotter); ok {
				manager.refreshForcedQuotaSnapshot(ctx, accountID, snapper)
				return
			}
		}
	}
	if adapter.Prober != nil {
		manager.fetchProviderQuota(ctx, accountID, adapter.Prober)
	} else if workerURL, found := manager.AccountURL(accountID); found {
		// Background check-in refresh; quota errors are recorded on the account.
		_ = manager.fetchQuota(ctx, accountID, workerURL, true)
	}
}

// refreshCheckinCatalog updates the in-memory catalog timestamp after a
// check-in. It reuses the normal discovery path and never synthesizes models:
// an upstream error simply does not advance ModelsAt.
func (manager *Manager) refreshCheckinCatalog(ctx context.Context, accountID string) {
	if manager == nil || manager.pool == nil || ctx.Err() != nil {
		return
	}
	item, ok := manager.pool.ByID(accountID)
	if !ok {
		return
	}
	// Catalog failures are recorded on the account; the check-in path only
	// needs the best-effort refresh.
	_ = manager.refreshAccountModels(ctx, item)
}

// forcedQuotaSnapshotter is the ungated force-refresh surface used after
// Qoder check-in. *qoder.Client satisfies it; runtime must not import the
// concrete type just to pull add-on credits.
type forcedQuotaSnapshotter interface {
	QuotaSnapshot(ctx context.Context, accountID string, force bool) (*accounts.QuotaSnapshot, error)
}

// refreshForcedQuotaSnapshot pulls a forced upstream quota snapshot and
// persists it. It never synthesizes a number. It uses the same gate ->
// generation -> fetch -> validity -> persist -> recovery order as every other
// quota source, so an older in-flight sample cannot land after the post-check-in
// grant snapshot and a forced sample can clear a recovered cooldown.
func (manager *Manager) refreshForcedQuotaSnapshot(ctx context.Context, accountID string, client forcedQuotaSnapshotter) {
	if client == nil {
		return
	}
	// The forced post-check-in sample uses the same canonical pipeline as
	// prober and worker samples: gate -> generation/version -> fetch ->
	// validity -> state machine -> pool -> store -> cooldown recovery.
	// fetchQuotaSample owns the per-account gate; acquiring it here as well
	// would self-deadlock because the gate is deliberately non-reentrant.
	_, _ = manager.fetchQuotaSample(ctx, accountID, forcedQuotaSnapshotFetcher{client: client}, true)
}

// snapshotRecoveryInfo projects a persisted snapshot onto the narrow facts the
// cooldown-recovery decision reads. It does not invent a provider identity.
func snapshotRecoveryInfo(snapshot *QuotaSnapshot) *providers.QuotaInfo {
	if snapshot == nil {
		return nil
	}
	return &providers.QuotaInfo{
		Used:       snapshot.Used,
		Total:      snapshot.Total,
		Remaining:  snapshot.Remaining,
		Percentage: snapshot.Percentage,
		Unit:       snapshot.Unit,
		Exceeded:   snapshot.Exceeded,
		Windows:    quotaInfoWindowsFromSnapshot(snapshot.Windows),
	}
}

func quotaInfoWindowsFromSnapshot(windows []accounts.QuotaWindow) []providers.QuotaWindow {
	if len(windows) == 0 {
		return nil
	}
	out := make([]providers.QuotaWindow, 0, len(windows))
	for _, window := range windows {
		out = append(out, providers.QuotaWindow{
			ID:         window.ID,
			Label:      window.Label,
			Used:       window.Used,
			Total:      window.Total,
			Remaining:  window.Remaining,
			Percentage: window.Percentage,
			Unit:       window.Unit,
			ResetAt:    window.ResetAt,
			Exceeded:   window.Exceeded,
		})
	}
	return out
}

func CheckedInLocalDay(at, status string, now time.Time) bool {
	if status != "success" && status != "already" {
		return false
	}
	return recordedToday(at, now)
}

func checkedInUpstreamLocalDay(status, source, syncedAt string, now time.Time) bool {
	return status == "already" && source == "upstream" && recordedToday(syncedAt, now)
}

// checkedInClaimLocalDay recognizes a local "already" claim answer that was
// too early to stamp LastCheckinAt (provider day rollover). It suppresses
// duplicate claim calls in that provider day while preserving the provisional
// state for the 02:05 settled recheck.
func checkedInClaimLocalDay(status, source, syncedAt string, now time.Time) bool {
	return status == "already" && source == "local" && recordedToday(syncedAt, now)
}

func recordedToday(at string, now time.Time) bool {
	parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(at))
	if err != nil {
		return false
	}
	local := parsed.In(now.Location())
	return local.Year() == now.Year() && local.YearDay() == now.YearDay()
}

// Cross-account burst limits for scheduled check-in / WorkBuddy keepalive.
// One 30s maintenance tick processes at most maintenancePerTickCap due
// accounts, with maintenanceAccountGap (+ FNV jitter) between them, so a
// large AutoCheckin fleet is spread across successive ticks instead of
// hammering upstream in one burst.
const (
	keepaliveTickTimeout   = 90 * time.Second
	maintenanceGapJitterMS = 1000
	// manualCheckinConcurrency caps a user-triggered one-click check-in. It is
	// independent of the scheduled loop's per-tick cap and gap.
	manualCheckinConcurrency = 4
)

// Defaults are conservative; tests may override the vars to skip real sleeps.
var (
	maintenancePerTickCap = 2
	maintenanceAccountGap = 2 * time.Second
)

// maintenanceAccountGapFor returns base delay plus a stable 0..(jitter-1)ms
// offset derived from accountID (same FNV style as checkinSlot).
func maintenanceAccountGapFor(accountID string, base time.Duration) time.Duration {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(accountID))
	return base + time.Duration(hash.Sum32()%uint32(maintenanceGapJitterMS))*time.Millisecond
}

func sleepMaintenanceGap(ctx context.Context, accountID string, base time.Duration) bool {
	timer := time.NewTimer(maintenanceAccountGapFor(accountID, base))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func checkinSlot(value, accountID string, now time.Time) (time.Time, error) {
	parsed, err := time.Parse("15:04", value)
	if err != nil {
		return time.Time{}, err
	}
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(accountID))
	return time.Date(now.Year(), now.Month(), now.Day(), parsed.Hour(), parsed.Minute(), int(hash.Sum32()%60), 0, now.Location()), nil
}

func checkinDueFor(account Account, configuredTime string, now time.Time, allowDisabled bool) bool {
	if (!account.Enabled && !allowDisabled) || !account.AutoCheckin {
		return false
	}
	if recordedToday(account.LastCheckinAt, now) &&
		(account.LastCheckinStatus == "success" || account.LastCheckinStatus == "already") {
		return false
	}
	if checkedInUpstreamLocalDay(account.LastCheckinStatus, account.LastCheckinSource, account.LastCheckinSyncedAt, now) {
		return false
	}
	if checkedInClaimLocalDay(account.LastCheckinStatus, account.LastCheckinSource, account.LastCheckinSyncedAt, now) {
		// A provisional "already" from the 01:00 slot is recomputed at 02:05
		// once the provider's day rollover has settled.
		retry, err := checkinSlot("02:05", account.ID, now)
		if err != nil || now.Before(retry) {
			return false
		}
	}
	due, err := checkinSlot(configuredTime, account.ID, now)
	if err != nil || now.Before(due) {
		return false
	}
	last, err := time.Parse(time.RFC3339Nano, account.LastCheckinAt)
	if err != nil || last.Before(due) {
		return true
	}
	// The 01:00 slot can return a provisional "already" while the provider is
	// still settling its 00:00 day. Retry at 02:05 once that window is
	// confirmed, then keep the midday and evening safety nets.
	for _, retryClock := range []string{"02:05", "12:05", "21:00"} {
		retry, err := checkinSlot(retryClock, account.ID, now)
		if err == nil && due.Before(retry) && !now.Before(retry) && last.Before(retry) {
			return true
		}
	}
	return false
}

func (manager *Manager) runScheduledCheckins(ctx context.Context, now time.Time) {
	items, err := manager.store.List(ctx)
	if err != nil {
		log.Printf("checkin schedule list: %v", err)
		return
	}
	allowDisabled := manager.allowDisabledCheckin(ctx)
	processed := 0
	for _, account := range items {
		if ctx.Err() != nil {
			return
		}
		policy, supported := providers.CheckinFor(account.Provider, account.ProviderRegion)
		adapter, registered := manager.providers.Get(account.Provider)
		if !supported || !registered || adapter.Checkin == nil || (!account.Enabled && !allowDisabled) || !account.AutoCheckin {
			continue
		}
		location, err := time.LoadLocation(policy.Timezone)
		if err != nil {
			log.Printf("checkin timezone provider=%s: %v", account.Provider, err)
			continue
		}
		configuredTime, err := accounts.ResolveCheckinTime(ctx, manager.store, account)
		if err != nil {
			log.Printf("checkin settings account=%s: %v", account.ID, err)
			continue
		}
		if !checkinDueFor(account, configuredTime, now.In(location), allowDisabled) {
			continue
		}
		if processed >= maintenancePerTickCap {
			// Remaining due accounts stay due; the next 30s tick picks them up.
			return
		}
		if processed > 0 && !sleepMaintenanceGap(ctx, account.ID, maintenanceAccountGap) {
			return
		}
		if _, err := manager.checkinAccount(ctx, account.ID, allowDisabled, false); err != nil {
			log.Printf("checkin account=%s: %v", account.ID, err)
		}
		processed++
	}
}

func (manager *Manager) CheckinOptedIn(ctx context.Context) {
	manager.checkinOptedIn(ctx, time.Now(), "", false)
}

func (manager *Manager) checkinOptedIn(ctx context.Context, now time.Time, scheduledTime string, retryDue bool) {
	items, err := manager.store.List(ctx)
	if err != nil {
		log.Printf("checkin list: %v", err)
		return
	}
	allowDisabled := manager.allowDisabledCheckin(ctx)
	for _, account := range items {
		if (!account.Enabled && !allowDisabled) || !account.AutoCheckin {
			continue
		}
		configuredTime, err := accounts.ResolveCheckinTime(ctx, manager.store, account)
		if err != nil {
			continue
		}
		if scheduledTime != "" {
			if retryDue {
				if configuredTime == scheduledTime || configuredTime > now.Format("15:04") {
					continue
				}
			} else if configuredTime != scheduledTime {
				continue
			}
		}
		if _, err := manager.checkinAccount(ctx, account.ID, allowDisabled, false); err != nil {
			log.Printf("checkin account=%s: %v", account.ID, err)
		}
	}
}

func (manager *Manager) allowDisabledCheckin(ctx context.Context) bool {
	value, ok, err := manager.store.GetSecret(ctx, accounts.CheckinDisabledAccountsSecret)
	if err != nil || !ok {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "on", "yes":
		return true
	default:
		return false
	}
}

// KeepaliveWorkBuddy refreshes WorkBuddy sessions. At most
// maintenancePerTickCap accounts are processed per call, with
// maintenanceAccountGap between them. done tracks account IDs already
// refreshed for the current local day; pass the same map across successive
// maintenance ticks. Returns true when more eligible accounts remain.
func (manager *Manager) KeepaliveWorkBuddy(ctx context.Context, onlyOptIn bool, done map[string]struct{}) (more bool) {
	if manager == nil || manager.workbuddy == nil {
		return false
	}
	if done == nil {
		done = map[string]struct{}{}
	}
	items, err := manager.store.List(ctx)
	if err != nil {
		log.Printf("workbuddy keepalive list: %v", err)
		return false
	}
	var pending []string
	for _, account := range items {
		if account.Provider != "workbuddy" || !account.Enabled || (onlyOptIn && !account.AutoCheckin) {
			continue
		}
		if _, ok := done[account.ID]; ok {
			continue
		}
		pending = append(pending, account.ID)
	}
	if len(pending) == 0 {
		return false
	}
	batch := pending
	if len(batch) > maintenancePerTickCap {
		batch = batch[:maintenancePerTickCap]
		more = true
	}
	for i, accountID := range batch {
		if ctx.Err() != nil {
			return true
		}
		if i > 0 && !sleepMaintenanceGap(ctx, accountID, maintenanceAccountGap) {
			return true
		}
		if err := manager.workbuddy.Keepalive(ctx, accountID); err != nil {
			log.Printf("workbuddy keepalive account=%s: %v", accountID, err)
		}
		done[accountID] = struct{}{}
	}
	return more
}

func (manager *Manager) RunMaintenanceLoop(stop <-chan struct{}) {
	ctx, cancel := context.WithCancel(manager.runCtx)
	defer cancel()
	go func() {
		select {
		case <-stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	lastKeepaliveDay := ""
	keepaliveDone := map[string]struct{}{}
	keepaliveProgressDay := ""
	// Seed the throttle so the first pass does not duplicate the boot-time
	// RefreshAll: the next stale-quota sweep runs 5 minutes after startup.
	lastStaleQuota := time.Now()
	lastCheckinStatusSync := time.Time{}
	// Liveness probes start one tick in so boot-time RefreshAll owns the first
	// /health round-trip and short-lived tests with a stub worker are not probed
	// the instant the loop starts.
	lastLiveness := time.Now()
	for {
		if ctx.Err() != nil {
			return
		}
		now := time.Now()
		if now.Sub(lastCheckinStatusSync) >= checkinStatusInterval {
			lastCheckinStatusSync = now
			manager.goBackground(func() { manager.SyncCheckinStatuses(ctx) })
		}
		manager.runScheduledCheckins(ctx, now)
		day := now.Format("2006-01-02")
		if day != keepaliveProgressDay {
			keepaliveProgressDay = day
			keepaliveDone = map[string]struct{}{}
		}
		if now.Hour() >= 22 && lastKeepaliveDay != day {
			// Cap + gap per tick; unfinished accounts continue on later ticks
			// instead of one 2-minute burst after 22:00.
			keepaliveCtx, stopKeepalive := context.WithTimeout(ctx, keepaliveTickTimeout)
			more := manager.KeepaliveWorkBuddy(keepaliveCtx, true, keepaliveDone)
			stopKeepalive()
			if !more {
				lastKeepaliveDay = day
			}
		}
		manager.sampleResources()
		if now.Sub(lastLiveness) >= 30*time.Second {
			manager.probeWorkerLiveness(ctx)
			lastLiveness = now
		}
		manager.recoverUnreadyInProcess(ctx, now)
		if now.Sub(lastStaleQuota) >= staleQuotaInterval {
			// The sweep can take up to 10s per stale account, so it runs as a
			// tracked background task: the next health check, liveness probe
			// and scheduled check-in pass must not wait behind slow upstream
			// quota calls. startStaleQuotaSweep skips the tick when a sweep
			// from an earlier tick is still running.
			lastStaleQuota = now
			manager.startStaleQuotaSweep(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// staleQuotaInterval is how often the maintenance loop considers exhausted
// accounts. It is only the sweep cadence: the per-account backoff below
// decides whether a given account is actually re-fetched on that sweep.
const (
	staleQuotaInterval = 5 * time.Minute
	// healthyQuotaRefreshInterval re-samples non-exhausted balances often enough
	// to catch upstream depletion without turning every healthy account into a
	// five-minute quota poller.
	healthyQuotaRefreshInterval = 30 * time.Minute
)

// quotaProbeBackoff is the per-account wait between consecutive quota probes
// while an account keeps reporting Exceeded, indexed by the number of
// consecutive exhausted probes already spent. The first few probes stay at
// 5 minutes so a transient false Exceeded or an out-of-band top-up recovers
// quickly. A genuinely exhausted account then backs off to hours, because
// provider balances reset on a daily cadence and polling it every 5 minutes
// would otherwise burn hundreds of pointless quota calls a day.
var quotaProbeBackoff = []time.Duration{
	5 * time.Minute,  // level 0: first probe
	5 * time.Minute,  // level 1
	5 * time.Minute,  // level 2
	15 * time.Minute, // level 3
	30 * time.Minute, // level 4
	1 * time.Hour,    // level 5
	3 * time.Hour,    // level 6
	6 * time.Hour,    // level 7
	12 * time.Hour,   // level 8
	24 * time.Hour,   // level 9+ (cap: balances reset daily)
}

// quotaProbeDelay returns the wait before the next probe at the given
// consecutive-exhausted level, clamping out-of-range levels to the ends.
func quotaProbeDelay(level int) time.Duration {
	if level < 0 {
		level = 0
	}
	if level >= len(quotaProbeBackoff) {
		return quotaProbeBackoff[len(quotaProbeBackoff)-1]
	}
	return quotaProbeBackoff[level]
}

// quotaSnapshotStale reports whether an Exceeded snapshot is old enough to
// warrant a refresh at the given per-account delay. A zero/empty or
// unparseable FetchedAt means the snapshot predates timestamp tracking, so
// treat it as stale.
func quotaSnapshotStale(q *QuotaSnapshot, now time.Time, delay time.Duration) bool {
	if q == nil {
		return false
	}
	fetchedAt := strings.TrimSpace(q.FetchedAt)
	if fetchedAt == "" {
		return true
	}
	parsed, err := time.Parse(time.RFC3339, fetchedAt)
	if err != nil {
		return true
	}
	return now.Sub(parsed) >= delay
}

// quotaNeedsRevalidation reports whether an account's quota should be
// re-probed: its snapshot says Exceeded, or a chat-path daily/weekly quota 429
// put the whole account in cooldown while the cached snapshot still looks
// healthy. Without the second case a quota-cooled account could only be
// re-probed after a manual refresh, so its card kept a stale snapshot for the
// whole cool-down window (up to 24h) and nothing self-healed.
//
// This used to apply to Devin only. Any provider that parks an account on a
// quota classification needs the same refresh: the probe is read-only, it is
// rate-limited by the per-account probe ladder, and an operator who wants the
// account back needs current numbers to decide.
func quotaNeedsRevalidation(item Item, now time.Time) bool {
	if item.Quota != nil && item.Quota.Exceeded {
		return true
	}
	return item.AccountUpstreamQuotaCooling(now)
}

// quotaNeedsRevalidationFor adds the FEFO-only case: a trustworthy package set
// whose live balance is empty is invisible to routing while its top-level
// Exceeded flag stays false. Without this probe, a newly granted package would
// never re-enter the pool. Unknown scopes or dates never trigger the probe.
func (manager *Manager) quotaNeedsRevalidationFor(item Item, now time.Time) bool {
	if quotaNeedsRevalidation(item, now) {
		return true
	}
	return manager != nil && manager.pool != nil && manager.pool.FEFOQuotaDepleted(item.ID)
}

func (manager *Manager) quotaNeedsPeriodicRefresh(item Item, now time.Time) bool {
	if manager == nil || manager.providers == nil || item.Quota == nil || item.Quota.Exceeded {
		return false
	}
	adapter, ok := manager.providers.Get(item.Provider)
	if !ok || adapter.Prober == nil || !providers.QuotaSupported(adapter.Prober) {
		return false
	}
	return quotaSnapshotStale(item.Quota, now, healthyQuotaRefreshInterval)
}

// startStaleQuotaSweep launches one refreshStaleQuota pass on a Manager-owned
// background task and returns immediately, so the maintenance loop keeps
// running its health checks, liveness probes and scheduled check-ins while a
// slow upstream quota call is outstanding.
//
// Properties the loop relies on:
//   - Single flight: a second call while a sweep is still running is skipped
//     (returns false) instead of running concurrently, so two sweeps can never
//     fight over the per-account probe ladder or prune it with a stale
//     membership snapshot.
//   - Cancellable: the sweep runs on the caller's context, which the
//     maintenance loop cancels on stop and Close cancels through runCtx. The
//     per-account fetch keeps its own 10s bound.
//   - Awaitable on shutdown: it runs through goBackground, so Close waits for
//     it (bgWG) before the store closes, and a task arriving after Close is
//     dropped instead of starting against a closing store.
//
// The pass itself is unchanged, including the observation-version fence inside
// fetchQuotaSample: a slow sweep sample can never overwrite a newer quota
// observation made by another path.
func (manager *Manager) startStaleQuotaSweep(ctx context.Context) bool {
	if manager == nil || manager.pool == nil {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	manager.mu.Lock()
	if manager.staleQuotaRunning {
		manager.mu.Unlock()
		return false
	}
	manager.staleQuotaRunning = true
	manager.mu.Unlock()
	finish := func() {
		manager.mu.Lock()
		manager.staleQuotaRunning = false
		manager.mu.Unlock()
	}
	if !manager.goBackground(func() {
		defer finish()
		manager.refreshStaleQuota(ctx)
	}) {
		finish()
		return false
	}
	return true
}

// staleQuotaSweepActive reports whether a background stale-quota sweep is
// still in flight.
func (manager *Manager) staleQuotaSweepActive() bool {
	if manager == nil {
		return false
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return manager.staleQuotaRunning
}

// refreshStaleQuota re-fetches quota for accounts whose cached snapshot still
// reports Exceeded. A snapshot can go stale when upstream credits are
// replenished out-of-band (billing reset, add-on purchase) or when a flaky
// quota endpoint left an old Exceeded=true in place. Without this, the only
// way to clear a stale exhausted flag is a manual console refresh, so routing
// keeps skipping the account until an operator intervenes. Healthy accounts
// are never touched here; only Exceeded and stale snapshots are refreshed.
//
// Each account carries its own consecutive-exhausted level so an account that
// stays empty for days is probed less and less often instead of every five
// minutes forever. The level resets as soon as a snapshot reports a non-zero
// balance (or the account leaves the pool), so the next genuine exhaustion
// starts the fast ladder over.
func (manager *Manager) refreshStaleQuota(ctx context.Context) {
	if manager == nil || manager.pool == nil {
		return
	}
	now := time.Now()
	seen := make(map[string]struct{})
	// Collect lightweight snaps under the pool lock. quotaNeedsRevalidationFor
	// may call FEFOQuotaDepleted (which re-locks), so decisions run outside.
	type snap struct {
		item  Item
		quota *QuotaSnapshot
	}
	candidates := make([]snap, 0, manager.pool.Counts().Items)
	manager.pool.ForEach(func(item Item) bool {
		seen[item.ID] = struct{}{}
		if item.RuntimeState == "dead" {
			return true
		}
		s := snap{item: quotaSweepTarget(item)}
		if item.Quota != nil {
			q := *item.Quota
			s.quota = &q
			s.item.Quota = s.quota
		}
		candidates = append(candidates, s)
		return true
	})
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return
		}
		item := candidate.item
		revalidate := manager.quotaNeedsRevalidationFor(item, now)
		periodic := manager.quotaNeedsPeriodicRefresh(item, now)
		if !revalidate && !periodic {
			// Recovered (or never exhausted): the next exhaustion is a new
			// episode and starts from the 5-minute probes again.
			manager.resetQuotaProbeLevel(item.ID)
			continue
		}
		level := manager.quotaProbeLevel(item.ID)
		delay := quotaProbeDelay(level)
		if !revalidate {
			delay = healthyQuotaRefreshInterval
		}
		if item.Quota != nil && !quotaSnapshotStale(item.Quota, now, delay) {
			continue
		}
		before := ""
		if item.Quota != nil {
			before = strings.TrimSpace(item.Quota.FetchedAt)
		}
		refreshCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		manager.refreshQuotaOnly(refreshCtx, item)
		cancel()
		updated, ok := manager.pool.ByID(item.ID)
		fetched := ok && updated.Quota != nil && strings.TrimSpace(updated.Quota.FetchedAt) != before
		switch {
		case !fetched:
			// Probe failed (upstream/network). Keep the level so the next
			// sweep retries at the same cadence instead of escalating a
			// transient outage into an hours-long wait.
		case updated.Quota.Exceeded || manager.pool.FEFOQuotaDepleted(item.ID):
			manager.bumpQuotaProbeLevel(item.ID)
		default:
			manager.resetQuotaProbeLevel(item.ID)
		}
	}
	manager.pruneQuotaProbeLevels(seen)
}

// quotaSweepTarget keeps the scalars refreshQuotaOnly / quotaNeedsRevalidation
// read after ForEach returns. Cooldown maps and catalogs stay on the live entry.
func quotaSweepTarget(item Item) Item {
	return Item{
		ID:                item.ID,
		Provider:          item.Provider,
		URL:               item.URL,
		RuntimeState:      item.RuntimeState,
		DownUntil:         item.DownUntil,
		UpstreamDownUntil: item.UpstreamDownUntil,
		GatewayDownUntil:  item.GatewayDownUntil,
		LastKind:          item.LastKind,
		UpstreamKind:      item.UpstreamKind,
	}
}

// refreshQuotaOnly fetches quota for one account without a health probe or
// model discovery. It resolves the in-process provider prober when present
// (WorkBuddy/Trae/Devin) and otherwise falls back to the Qoder worker URL,
// mirroring refreshCheckinQuota's dispatch.
func (manager *Manager) refreshQuotaOnly(ctx context.Context, item Item) {
	if adapter, ok := manager.providers.Get(item.Provider); ok && adapter.Prober != nil {
		manager.fetchProviderQuota(ctx, item.ID, adapter.Prober)
		return
	}
	if strings.TrimSpace(item.URL) != "" {
		_ = manager.fetchQuota(ctx, item.ID, item.URL, true)
	}
}

// quotaProbeLevel reads the consecutive-exhausted probe level for an account.
func (manager *Manager) quotaProbeLevel(accountID string) int {
	manager.quotaProbeMu.Lock()
	defer manager.quotaProbeMu.Unlock()
	return manager.quotaProbeLevels[accountID]
}

// bumpQuotaProbeLevel advances the backoff ladder after a probe that still
// reported Exceeded.
func (manager *Manager) bumpQuotaProbeLevel(accountID string) {
	manager.quotaProbeMu.Lock()
	defer manager.quotaProbeMu.Unlock()
	if manager.quotaProbeLevels == nil {
		manager.quotaProbeLevels = map[string]int{}
	}
	manager.quotaProbeLevels[accountID]++
}

// resetQuotaProbeLevel clears the ladder once an account is no longer
// exhausted, so the next exhaustion starts with the fast 5-minute probes.
func (manager *Manager) resetQuotaProbeLevel(accountID string) {
	manager.quotaProbeMu.Lock()
	defer manager.quotaProbeMu.Unlock()
	delete(manager.quotaProbeLevels, accountID)
}

// pruneQuotaProbeLevels drops ladder entries for accounts no longer in the
// pool so the map stays bounded by the current account count.
func (manager *Manager) pruneQuotaProbeLevels(seen map[string]struct{}) {
	manager.quotaProbeMu.Lock()
	defer manager.quotaProbeMu.Unlock()
	for id := range manager.quotaProbeLevels {
		if _, ok := seen[id]; !ok {
			delete(manager.quotaProbeLevels, id)
		}
	}
}

// workerLivenessThreshold is how many consecutive /health probe failures the
// watchdog tolerates before rebooting a stuck worker. At a 30s maintenance
// cadence that is roughly a 90s grace window: long enough to ride out a
// transient network blip or a worker mid-rewarm, short enough that a genuinely
// stuck process is recovered before clients notice repeated hangs.
const workerLivenessThreshold = 3

// probeWorkerLiveness is the worker-side watchdog. refreshOne and the boot-time
// RefreshAll only run at startup and on manual console refresh, so a worker
// that goes "alive but stuck" after boot — /health no longer responds, or its
// goroutine is wedged — would stay routed to forever without this loop. Each
// 30s tick issues one /health round-trip per worker account; on the
// threshold-th consecutive failure it calls restartStuckWorker, which removes
// the process from the table, stops it, then calls beginAccountRecovery so the
// worker is rebooted with backoff.
//
// In-process accounts are skipped by probeHealthOnly and never enter the
// failure counter, so WorkBuddy / Trae / Devin are unaffected.
func (manager *Manager) probeWorkerLiveness(ctx context.Context) {
	if manager == nil || manager.pool == nil {
		return
	}
	// Identity-only scan first; ByID clones outside the pool lock and skips
	// dead accounts that Items() would still deep-copy.
	ids := make([]string, 0, manager.pool.Counts().Items)
	manager.pool.ForEach(func(item Item) bool {
		if item.RuntimeState == "dead" {
			return true
		}
		ids = append(ids, item.ID)
		return true
	})
	for _, id := range ids {
		item, ok := manager.pool.ByID(id)
		if !ok {
			continue
		}
		ready, err := manager.probeHealthOnly(ctx, item)
		if err == nil && ready {
			manager.mu.Lock()
			delete(manager.healthFailures, item.ID)
			manager.mu.Unlock()
			manager.reconcileUnreadyWorker(ctx, item)
			continue
		}
		// Skip accounts already in recovery: they are no longer in processes
		// and beginAccountRecovery owns the reboot. Touching them
		// here would double-restart or race the recovering guard.
		manager.mu.Lock()
		if manager.recovering[item.ID] {
			manager.mu.Unlock()
			continue
		}
		manager.healthFailures[item.ID]++
		fails := manager.healthFailures[item.ID]
		manager.mu.Unlock()
		if fails >= workerLivenessThreshold {
			log.Printf("worker liveness: account %s failed %d consecutive health probes (%v); restarting",
				item.ID, fails, err)
			manager.mu.Lock()
			delete(manager.healthFailures, item.ID)
			manager.mu.Unlock()
			manager.restartStuckWorker(item.ID, err)
		}
	}
}

// workerReconcileInterval throttles the "alive but not routable" re-probe. It
// only has to be long enough that a worker waiting for login is not re-probed
// on every liveness tick, and short enough that a worker which just finished
// starting is promoted on the next tick or two.
const workerReconcileInterval = 2 * time.Minute

// reconcileUnreadyWorker re-runs the full account refresh for a worker that
// answers /health but is still absent from routing.
//
// The boot-time RefreshAll starts as soon as the manager does, before a freshly
// spawned worker has bound its port. That first probe fails on transport,
// refreshOne persists status=error, and nothing re-probes afterwards: the
// account, and every model only it could serve, stays unrouteable (clients see
// "no accounts available for this api key") until an operator clicks Refresh in
// the console. A recovery restart has the same shape — startAccount leaves the
// item unready and no refresh follows it.
//
// probeWorkerLiveness is the only loop still talking to such a worker, so it is
// the right place to notice that the worker came up: a successful /health means
// the process is listening, and refreshOne is what promotes the pool item and
// the stored status back to ready.
//
// A reconcile is a full refresh, not a cheap probe: once the worker reports
// ready, refreshOne also runs fetchQuota and fetchAccountModels concurrently.
// That catalog refresh is the point — without it routing never learns which
// models the recovered account serves — so the extra upstream calls are
// accepted, and the per-account throttle above caps them at one round each per
// interval. While a worker stays unready (for example waiting for login),
// refreshOne persists login_required, or error when the worker reports a
// LastError, on every reconcile; the status is rewritten with the same value
// each time. refreshStaleQuota does not double-fetch in the same tick: it only
// touches accounts whose cached quota says Exceeded and refreshOne fetches
// quota only after the worker turns ready. A console Refresh goes through
// RefreshAccount → refreshOne directly and is not gated by this throttle, so an
// operator refresh can overlap one watchdog refresh; both then issue the same
// probe, which the pool and quota gates tolerate, and the overlap (one extra
// /health plus one extra quota/catalog fetch) only happens on an explicit
// operator action.
func (manager *Manager) reconcileUnreadyWorker(ctx context.Context, item Item) {
	if item.Runtime == string(providers.RuntimeInProcess) || strings.TrimSpace(item.URL) == "" {
		return
	}
	if item.RuntimeState == "dead" || item.RuntimeState == "ready" {
		return
	}
	manager.mu.Lock()
	last, seen := manager.reconcileAt[item.ID]
	if seen && time.Since(last) < workerReconcileInterval {
		manager.mu.Unlock()
		return
	}
	manager.reconcileAt[item.ID] = time.Now()
	manager.mu.Unlock()

	if err := manager.refreshOne(ctx, item, false); err != nil {
		log.Printf("worker reconcile: account %s is still not routable: %v", item.ID, err)
		return
	}
	if refreshed, ok := manager.pool.ByID(item.ID); ok && refreshed.RuntimeState == "ready" {
		log.Printf("worker reconcile: account %s came up after an unready start; routing restored", item.ID)
	}
}

// restartStuckWorker reboots a worker whose /health stopped answering. It must
// not simply call stopAccount: stopAccount deletes m.processes[id] before
// Stop(), so watchAccount later sees a process mismatch and returns without
// calling beginAccountRecovery — the stuck worker would become a permanently
// dead account. Instead detach the process from the table (so watchAccount
// cannot also recover it), stop it, then hand it to beginAccountRecovery
// directly, which owns the backoff restart.
func (manager *Manager) restartStuckWorker(id string, probeErr error) {
	manager.mu.Lock()
	process := manager.processes[id]
	delete(manager.processes, id)
	manager.mu.Unlock()
	manager.pool.Remove(id)
	manager.applyWorkerObservation(context.Background(), id, manager.currentStartEpoch(id), AccountWorkerObservation{
		State: "stopped", LastError: "worker liveness probe failed",
	})
	if process != nil {
		if perr := process.Stop(); perr != nil {
			log.Printf("worker liveness: stop %s failed: %v", id, perr)
		}
	}
	manager.mu.Lock()
	manager.releasePortLocked(id)
	manager.mu.Unlock()
	reason := "worker liveness probe failed"
	if probeErr != nil {
		reason = "worker liveness probe failed: " + probeErr.Error()
	}
	manager.beginAccountRecovery(id, errors.New(reason))
}
