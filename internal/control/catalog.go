package control

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

type CatalogMode int

const (
	CatalogModeMerge CatalogMode = iota
	CatalogModeExpand
)

// CatalogSnapshotFunc returns the live Pool L0 allow projection used to build
// display catalogs. It must not contact upstream.
type CatalogSnapshotFunc func() []AccountModelAllow

// CatalogRefreshFunc forces runtime to rewrite L0 for the named accounts
// (empty = every account). It is the only path that hits provider Models APIs.
// A non-nil error means at least one named account refresh failed.
type CatalogRefreshFunc func(ctx context.Context, accountIDs []string, force bool) error

// CatalogGenerationFunc returns the Pool L0 generation for projection memo.
type CatalogGenerationFunc func() uint64

const (
	catalogL0RetryCooldown = 30 * time.Second
	// defaultCatalogL0TTL mirrors runtime's automatic catalog freshness cadence.
	// Control cannot import runtime, so this keeps console-only reads from
	// serving an aged L0 snapshot indefinitely when there is no gateway traffic.
	defaultCatalogL0TTL = 5 * time.Minute
)

type catalogWindows struct {
	dev, max int
}

type catalogMemo struct {
	generation uint64
	models     []map[string]any
	// windows indexes ModelContextKey → windows for the default merged memo
	// so ModelContextWindows is O(1) after a warm Get.
	windows map[string]catalogWindows
}

// Catalog projects L1 display lists from Pool L0. It does not own a second
// upstream fetch or a wall-clock TTL cache.
type Catalog struct {
	Interval time.Duration
	// L0TTL overrides the age after which a populated account catalog is
	// considered stale for a non-blocking console refresh. Zero uses
	// defaultCatalogL0TTL.
	L0TTL      time.Duration
	Snapshot   CatalogSnapshotFunc
	RefreshL0  CatalogRefreshFunc
	Generation CatalogGenerationFunc
	Health     *CatalogHealth

	mu         sync.Mutex
	memo       map[string]catalogMemo
	syncedAt   time.Time
	lastErr    string
	refreshing int
	pendingL0  map[string]struct{}
	l0RetryAt  map[string]time.Time

	// Background L0 fills are owned by the Catalog lifecycle. Stop cancels
	// their context and waits for them before the app tears down the runtime
	// manager/store, so no fill can outlive SQLite or HTTP teardown.
	lifecycleMu sync.Mutex
	closed      bool
	bgWG        sync.WaitGroup
	bgCtx       context.Context
	bgCancel    context.CancelFunc
}

func NewCatalog(snapshot CatalogSnapshotFunc, refresh CatalogRefreshFunc, generation CatalogGenerationFunc) *Catalog {
	ctx, cancel := context.WithCancel(context.Background())
	return &Catalog{
		Snapshot:   snapshot,
		RefreshL0:  refresh,
		Generation: generation,
		memo:       map[string]catalogMemo{},
		bgCtx:      ctx,
		bgCancel:   cancel,
	}
}

// Stop cancels pending background fills and waits for their goroutines. It is
// safe to call more than once.
func (c *Catalog) Stop() {
	if c == nil {
		return
	}
	c.lifecycleMu.Lock()
	if !c.closed {
		c.closed = true
		if c.bgCancel != nil {
			c.bgCancel()
		}
	}
	c.lifecycleMu.Unlock()
	c.bgWG.Wait()
}

func (c *Catalog) backgroundContext() context.Context {
	if c == nil || c.bgCtx == nil {
		return context.Background()
	}
	return c.bgCtx
}

func (c *Catalog) l0TTL() time.Duration {
	if c != nil && c.L0TTL > 0 {
		return c.L0TTL
	}
	return defaultCatalogL0TTL
}

func CatalogCacheKey(accountID string, mode CatalogMode) string {
	view := "merged"
	if mode == CatalogModeExpand {
		view = "regional"
	}
	if strings.TrimSpace(accountID) == "" {
		return "*@" + view
	}
	return accountID + "@" + view
}

func defaultCatalogKey() string { return CatalogCacheKey("", CatalogModeMerge) }

func CloneModelList(models []map[string]any) []map[string]any {
	if models == nil {
		return nil
	}
	out := make([]map[string]any, 0, len(models))
	for _, model := range models {
		item := make(map[string]any, len(model))
		for key, value := range model {
			item[key] = value
		}
		out = append(out, item)
	}
	return out
}

func (c *Catalog) gen() uint64 {
	if c == nil || c.Generation == nil {
		return 0
	}
	return c.Generation()
}

func (c *Catalog) CachedCount(accountID string, mode CatalogMode) int {
	if c == nil {
		return 0
	}
	key := CatalogCacheKey(accountID, mode)
	gen := c.gen()
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.memo[key]
	if !ok || entry.generation != gen {
		return 0
	}
	return len(entry.models)
}

// ModelContextLength resolves a model's default context window from the
// projected merged catalog.
func (c *Catalog) ModelContextLength(modelID string) (int, bool) {
	dev, _, ok := c.ModelContextWindows(modelID)
	return dev, ok
}

// ModelContextWindows returns a model's default window and its largest
// selectable window.
func (c *Catalog) ModelContextWindows(modelID string) (dev, max int, ok bool) {
	if c == nil {
		return 0, 0, false
	}
	key := ModelContextKey(modelID)
	if dev, max, found, memoOK := c.lookupContextWindows(key); memoOK {
		return dev, max, found
	}
	models, err := c.Get(false, "", CatalogModeMerge)
	if err != nil {
		return 0, 0, false
	}
	for _, model := range models {
		id, _ := model["id"].(string)
		if ModelContextKey(id) != key {
			continue
		}
		if window, winOK := catalogInt(model["catalog_context_length"]); winOK && window > 0 {
			dev = window
		}
		if windowMax, winOK := catalogInt(model["catalog_context_length_max"]); winOK && windowMax > dev {
			max = windowMax
		}
		return dev, max, dev > 0
	}
	return 0, 0, false
}

// lookupContextWindows reads the merged memo under lock without cloning the
// full model list. memoOK means the default merge memo is warm for this
// generation (found may still be false when the model has no window).
func (c *Catalog) lookupContextWindows(modelKey string) (dev, max int, found, memoOK bool) {
	gen := c.gen()
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, hit := c.memo[defaultCatalogKey()]
	if !hit || entry.generation != gen {
		return 0, 0, false, false
	}
	if entry.windows != nil {
		w, ok := entry.windows[modelKey]
		return w.dev, w.max, ok && w.dev > 0, true
	}
	for _, model := range entry.models {
		id, _ := model["id"].(string)
		if ModelContextKey(id) != modelKey {
			continue
		}
		if window, winOK := catalogInt(model["catalog_context_length"]); winOK && window > 0 {
			dev = window
		}
		if windowMax, winOK := catalogInt(model["catalog_context_length_max"]); winOK && windowMax > dev {
			max = windowMax
		}
		return dev, max, dev > 0, true
	}
	return 0, 0, false, true
}

func buildContextWindowsIndex(models []map[string]any) map[string]catalogWindows {
	if len(models) == 0 {
		return map[string]catalogWindows{}
	}
	out := make(map[string]catalogWindows, len(models))
	for _, model := range models {
		id, _ := model["id"].(string)
		key := ModelContextKey(id)
		if key == "" {
			continue
		}
		var w catalogWindows
		if window, winOK := catalogInt(model["catalog_context_length"]); winOK && window > 0 {
			w.dev = window
		}
		if windowMax, winOK := catalogInt(model["catalog_context_length_max"]); winOK && windowMax > w.dev {
			w.max = windowMax
		}
		if w.dev > 0 {
			out[key] = w
		}
	}
	return out
}

// Peek returns a memoized projection when the generation still matches. It
// never starts an L0 refresh.
func (c *Catalog) Peek(accountID string, mode CatalogMode) []map[string]any {
	if c == nil {
		return nil
	}
	key := CatalogCacheKey(accountID, mode)
	gen := c.gen()
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.memo[key]
	if !ok || entry.generation != gen {
		return nil
	}
	return CloneModelList(entry.models)
}

// Get returns the L1 projection. refresh=true forces runtime to rewrite L0
// first. Non-forced reads never wait on an upstream catalog call: missing or
// stale accounts are coalesced into a background fill while the caller gets
// the current L0 projection immediately. Failures leave the previous memo (if
// generation still matches) and surface through Status.
func (c *Catalog) Get(refresh bool, accountID string, mode CatalogMode) ([]map[string]any, error) {
	if c == nil || c.Snapshot == nil {
		return nil, nil
	}
	accountID = strings.TrimSpace(accountID)
	// Read generation before snapshot: a background refresh that lands between
	// snapshot and memo write then leaves the memo under the older generation,
	// so it misses instead of serving a stale projection under the new one.
	gen := c.gen()
	snap := c.Snapshot()
	if accountID != "" {
		found := false
		for _, item := range snap {
			if item.AccountID == accountID {
				found = true
				break
			}
		}
		if !found {
			err := fmt.Errorf("account %s not found", accountID)
			c.mu.Lock()
			c.lastErr = err.Error()
			c.mu.Unlock()
			return nil, err
		}
	}
	var refreshErr error
	now := time.Now()
	ttl := c.l0TTL()
	needed := accountsNeedingL0(snap, accountID, now, ttl)
	stale := accountsWithAgedL0(snap, accountID, now, ttl)
	missingOnly := missingL0Accounts(needed, stale)

	// Console reads must never sit behind one slow custom /models when there
	// is already a snapshot to show. Pool-wide reads always schedule a
	// coalesced background fill. Account-scoped reads do the same for an aged
	// snapshot, but a first open with no L0 at all still refreshes
	// synchronously so the modal can surface an actionable error instead of
	// showing an empty list. Explicit refresh=1 remains synchronous and forced.
	if !refresh && c.RefreshL0 != nil {
		if accountID == "" {
			if len(needed) > 0 {
				c.scheduleL0Fill(needed)
			}
		} else {
			if len(stale) > 0 {
				c.scheduleL0Fill(stale)
			}
			if len(missingOnly) > 0 {
				refreshErr = c.refreshL0([]string{accountID}, true)
				if refreshErr == nil {
					c.clearL0Retry([]string{accountID})
				}
				gen = c.gen()
				snap = c.Snapshot()
			}
		}
	}
	if refresh && c.RefreshL0 != nil {
		ids := []string(nil)
		if accountID != "" {
			ids = []string{accountID}
		}
		refreshErr = c.refreshL0(ids, true)
		if refreshErr == nil {
			c.clearL0Retry(ids)
		}
		gen = c.gen()
		snap = c.Snapshot()
	}
	models := ProjectModels(snap, accountID, mode)
	if accountID != "" && len(models) == 0 && refreshErr != nil {
		c.mu.Lock()
		c.lastErr = refreshErr.Error()
		c.mu.Unlock()
		return nil, refreshErr
	}
	key := CatalogCacheKey(accountID, mode)
	// ProjectModels always allocates fresh maps. Memo keeps an independent
	// clone; the caller receives the projection itself (one clone, not two).
	memoModels := CloneModelList(models)
	memo := catalogMemo{generation: gen, models: memoModels}
	if key == defaultCatalogKey() {
		memo.windows = buildContextWindowsIndex(memoModels)
	}
	c.mu.Lock()
	c.memo[key] = memo
	if key == defaultCatalogKey() {
		c.syncedAt = time.Now()
		if refreshErr != nil {
			c.lastErr = refreshErr.Error()
		} else {
			c.lastErr = ""
		}
	}
	c.mu.Unlock()
	return models, nil
}

// scheduleL0Fill refreshes missing or stale accounts in the background. One
// in-flight fill per account keeps concurrent or polled page reads from
// stacking duplicate upstream probes, and an account that still needs data
// after a failure backs off for catalogL0RetryCooldown before the next
// automatic attempt.
func (c *Catalog) scheduleL0Fill(missing []string) {
	if c == nil || c.RefreshL0 == nil {
		return
	}
	c.mu.Lock()
	if c.pendingL0 == nil {
		c.pendingL0 = map[string]struct{}{}
	}
	now := time.Now()
	ids := make([]string, 0, len(missing))
	for _, id := range missing {
		if id == "" {
			continue
		}
		if _, busy := c.pendingL0[id]; busy {
			continue
		}
		if until, ok := c.l0RetryAt[id]; ok && now.Before(until) {
			continue
		}
		c.pendingL0[id] = struct{}{}
		ids = append(ids, id)
	}
	c.mu.Unlock()
	if len(ids) == 0 {
		return
	}
	refresh := c.RefreshL0
	snapshot := c.Snapshot
	ttl := c.l0TTL()
	ctx := c.backgroundContext()
	c.lifecycleMu.Lock()
	if c.closed {
		c.lifecycleMu.Unlock()
		c.mu.Lock()
		for _, id := range ids {
			delete(c.pendingL0, id)
		}
		c.mu.Unlock()
		return
	}
	c.bgWG.Add(1)
	c.lifecycleMu.Unlock()
	go func() {
		defer c.bgWG.Done()
		err := refresh(ctx, ids, false)
		stillStale := map[string]bool{}
		if err != nil && snapshot != nil {
			for _, id := range accountsNeedingL0(snapshot(), "", time.Now(), ttl) {
				stillStale[id] = true
			}
		}
		c.mu.Lock()
		for _, id := range ids {
			delete(c.pendingL0, id)
			if err != nil && stillStale[id] {
				if c.l0RetryAt == nil {
					c.l0RetryAt = map[string]time.Time{}
				}
				c.l0RetryAt[id] = time.Now().Add(catalogL0RetryCooldown)
			} else {
				delete(c.l0RetryAt, id)
			}
		}
		c.mu.Unlock()
	}()
}

func (c *Catalog) clearL0Retry(ids []string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.l0RetryAt) == 0 {
		return
	}
	if len(ids) == 0 {
		c.l0RetryAt = nil
		return
	}
	for _, id := range ids {
		delete(c.l0RetryAt, id)
	}
}

// accountsNeedingL0 lists pool members with no L0 snapshot or a snapshot older
// than ttl. A populated catalog with a zero ModelsAt is treated as legacy and
// left alone here; runtime's request path still refreshes it automatically.
func accountsNeedingL0(snap []AccountModelAllow, accountID string, now time.Time, ttl time.Duration) []string {
	ids := make([]string, 0, len(snap))
	for _, item := range snap {
		if accountID != "" && item.AccountID != accountID {
			continue
		}
		if item.Catalog == nil && item.Models == nil {
			ids = append(ids, item.AccountID)
			continue
		}
		if !item.ModelsAt.IsZero() && ttl > 0 && now.Sub(item.ModelsAt) >= ttl {
			ids = append(ids, item.AccountID)
		}
	}
	return ids
}

// accountsWithAgedL0 lists accounts whose populated snapshot is older than ttl.
func accountsWithAgedL0(snap []AccountModelAllow, accountID string, now time.Time, ttl time.Duration) []string {
	if ttl <= 0 {
		return nil
	}
	ids := make([]string, 0, len(snap))
	for _, item := range snap {
		if accountID != "" && item.AccountID != accountID {
			continue
		}
		if item.Catalog == nil && item.Models == nil {
			continue
		}
		if !item.ModelsAt.IsZero() && now.Sub(item.ModelsAt) >= ttl {
			ids = append(ids, item.AccountID)
		}
	}
	return ids
}

// missingL0Accounts subtracts the stale set from all accounts needing a
// refresh, leaving accounts with no L0 snapshot at all.
func missingL0Accounts(needed, stale []string) []string {
	if len(needed) == 0 {
		return nil
	}
	if len(stale) == 0 {
		return needed
	}
	staleSet := make(map[string]struct{}, len(stale))
	for _, id := range stale {
		staleSet[id] = struct{}{}
	}
	out := make([]string, 0, len(needed))
	for _, id := range needed {
		if _, ok := staleSet[id]; !ok {
			out = append(out, id)
		}
	}
	return out
}

// Status reports projection sync state plus per-provider L0 health.
func (c *Catalog) Status() CatalogStatus {
	if c == nil {
		return CatalogStatus{Providers: nil}
	}
	c.mu.Lock()
	syncedAt := c.syncedAt
	lastErr := c.lastErr
	refreshing := c.refreshing > 0 || len(c.pendingL0) > 0
	c.mu.Unlock()
	interval := c.Interval
	if interval < 0 {
		interval = 0
	}
	status := CatalogStatus{
		Refreshing:      refreshing,
		LastError:       lastErr,
		IntervalSeconds: int(interval / time.Second),
		Providers:       c.Health.Snapshot(),
	}
	for _, provider := range status.Providers {
		if provider.Stale {
			status.Stale = true
			break
		}
	}
	if !status.Stale {
		status.Stale = lastErr != ""
	}
	if !syncedAt.IsZero() {
		status.SyncedAt = syncedAt.UTC().Format(time.RFC3339)
	}
	return status
}

// Refresh forces a full L0 rewrite then projects the merged view.
func (c *Catalog) Refresh() (CatalogStatus, error) {
	if c == nil {
		return CatalogStatus{}, nil
	}
	_, err := c.Get(true, "", CatalogModeMerge)
	return c.Status(), err
}

// RunRefresher periodically rewrites L0 then projects. Zero interval disables.
func (c *Catalog) RunRefresher(stop <-chan struct{}) {
	if c == nil || c.RefreshL0 == nil || c.Interval <= 0 {
		return
	}
	ticker := time.NewTicker(c.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			c.backgroundRefresh()
		}
	}
}

func (c *Catalog) backgroundRefresh() {
	if c == nil || c.RefreshL0 == nil {
		return
	}
	if err := c.refreshL0(nil, false); err != nil {
		logFailure("catalog", err)
		return
	}
	// A successful full pass clears the short L0 retry gates as well as the
	// runtime's per-account failure ladder.
	c.clearL0Retry(nil)
}

// refreshL0 is the one place that brackets a callback invocation with the
// observable refreshing state. Automatic bulk refreshes pass force=false so
// the runtime can honor per-account failure backoff; explicit/manual refreshes
// pass force=true.
func (c *Catalog) refreshL0(accountIDs []string, force bool) error {
	if c == nil || c.RefreshL0 == nil {
		return nil
	}
	c.mu.Lock()
	c.refreshing++
	c.mu.Unlock()
	err := c.RefreshL0(c.backgroundContext(), accountIDs, force)
	c.mu.Lock()
	c.refreshing--
	if err != nil {
		c.lastErr = err.Error()
	} else {
		c.lastErr = ""
	}
	c.mu.Unlock()
	return err
}

// Restore is a no-op: L0 lives on the Pool and is filled by EnsureModelCatalogs.
// Kept so older call sites compile during the cutover.
func (c *Catalog) Restore(ctx context.Context) {}

// Invalidate drops projection memos so the next Get rebuilds from L0.
func (c *Catalog) Invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.memo = map[string]catalogMemo{}
	c.mu.Unlock()
}
