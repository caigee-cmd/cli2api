package runtime

import (
	"context"
	"errors"
	"fmt"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// QuotaFetchRequest describes one canonical quota fetch. The Manager performs
// the per-account gate and generation capture; the QuotaFetcher implementation
// performs only the upstream call and must never mutate runtime or pool state.
type QuotaFetchRequest struct {
	AccountID string
	Provider  string
	// Force asks the upstream/worker to bypass its own quota cache.
	Force bool
	// Publish is false for read-only probes (overage sync) that must not
	// persist a snapshot or clear a cooldown.
	Publish bool
	// Version is the observation version captured before the fetch.
	Version uint64
}

// QuotaFetchResult is the canonical output of a QuotaFetcher.
type QuotaFetchResult struct {
	// Snapshot is the canonical persisted quota image. Nil means the source
	// had nothing to report (unknown shape / no quota endpoint).
	Snapshot *accounts.QuotaSnapshot
	// Info carries raw provider facts used for cooldown recovery, when the
	// source has them (in-process prober).
	Info *providers.QuotaInfo
	// Recovery is the local projection of Snapshot for sources without raw
	// QuotaInfo (legacy worker, forced snapshot).
	Recovery *providers.QuotaInfo
	// Source labels the snapshot provenance (prober|worker|forced).
	Source string
}

// QuotaFetcher turns one account's upstream into a canonical quota sample.
// Every implementation shares the Manager's quota gate -> generation capture ->
// validity -> persistence -> cooldown recovery order, so legacy workers and
// in-process probers have identical semantics.
type QuotaFetcher interface {
	FetchQuota(ctx context.Context, request QuotaFetchRequest) (QuotaFetchResult, error)
}

// QuotaFetcherFunc adapts a function to QuotaFetcher for tests and small seams.
type QuotaFetcherFunc func(ctx context.Context, request QuotaFetchRequest) (QuotaFetchResult, error)

// FetchQuota calls the underlying function.
func (f QuotaFetcherFunc) FetchQuota(ctx context.Context, request QuotaFetchRequest) (QuotaFetchResult, error) {
	if f == nil {
		return QuotaFetchResult{}, nil
	}
	return f(ctx, request)
}

// proberQuotaFetcher is the in-process AccountProber source.
type proberQuotaFetcher struct {
	prober providers.AccountProber
}

func (f proberQuotaFetcher) FetchQuota(ctx context.Context, request QuotaFetchRequest) (QuotaFetchResult, error) {
	if f.prober == nil {
		return QuotaFetchResult{}, nil
	}
	info, err := f.prober.Quota(ctx, request.AccountID)
	if err != nil {
		return QuotaFetchResult{}, err
	}
	if info == nil {
		return QuotaFetchResult{}, nil
	}
	return QuotaFetchResult{
		Snapshot: quotaSnapshotFromInfo(info),
		Info:     info,
		Source:   AccountEventSourceProber,
	}, nil
}

// workerQuotaFetcher is the legacy child-process worker source. It feeds the
// exact same gate/generation/persist/recovery path as the in-process source.
type workerQuotaFetcher struct {
	worker      providers.WorkerRuntime
	workerURL   string
	proxyAPIKey string
	force       bool
}

func (f workerQuotaFetcher) FetchQuota(ctx context.Context, request QuotaFetchRequest) (QuotaFetchResult, error) {
	if f.worker == nil {
		return QuotaFetchResult{}, errors.New("no child-process worker runtime registered")
	}
	quota, err := f.worker.WorkerQuota(ctx, f.workerURL, f.proxyAPIKey, f.force)
	if err != nil {
		return QuotaFetchResult{}, err
	}
	if quota == nil {
		// The legacy worker path must not silently treat a missing payload as an
		// unsupported quota endpoint. In-process probers return nil for providers
		// with no quota route; a worker response without a payload is broken.
		return QuotaFetchResult{}, errors.New("empty response")
	}
	snapshot := workerQuotaSnapshot(quota)
	return QuotaFetchResult{
		Snapshot: snapshot,
		Recovery: snapshotRecoveryInfo(snapshot),
		Source:   AccountEventSourceWorker,
	}, nil
}

// forcedQuotaSnapshotFetcher adapts the post-check-in forced snapshot client.
type forcedQuotaSnapshotFetcher struct {
	client forcedQuotaSnapshotter
}

func (f forcedQuotaSnapshotFetcher) FetchQuota(ctx context.Context, request QuotaFetchRequest) (QuotaFetchResult, error) {
	if f.client == nil {
		return QuotaFetchResult{}, nil
	}
	snapshot, err := f.client.QuotaSnapshot(ctx, request.AccountID, true)
	if err != nil || snapshot == nil {
		return QuotaFetchResult{}, err
	}
	return QuotaFetchResult{
		Snapshot: snapshot,
		Recovery: snapshotRecoveryInfo(snapshot),
		Source:   AccountEventSourceForced,
	}, nil
}

// fetchQuotaSample is the single quota pipeline shared by every source:
// gate -> generation capture -> network fetch (outside every lock) -> validity
// -> state-machine quota event -> pool projection -> store persistence ->
// cooldown recovery. publish=false is the read-only probe path used by overage
// sync: it returns the sample without writing state or clearing a cooldown.
func (m *Manager) fetchQuotaSample(ctx context.Context, accountID string, fetcher QuotaFetcher, publish bool) (*QuotaSnapshot, error) {
	if m == nil || fetcher == nil {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	release, ok := m.acquireQuotaFetch(ctx, accountID)
	if !ok {
		return nil, &QuotaRefreshError{Err: ctx.Err()}
	}
	defer release()
	// Capture the cooldown generation and observation version inside the gate.
	// Releasing the gate before BeginObservation would let a newer observation
	// on another path advance the fence and make this sample stale.
	cooldownGeneration := m.pool.AccountQuotaCooldownGeneration(accountID)
	version := m.nextAccountObservation(accountID, AccountEventQuota)
	result, err := fetcher.FetchQuota(ctx, QuotaFetchRequest{
		AccountID: accountID,
		Provider:  m.accountProviderID(accountID),
		Force:     m.forceReady(accountID),
		Publish:   publish,
		Version:   version,
	})
	if err != nil {
		return nil, &QuotaRefreshError{Err: fmt.Errorf("fetch quota account=%s: %w", accountID, err)}
	}
	sample := quotaSample{
		info:     result.Info,
		snapshot: result.Snapshot,
		recovery: result.Recovery,
		version:  version,
		source:   result.Source,
	}
	if !validQuotaSample(sample) {
		return nil, nil
	}
	return m.publishQuotaSample(ctx, accountID, sample, publish, cooldownGeneration), nil
}

func (m *Manager) accountProviderID(accountID string) string {
	if m == nil || m.pool == nil {
		return ""
	}
	if item, ok := m.pool.ByID(accountID); ok {
		return item.Provider
	}
	return ""
}
