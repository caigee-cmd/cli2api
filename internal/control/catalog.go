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
type CatalogRefreshFunc func(ctx context.Context, accountIDs []string) error

// CatalogGenerationFunc returns the Pool L0 generation for projection memo.
type CatalogGenerationFunc func() uint64

type catalogMemo struct {
	generation uint64
	models     []map[string]any
}

// Catalog projects L1 display lists from Pool L0. It does not own a second
// upstream fetch or a wall-clock TTL cache.
type Catalog struct {
	Interval   time.Duration
	Snapshot   CatalogSnapshotFunc
	RefreshL0  CatalogRefreshFunc
	Generation CatalogGenerationFunc
	Health     *CatalogHealth

	mu         sync.Mutex
	memo       map[string]catalogMemo
	syncedAt   time.Time
	lastErr    string
	refreshing bool
}

func NewCatalog(snapshot CatalogSnapshotFunc, refresh CatalogRefreshFunc, generation CatalogGenerationFunc) *Catalog {
	return &Catalog{
		Snapshot:   snapshot,
		RefreshL0:  refresh,
		Generation: generation,
		memo:       map[string]catalogMemo{},
	}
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
	models, err := c.Get(false, "", CatalogModeMerge)
	if err != nil {
		return 0, 0, false
	}
	key := ModelContextKey(modelID)
	for _, model := range models {
		id, _ := model["id"].(string)
		if ModelContextKey(id) != key {
			continue
		}
		if window, ok := catalogInt(model["catalog_context_length"]); ok && window > 0 {
			dev = window
		}
		if windowMax, ok := catalogInt(model["catalog_context_length_max"]); ok && windowMax > dev {
			max = windowMax
		}
		return dev, max, dev > 0
	}
	return 0, 0, false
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
// first. Failures leave the previous memo (if generation still matches) and
// surface through Status.
func (c *Catalog) Get(refresh bool, accountID string, mode CatalogMode) ([]map[string]any, error) {
	if c == nil || c.Snapshot == nil {
		return nil, nil
	}
	accountID = strings.TrimSpace(accountID)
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
	needRefresh := refresh || catalogNeedsL0(snap, accountID)
	if needRefresh && c.RefreshL0 != nil {
		c.mu.Lock()
		c.refreshing = true
		c.mu.Unlock()
		ids := []string{}
		if accountID != "" {
			ids = []string{accountID}
		}
		refreshErr = c.RefreshL0(context.Background(), ids)
		c.mu.Lock()
		c.refreshing = false
		c.mu.Unlock()
		snap = c.Snapshot()
	}
	models := ProjectModels(snap, accountID, mode)
	if accountID != "" && len(models) == 0 && refreshErr != nil {
		c.mu.Lock()
		c.lastErr = refreshErr.Error()
		c.mu.Unlock()
		return nil, refreshErr
	}
	gen := c.gen()
	key := CatalogCacheKey(accountID, mode)
	c.mu.Lock()
	c.memo[key] = catalogMemo{generation: gen, models: CloneModelList(models)}
	if key == defaultCatalogKey() {
		c.syncedAt = time.Now()
		if refreshErr != nil {
			c.lastErr = refreshErr.Error()
		} else {
			c.lastErr = ""
		}
	}
	c.mu.Unlock()
	return CloneModelList(models), nil
}

func catalogNeedsL0(snap []AccountModelAllow, accountID string) bool {
	for _, item := range snap {
		if accountID != "" && item.AccountID != accountID {
			continue
		}
		if item.Catalog == nil && item.Models == nil {
			return true
		}
	}
	return false
}

// Status reports projection sync state plus per-provider L0 health.
func (c *Catalog) Status() CatalogStatus {
	if c == nil {
		return CatalogStatus{Providers: nil}
	}
	c.mu.Lock()
	syncedAt := c.syncedAt
	lastErr := c.lastErr
	refreshing := c.refreshing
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
	c.backgroundRefresh()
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
	if c == nil {
		return
	}
	if _, err := c.Get(true, "", CatalogModeMerge); err != nil {
		logFailure("catalog", err)
	}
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
