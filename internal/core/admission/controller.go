package admission

import (
	"context"
	"errors"
	"sync"
	"time"
)

var noopRelease = func() {}

// AcquireRequest is the aggregate input for TryAcquire and Acquire. Empty
// key/provider/account identifiers mean that scoped layer is not applicable;
// the global layer and memory claim are always considered. Memory is only
// reserved when its resolved size is positive.
type AcquireRequest struct {
	APIKeyID string
	// APIKeyLimit overrides Config.APIKeyMaxInFlight for this request when
	// APIKeyLimitSet is true. A non-positive override disables the per-key cap.
	// Callers use this for dynamic per-key limits read from the authenticated
	// identity while keeping the controller as the single counter authority.
	APIKeyLimit    int
	APIKeyLimitSet bool
	Provider       string
	AccountID      string
	Memory         MemoryClaim
}

// Controller coordinates the in-process admission layers. It is safe for
// concurrent use. Account capacity is delegated to the injected
// AccountAdmission and is never duplicated here.
type Controller struct {
	cfg        Config
	retryAfter time.Duration
	account    AccountAdmission
	memory     *MemoryBudget

	mu               sync.Mutex
	globalInFlight   int
	keyInFlight      map[string]int
	providerInFlight map[string]int
	changed          chan struct{}
}

// New builds a Controller from cfg. Zero-valued limits are disabled; use
// DefaultConfig or NewDefault for the built-in caps. A negative value fails
// closed with ErrInvalidConfig.
func New(cfg Config, account AccountAdmission) (*Controller, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	cfg.RetryAfter = cfg.effectiveRetryAfter()
	return &Controller{
		cfg:        cfg,
		retryAfter: cfg.RetryAfter,
		account:    account,
		memory:     newMemoryBudget(cfg.MemoryBudgetBytes, cfg.RetryAfter),
		changed:    make(chan struct{}),
	}, nil
}

// NewDefault builds a Controller with DefaultConfig. The defaults are always
// valid, so no error can occur.
func NewDefault(account AccountAdmission) *Controller {
	c, _ := New(DefaultConfig(), account)
	return c
}

// Limits returns a copy of the resolved configuration. RetryAfter is
// normalized to DefaultRetryAfter when the caller left it zero.
// HasAccountAdmission reports whether the controller delegates account
// capacity to an executor-backed adapter. Callers that historically owned
// Pool.Acquire directly use this to avoid double-counting account slots.
func (c *Controller) HasAccountAdmission() bool { return c != nil && c.account != nil }
func (c *Controller) Limits() Config {
	if c == nil {
		return Config{}
	}
	return c.cfg
}

// Memory returns the shared memory budget. It may be nil on a manually
// constructed zero-value Controller; New always installs one.
func (c *Controller) Memory() *MemoryBudget {
	if c == nil {
		return nil
	}
	return c.memory
}

// MemoryLimit returns the configured memory budget in bytes. Zero means
// disabled/unlimited.
func (c *Controller) MemoryLimit() int64 {
	if c == nil || c.memory == nil {
		return 0
	}
	return c.memory.Limit()
}

// MemoryUsed returns the currently reserved memory bytes.
func (c *Controller) MemoryUsed() int64 {
	if c == nil || c.memory == nil {
		return 0
	}
	return c.memory.Used()
}

// MemoryAvailable returns remaining memory bytes, or -1 when the budget is
// disabled.
func (c *Controller) MemoryAvailable() int64 {
	if c == nil || c.memory == nil {
		return -1
	}
	return c.memory.Available()
}

// MemorySnapshot returns a consistent view of the memory budget.
func (c *Controller) MemorySnapshot() MemorySnapshot {
	if c == nil || c.memory == nil {
		return MemorySnapshot{Available: -1}
	}
	return c.memory.Snapshot()
}

// GlobalInFlight returns the current number of admitted global slots.
func (c *Controller) GlobalInFlight() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.globalInFlight
}

// APIKeyInFlight returns the current admitted count for one API key ID.
func (c *Controller) APIKeyInFlight(keyID string) int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.keyInFlight[keyID]
}

// ProviderInFlight returns the current admitted count for one provider.
func (c *Controller) ProviderInFlight(provider string) int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.providerInFlight[provider]
}

type localNeed struct {
	global      bool
	keyID       string
	keyLimit    int
	keyLimitSet bool
	provider    string
}

func (n localNeed) layer() Layer {
	switch {
	case n.global:
		return LayerGlobal
	case n.keyID != "":
		return LayerAPIKey
	case n.provider != "":
		return LayerProvider
	default:
		return LayerGlobal
	}
}

// AcquireGlobal waits for a global concurrency slot or ctx cancellation.
func (c *Controller) AcquireGlobal(ctx context.Context) (func(), error) {
	return c.acquireLocal(ctx, localNeed{global: true})
}

// TryAcquireGlobal takes a global slot without waiting.
func (c *Controller) TryAcquireGlobal() (func(), error) {
	if c == nil {
		return noopRelease, newUnavailableError(LayerGlobal, DefaultRetryAfter, nil)
	}
	release, err, _ := c.tryAcquireLocal(localNeed{global: true})
	if err != nil {
		return noopRelease, err
	}
	return release, nil
}

// AcquireAPIKey waits for a slot in the named API key bucket. An empty keyID
// means the layer is not applicable and returns a no-op success.
func (c *Controller) AcquireAPIKey(ctx context.Context, keyID string) (func(), error) {
	return c.acquireLocal(ctx, localNeed{keyID: keyID})
}

// TryAcquireAPIKey takes an API key slot without waiting.
func (c *Controller) TryAcquireAPIKey(keyID string) (func(), error) {
	if c == nil {
		return noopRelease, newUnavailableError(LayerAPIKey, DefaultRetryAfter, nil)
	}
	release, err, _ := c.tryAcquireLocal(localNeed{keyID: keyID})
	if err != nil {
		return noopRelease, err
	}
	return release, nil
}

// AcquireProvider waits for a slot in the named provider bucket. An empty
// provider means the layer is not applicable and returns a no-op success.
func (c *Controller) AcquireProvider(ctx context.Context, provider string) (func(), error) {
	return c.acquireLocal(ctx, localNeed{provider: provider})
}

// TryAcquireProvider takes a provider slot without waiting.
func (c *Controller) TryAcquireProvider(provider string) (func(), error) {
	if c == nil {
		return noopRelease, newUnavailableError(LayerProvider, DefaultRetryAfter, nil)
	}
	release, err, _ := c.tryAcquireLocal(localNeed{provider: provider})
	if err != nil {
		return noopRelease, err
	}
	return release, nil
}

// TryAcquireExecution acquires the provider/provider-supplied provider and
// account layers without waiting. It is the executor attempt-path equivalent
// of TryAcquire for callers that already own the ingress global/API-key lease.
// The returned release is idempotent and releases every acquired layer in
// reverse order; a failed account acquisition still releases a provider slot.
func (c *Controller) TryAcquireExecution(provider, accountID string) (func(), error) {
	if c == nil {
		return noopRelease, newUnavailableError(LayerProvider, DefaultRetryAfter, nil)
	}
	providerRelease, providerErr := c.TryAcquireProvider(provider)
	if providerErr != nil {
		return noopRelease, providerErr
	}
	accountRelease, accountErr := c.TryAcquireAccount(accountID)
	if accountErr != nil {
		providerRelease()
		return noopRelease, accountErr
	}
	return combineReleases(providerRelease, accountRelease), nil
}

// AcquireAccount delegates to the configured AccountAdmission. An empty
// accountID or nil admission returns a no-op success. Capacity waiting is the
// caller's routing/failover responsibility; the pool's Acquire is non-blocking.
func (c *Controller) AcquireAccount(ctx context.Context, accountID string) (func(), error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return noopRelease, err
	}
	if c == nil {
		return noopRelease, newUnavailableError(LayerAccount, DefaultRetryAfter, nil)
	}
	return c.acquireAccount(ctx, accountID)
}

// TryAcquireAccount delegates to AccountAdmission without a cancellation
// context. It is intended for the non-blocking executor.Pool.Acquire adapter.
func (c *Controller) TryAcquireAccount(accountID string) (func(), error) {
	if c == nil {
		return noopRelease, newUnavailableError(LayerAccount, DefaultRetryAfter, nil)
	}
	return c.acquireAccount(context.Background(), accountID)
}

// TryReserveMemory reserves claim.Bytes() bytes without waiting.
func (c *Controller) TryReserveMemory(claim MemoryClaim) (func(), error) {
	if c == nil {
		return noopRelease, newUnavailableError(LayerMemory, DefaultRetryAfter, nil)
	}
	if err := claim.Validate(); err != nil {
		return noopRelease, err
	}
	release, _, err := c.tryReserveMemory(claim)
	if err != nil {
		return noopRelease, err
	}
	return release, nil
}

// TryReserveMemoryBytes is TryReserveMemory for a raw byte count.
func (c *Controller) TryReserveMemoryBytes(bytes int64) (func(), error) {
	return c.TryReserveMemory(MemoryClaim{EstimatedBytes: bytes})
}

// ReserveMemory waits until the claim fits in the memory budget or ctx is
// done.
func (c *Controller) ReserveMemory(ctx context.Context, claim MemoryClaim) (func(), error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return noopRelease, err
	}
	if c == nil {
		return noopRelease, newUnavailableError(LayerMemory, DefaultRetryAfter, nil)
	}
	if err := claim.Validate(); err != nil {
		return noopRelease, err
	}
	return c.reserveMemory(ctx, claim)
}

// ReserveMemoryBytes is ReserveMemory for a raw byte count.
func (c *Controller) ReserveMemoryBytes(ctx context.Context, bytes int64) (func(), error) {
	return c.ReserveMemory(ctx, MemoryClaim{EstimatedBytes: bytes})
}

// TryAcquire attempts all applicable layers without waiting: global, API key,
// provider, memory, then account. If a later layer fails, every earlier layer
// acquired by this call is released before returning. The returned release
// function is non-nil and idempotent in every outcome.
func (c *Controller) TryAcquire(req AcquireRequest) (func(), error) {
	if c == nil {
		return noopRelease, newUnavailableError(LayerGlobal, DefaultRetryAfter, nil)
	}
	if err := req.Memory.Validate(); err != nil {
		return noopRelease, err
	}
	localRelease, localErr, _ := c.tryAcquireLocal(localNeed{
		global:      true,
		keyID:       req.APIKeyID,
		keyLimit:    req.APIKeyLimit,
		keyLimitSet: req.APIKeyLimitSet,
		provider:    req.Provider,
	})
	if localErr != nil {
		return noopRelease, localErr
	}
	memRelease, _, memErr := c.tryReserveMemory(req.Memory)
	if memErr != nil {
		localRelease()
		return noopRelease, memErr
	}
	accountRelease, accountErr := c.acquireAccountGuarded(context.Background(), req.AccountID, func() {
		memRelease()
		localRelease()
	})
	if accountErr != nil {
		memRelease()
		localRelease()
		return noopRelease, accountErr
	}
	return combineReleases(localRelease, memRelease, accountRelease), nil
}

// Acquire waits for global, API key, provider, and memory capacity and then
// performs the non-blocking account admission. It never holds a local slot
// while waiting for another layer, which prevents cross-layer deadlocks. The
// returned release function is non-nil and idempotent in every outcome.
func (c *Controller) Acquire(ctx context.Context, req AcquireRequest) (func(), error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return noopRelease, err
	}
	if c == nil {
		return noopRelease, newUnavailableError(LayerGlobal, DefaultRetryAfter, nil)
	}
	if err := req.Memory.Validate(); err != nil {
		return noopRelease, err
	}
	need := localNeed{
		global:      true,
		keyID:       req.APIKeyID,
		keyLimit:    req.APIKeyLimit,
		keyLimitSet: req.APIKeyLimitSet,
		provider:    req.Provider,
	}
	for {
		if err := ctx.Err(); err != nil {
			return noopRelease, err
		}
		localRelease, localErr, localChanged := c.tryAcquireLocal(need)
		if localErr != nil {
			if localChanged == nil {
				return noopRelease, localErr
			}
			if err := waitFor(ctx, localChanged); err != nil {
				return noopRelease, err
			}
			continue
		}

		memRelease, memChanged, memErr := c.tryReserveMemory(req.Memory)
		if memErr != nil {
			localRelease()
			var limitErr *Error
			if errors.As(memErr, &limitErr) && limitErr.IsPermanent() {
				return noopRelease, memErr
			}
			if memChanged == nil {
				return noopRelease, memErr
			}
			if err := waitFor(ctx, memChanged); err != nil {
				return noopRelease, err
			}
			continue
		}

		accountRelease, accountErr := c.acquireAccountGuarded(ctx, req.AccountID, func() {
			memRelease()
			localRelease()
		})
		if accountErr != nil {
			memRelease()
			localRelease()
			return noopRelease, accountErr
		}
		return combineReleases(localRelease, memRelease, accountRelease), nil
	}
}

func (c *Controller) acquireLocal(ctx context.Context, need localNeed) (func(), error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return noopRelease, err
	}
	if c == nil {
		return noopRelease, newUnavailableError(need.layer(), DefaultRetryAfter, nil)
	}
	for {
		if err := ctx.Err(); err != nil {
			return noopRelease, err
		}
		release, limitErr, changed := c.tryAcquireLocal(need)
		if limitErr == nil {
			return release, nil
		}
		if changed == nil {
			return noopRelease, limitErr
		}
		if err := waitFor(ctx, changed); err != nil {
			return noopRelease, err
		}
	}
}

func (c *Controller) tryAcquireLocal(need localNeed) (func(), *Error, <-chan struct{}) {
	if c == nil {
		return noopRelease, newUnavailableError(need.layer(), DefaultRetryAfter, nil), nil
	}

	keyLimit := c.cfg.APIKeyMaxInFlight
	if need.keyLimitSet {
		keyLimit = need.keyLimit
	}
	c.mu.Lock()
	acquireGlobal := need.global && c.cfg.GlobalMaxInFlight > 0
	acquireKey := need.keyID != "" && keyLimit > 0
	acquireProvider := need.provider != "" && c.cfg.ProviderMaxInFlight > 0

	if acquireGlobal && c.globalInFlight >= c.cfg.GlobalMaxInFlight {
		changed := c.changedLocked()
		limit := int64(c.cfg.GlobalMaxInFlight)
		inUse := int64(c.globalInFlight)
		retry := c.retryAfter
		c.mu.Unlock()
		return noopRelease, newRateLimitError(LayerGlobal, "", limit, inUse, retry, nil), changed
	}
	if acquireKey && c.keyInFlight[need.keyID] >= keyLimit {
		changed := c.changedLocked()
		limit := int64(keyLimit)
		inUse := int64(c.keyInFlight[need.keyID])
		retry := c.retryAfter
		c.mu.Unlock()
		return noopRelease, newRateLimitError(LayerAPIKey, need.keyID, limit, inUse, retry, nil), changed
	}
	if acquireProvider && c.providerInFlight[need.provider] >= c.cfg.ProviderMaxInFlight {
		changed := c.changedLocked()
		limit := int64(c.cfg.ProviderMaxInFlight)
		inUse := int64(c.providerInFlight[need.provider])
		retry := c.retryAfter
		c.mu.Unlock()
		return noopRelease, newRateLimitError(LayerProvider, need.provider, limit, inUse, retry, nil), changed
	}

	if acquireGlobal {
		c.globalInFlight++
	}
	if acquireKey {
		if c.keyInFlight == nil {
			c.keyInFlight = make(map[string]int)
		}
		c.keyInFlight[need.keyID]++
	}
	if acquireProvider {
		if c.providerInFlight == nil {
			c.providerInFlight = make(map[string]int)
		}
		c.providerInFlight[need.provider]++
	}
	c.mu.Unlock()

	if !acquireGlobal && !acquireKey && !acquireProvider {
		return noopRelease, nil, nil
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			c.releaseLocal(acquireGlobal, need.keyID, acquireKey, need.provider, acquireProvider)
		})
	}, nil, nil
}

func (c *Controller) releaseLocal(acquiredGlobal bool, keyID string, acquiredKey bool, provider string, acquiredProvider bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	changed := false
	if acquiredGlobal && c.globalInFlight > 0 {
		c.globalInFlight--
		changed = true
	}
	if acquiredKey {
		if count := c.keyInFlight[keyID]; count > 0 {
			if count == 1 {
				delete(c.keyInFlight, keyID)
			} else {
				c.keyInFlight[keyID] = count - 1
			}
			changed = true
		}
	}
	if acquiredProvider {
		if count := c.providerInFlight[provider]; count > 0 {
			if count == 1 {
				delete(c.providerInFlight, provider)
			} else {
				c.providerInFlight[provider] = count - 1
			}
			changed = true
		}
	}
	if changed {
		c.notifyLocked()
	}
}

func (c *Controller) changedLocked() chan struct{} {
	if c.changed == nil {
		c.changed = make(chan struct{})
	}
	return c.changed
}

func (c *Controller) notifyLocked() {
	if c.changed == nil {
		c.changed = make(chan struct{})
		return
	}
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *Controller) tryReserveMemory(claim MemoryClaim) (func(), <-chan struct{}, error) {
	if c == nil {
		return noopRelease, nil, newUnavailableError(LayerMemory, DefaultRetryAfter, nil)
	}
	if c.memory == nil {
		// A zero-value Controller disables memory admission; New always
		// installs a budget so usage remains observable.
		return noopRelease, nil, nil
	}
	return c.memory.tryReserveBytes(claim.Bytes())
}

func (c *Controller) reserveMemory(ctx context.Context, claim MemoryClaim) (func(), error) {
	if c.memory == nil {
		return noopRelease, nil
	}
	return c.memory.Reserve(ctx, claim)
}

func (c *Controller) acquireAccount(ctx context.Context, accountID string) (func(), error) {
	if accountID == "" || c.account == nil {
		return noopRelease, nil
	}
	release, err := c.account.AcquireAccount(ctx, accountID)
	if err != nil {
		if release != nil {
			release()
		}
		return noopRelease, c.normalizeAccountError(accountID, err)
	}
	if release == nil {
		return noopRelease, nil
	}
	var once sync.Once
	return func() {
		once.Do(release)
	}, nil
}

func (c *Controller) acquireAccountGuarded(ctx context.Context, accountID string, cleanup func()) (release func(), err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if cleanup != nil {
				cleanup()
			}
			panic(recovered)
		}
	}()
	return c.acquireAccount(ctx, accountID)
}

func (c *Controller) normalizeAccountError(accountID string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var admissionErr *Error
	if errors.As(err, &admissionErr) {
		copied := *admissionErr
		if copied.RetryAfter <= 0 {
			copied.RetryAfter = c.retryAfter
		}
		if copied.Scope == "" {
			copied.Scope = accountID
		}
		return &copied
	}
	if errors.Is(err, ErrRateLimited) {
		return newRateLimitError(LayerAccount, accountID, 0, 0, c.retryAfter, err)
	}
	if errors.Is(err, ErrMemoryBudgetExceeded) {
		return newMemoryError(0, 0, 0, c.retryAfter, false, err)
	}
	return newUnavailableError(LayerAccount, c.retryAfter, err)
}

func combineReleases(releases ...func()) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			var firstPanic any
			for i := len(releases) - 1; i >= 0; i-- {
				if releases[i] == nil {
					continue
				}
				func(release func()) {
					defer func() {
						if recovered := recover(); recovered != nil && firstPanic == nil {
							firstPanic = recovered
						}
					}()
					release()
				}(releases[i])
			}
			if firstPanic != nil {
				panic(firstPanic)
			}
		})
	}
}

func normalizeContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func waitFor(ctx context.Context, changed <-chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if changed == nil {
		<-ctx.Done()
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-changed:
		return nil
	}
}
