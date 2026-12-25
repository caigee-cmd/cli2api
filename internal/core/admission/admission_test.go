package admission_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/admission"
)

func mustNew(t *testing.T, cfg admission.Config, account admission.AccountAdmission) *admission.Controller {
	t.Helper()
	c, err := admission.New(cfg, account)
	if err != nil {
		t.Fatalf("admission.New: %v", err)
	}
	return c
}

func requireAdmissionError(t *testing.T, err error) *admission.Error {
	t.Helper()
	if err == nil {
		t.Fatal("expected an admission error, got nil")
	}
	var admissionErr *admission.Error
	if !errors.As(err, &admissionErr) {
		t.Fatalf("error %T (%v) is not *admission.Error", err, err)
	}
	return admissionErr
}

func assertIdle(t *testing.T, c *admission.Controller, keys, providers []string) {
	t.Helper()
	if got := c.GlobalInFlight(); got != 0 {
		t.Fatalf("GlobalInFlight = %d, want 0", got)
	}
	for _, key := range keys {
		if got := c.APIKeyInFlight(key); got != 0 {
			t.Fatalf("APIKeyInFlight(%q) = %d, want 0", key, got)
		}
	}
	for _, provider := range providers {
		if got := c.ProviderInFlight(provider); got != 0 {
			t.Fatalf("ProviderInFlight(%q) = %d, want 0", provider, got)
		}
	}
	if got := c.MemoryUsed(); got != 0 {
		t.Fatalf("MemoryUsed = %d, want 0", got)
	}
}

func TestDefaultConfigAndZeroSemantics(t *testing.T) {
	cfg := admission.DefaultConfig()
	if cfg.GlobalMaxInFlight != admission.DefaultGlobalMaxInFlight ||
		cfg.APIKeyMaxInFlight != admission.DefaultAPIKeyMaxInFlight ||
		cfg.ProviderMaxInFlight != admission.DefaultProviderMaxInFlight ||
		cfg.MemoryBudgetBytes != admission.DefaultMemoryBudgetBytes ||
		cfg.RetryAfter != admission.DefaultRetryAfter {
		t.Fatalf("DefaultConfig = %+v", cfg)
	}

	defaulted := admission.NewDefault(nil)
	if got := defaulted.Limits(); got != cfg {
		t.Fatalf("NewDefault limits = %+v, want %+v", got, cfg)
	}

	// A zero-value Config disables every cap. DefaultConfig/NewDefault are the
	// explicit opt-in path for built-in defaults.
	c := mustNew(t, admission.Config{}, nil)
	for i := 0; i < 8; i++ {
		release, err := c.TryAcquireGlobal()
		if err != nil {
			t.Fatalf("disabled global layer rejected request %d: %v", i, err)
		}
		release()
		release()
	}
	if got := c.GlobalInFlight(); got != 0 {
		t.Fatalf("GlobalInFlight = %d, want 0", got)
	}
	if got := c.MemoryAvailable(); got != -1 {
		t.Fatalf("disabled memory budget Available = %d, want -1", got)
	}
	release, err := c.TryReserveMemory(admission.MemoryClaim{EstimatedBytes: 1 << 40})
	if err != nil {
		t.Fatalf("disabled memory budget rejected claim: %v", err)
	}
	if got := c.MemoryUsed(); got != 1<<40 {
		t.Fatalf("MemoryUsed = %d, want %d", got, int64(1<<40))
	}
	release()
	release()
	if got := c.MemoryUsed(); got != 0 {
		t.Fatalf("MemoryUsed after double release = %d, want 0", got)
	}
	if got := c.Limits().RetryAfter; got != admission.DefaultRetryAfter {
		t.Fatalf("zero RetryAfter normalized to %s, want %s", got, admission.DefaultRetryAfter)
	}

	negative := []admission.Config{
		{GlobalMaxInFlight: -1},
		{APIKeyMaxInFlight: -1},
		{ProviderMaxInFlight: -1},
		{MemoryBudgetBytes: -1},
		{RetryAfter: -time.Second},
	}
	for _, bad := range negative {
		if _, err := admission.New(bad, nil); !errors.Is(err, admission.ErrInvalidConfig) {
			t.Fatalf("New(%+v) error = %v, want ErrInvalidConfig", bad, err)
		}
	}
}

func TestGlobalConcurrencyLimitAndIdempotentRelease(t *testing.T) {
	c := mustNew(t, admission.Config{GlobalMaxInFlight: 2, RetryAfter: 2 * time.Second}, nil)
	r1, err := c.TryAcquireGlobal()
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	r2, err := c.TryAcquireGlobal()
	if err != nil {
		t.Fatalf("second acquire: %v", err)
	}
	r3, err := c.TryAcquireGlobal()
	if r3 == nil {
		t.Fatal("failed acquire must return a non-nil no-op release")
	}
	r3()
	r3()
	limitErr := requireAdmissionError(t, err)
	if !errors.Is(err, admission.ErrRateLimited) {
		t.Fatalf("errors.Is(ErrRateLimited) = false for %v", err)
	}
	if limitErr.Layer != admission.LayerGlobal || limitErr.Limit != 2 || limitErr.InUse != 2 {
		t.Fatalf("limit error = %+v", limitErr)
	}
	if limitErr.HTTPStatus() != 429 || limitErr.Code() != admission.CodeRateLimit {
		t.Fatalf("status/code = %d/%q", limitErr.HTTPStatus(), limitErr.Code())
	}
	if got := limitErr.RetryAfterHeader(); got != "2" {
		t.Fatalf("Retry-After = %q, want 2", got)
	}

	// Repeated concurrent release must decrement exactly once.
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r1()
		}()
	}
	wg.Wait()
	if got := c.GlobalInFlight(); got != 1 {
		t.Fatalf("GlobalInFlight after concurrent double release = %d, want 1", got)
	}

	r4, err := c.TryAcquireGlobal()
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	r2()
	r2()
	r4()
	r4()
	if got := c.GlobalInFlight(); got != 0 {
		t.Fatalf("GlobalInFlight after all releases = %d, want 0", got)
	}
}

func TestPerKeyAndProviderIsolation(t *testing.T) {
	c := mustNew(t, admission.Config{
		APIKeyMaxInFlight:   1,
		ProviderMaxInFlight: 1,
	}, nil)

	keyA, err := c.TryAcquireAPIKey("key-a")
	if err != nil {
		t.Fatalf("key-a first acquire: %v", err)
	}
	_, err = c.TryAcquireAPIKey("key-a")
	keyErr := requireAdmissionError(t, err)
	if keyErr.Layer != admission.LayerAPIKey || keyErr.Scope != "key-a" || keyErr.Limit != 1 || keyErr.InUse != 1 {
		t.Fatalf("key limit error = %+v", keyErr)
	}
	keyB, err := c.TryAcquireAPIKey("key-b")
	if err != nil {
		t.Fatalf("key-b must be isolated from key-a: %v", err)
	}
	keyA()
	keyA()
	if got := c.APIKeyInFlight("key-a"); got != 0 {
		t.Fatalf("APIKeyInFlight(key-a) = %d, want 0", got)
	}
	keyA2, err := c.TryAcquireAPIKey("key-a")
	if err != nil {
		t.Fatalf("key-a acquire after release: %v", err)
	}
	keyB()
	keyA2()
	keyB()

	// Empty key IDs are not applicable and must not consume the per-key cap.
	for i := 0; i < 4; i++ {
		release, err := c.TryAcquireAPIKey("")
		if err != nil {
			t.Fatalf("empty keyID rejected: %v", err)
		}
		release()
	}

	providerX, err := c.TryAcquireProvider("provider-x")
	if err != nil {
		t.Fatalf("provider-x first acquire: %v", err)
	}
	_, err = c.TryAcquireProvider("provider-x")
	providerErr := requireAdmissionError(t, err)
	if providerErr.Layer != admission.LayerProvider || providerErr.Scope != "provider-x" || providerErr.Limit != 1 || providerErr.InUse != 1 {
		t.Fatalf("provider limit error = %+v", providerErr)
	}
	providerY, err := c.TryAcquireProvider("provider-y")
	if err != nil {
		t.Fatalf("provider-y must be isolated from provider-x: %v", err)
	}
	providerX()
	providerX()
	if got := c.ProviderInFlight("provider-x"); got != 0 {
		t.Fatalf("ProviderInFlight(provider-x) = %d, want 0", got)
	}
	providerX2, err := c.TryAcquireProvider("provider-x")
	if err != nil {
		t.Fatalf("provider-x acquire after release: %v", err)
	}
	providerY()
	providerX2()
	providerX2()

	if got := c.ProviderInFlight("provider-x"); got != 0 {
		t.Fatalf("ProviderInFlight(provider-x) = %d, want 0", got)
	}
}

func TestGlobalBlocksAcrossKeysAndProviders(t *testing.T) {
	c := mustNew(t, admission.Config{
		GlobalMaxInFlight:   1,
		APIKeyMaxInFlight:   4,
		ProviderMaxInFlight: 4,
	}, nil)
	first, err := c.TryAcquire(admission.AcquireRequest{APIKeyID: "key-a", Provider: "p1"})
	if err != nil {
		t.Fatalf("first aggregate acquire: %v", err)
	}
	second, err := c.TryAcquire(admission.AcquireRequest{APIKeyID: "key-b", Provider: "p2"})
	if second == nil {
		t.Fatal("failed aggregate acquire must return a non-nil release")
	}
	second()
	limitErr := requireAdmissionError(t, err)
	if limitErr.Layer != admission.LayerGlobal || limitErr.HTTPStatus() != 429 {
		t.Fatalf("global rejection = %+v", limitErr)
	}
	first()
	first()
	third, err := c.TryAcquire(admission.AcquireRequest{APIKeyID: "key-b", Provider: "p2"})
	if err != nil {
		t.Fatalf("acquire after global release: %v", err)
	}
	third()
	third()
	assertIdle(t, c, []string{"key-a", "key-b"}, []string{"p1", "p2"})
}

func TestAggregatePartialFailureReleasesAllLayers(t *testing.T) {
	req := admission.AcquireRequest{
		APIKeyID:  "key-a",
		Provider:  "provider-a",
		AccountID: "account-a",
		Memory:    admission.MemoryClaim{EstimatedBytes: 50},
	}

	t.Run("account rejection", func(t *testing.T) {
		account := admission.NewAccountCallbacks(func(string) bool { return false }, func(string) {})
		c := mustNew(t, admission.Config{
			GlobalMaxInFlight:   1,
			APIKeyMaxInFlight:   1,
			ProviderMaxInFlight: 1,
			MemoryBudgetBytes:   100,
		}, account)
		release, err := c.TryAcquire(req)
		if release == nil {
			t.Fatal("rejected aggregate acquire returned nil release")
		}
		release()
		release()
		limitErr := requireAdmissionError(t, err)
		if limitErr.Layer != admission.LayerAccount || limitErr.HTTPStatus() != 429 {
			t.Fatalf("account rejection = %+v", limitErr)
		}
		assertIdle(t, c, []string{req.APIKeyID}, []string{req.Provider})
	})

	t.Run("memory rejection", func(t *testing.T) {
		account := admission.NewAccountCallbacks(func(string) bool { return true }, func(string) {})
		c := mustNew(t, admission.Config{
			GlobalMaxInFlight:   1,
			APIKeyMaxInFlight:   1,
			ProviderMaxInFlight: 1,
			MemoryBudgetBytes:   100,
		}, account)
		oversized := req
		oversized.Memory = admission.MemoryClaim{EstimatedBytes: 101}
		release, err := c.TryAcquire(oversized)
		if release == nil {
			t.Fatal("memory rejection returned nil release")
		}
		release()
		limitErr := requireAdmissionError(t, err)
		if !errors.Is(err, admission.ErrMemoryBudgetExceeded) || limitErr.HTTPStatus() != 503 || !limitErr.IsPermanent() {
			t.Fatalf("memory rejection = %+v (is memory=%v)", limitErr, errors.Is(err, admission.ErrMemoryBudgetExceeded))
		}
		assertIdle(t, c, []string{req.APIKeyID}, []string{req.Provider})
	})

	t.Run("account panic releases earlier layers", func(t *testing.T) {
		account := admission.AccountCallbacks{
			AcquireFunc: func(string) bool { panic("account callback panic") },
		}
		c := mustNew(t, admission.Config{
			GlobalMaxInFlight:   1,
			APIKeyMaxInFlight:   1,
			ProviderMaxInFlight: 1,
			MemoryBudgetBytes:   100,
		}, account)

		func() {
			defer func() {
				if recovered := recover(); recovered == nil {
					t.Fatal("expected account callback panic to propagate")
				}
			}()
			_, _ = c.TryAcquire(req)
		}()
		assertIdle(t, c, []string{req.APIKeyID}, []string{req.Provider})

		func() {
			defer func() {
				if recovered := recover(); recovered == nil {
					t.Fatal("expected account callback panic to propagate from Acquire")
				}
			}()
			_, _ = c.Acquire(context.Background(), req)
		}()
		assertIdle(t, c, []string{req.APIKeyID}, []string{req.Provider})
	})
}

func TestCanceledContextDoesNotLeakSlots(t *testing.T) {
	var accountCalls atomic.Int32
	account := admission.NewAccountCallbacks(func(string) bool {
		accountCalls.Add(1)
		return true
	}, func(string) {})
	c := mustNew(t, admission.Config{
		GlobalMaxInFlight:   1,
		APIKeyMaxInFlight:   1,
		ProviderMaxInFlight: 1,
		MemoryBudgetBytes:   100,
	}, account)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	calls := []struct {
		name string
		call func() (func(), error)
	}{
		{"AcquireGlobal", func() (func(), error) { return c.AcquireGlobal(ctx) }},
		{"AcquireAPIKey", func() (func(), error) { return c.AcquireAPIKey(ctx, "key-a") }},
		{"AcquireProvider", func() (func(), error) { return c.AcquireProvider(ctx, "provider-a") }},
		{"AcquireAccount", func() (func(), error) { return c.AcquireAccount(ctx, "account-a") }},
		{"ReserveMemory", func() (func(), error) {
			return c.ReserveMemory(ctx, admission.MemoryClaim{EstimatedBytes: 10})
		}},
		{"Acquire", func() (func(), error) {
			return c.Acquire(ctx, admission.AcquireRequest{
				APIKeyID:  "key-a",
				Provider:  "provider-a",
				AccountID: "account-a",
				Memory:    admission.MemoryClaim{EstimatedBytes: 10},
			})
		}},
	}
	for _, tc := range calls {
		release, err := tc.call()
		if release == nil {
			t.Fatalf("%s returned nil release on cancellation", tc.name)
		}
		release()
		release()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%s error = %v, want context.Canceled", tc.name, err)
		}
	}
	if got := accountCalls.Load(); got != 0 {
		t.Fatalf("account callback called %d times with canceled context, want 0", got)
	}
	assertIdle(t, c, []string{"key-a"}, []string{"provider-a"})
}

func TestDeferredReleaseOnPanic(t *testing.T) {
	c := mustNew(t, admission.Config{GlobalMaxInFlight: 1}, nil)
	func() {
		defer func() {
			if recovered := recover(); recovered == nil {
				t.Fatal("expected panic to propagate")
			}
		}()
		release, err := c.TryAcquireGlobal()
		if err != nil {
			t.Fatalf("acquire: %v", err)
		}
		defer release()
		panic("handler panic")
	}()
	if got := c.GlobalInFlight(); got != 0 {
		t.Fatalf("GlobalInFlight after panic = %d, want 0", got)
	}
	release, err := c.TryAcquireGlobal()
	if err != nil {
		t.Fatalf("acquire after panic cleanup: %v", err)
	}
	release()
}

type fakePool struct {
	mu           sync.Mutex
	limit        int
	counts       map[string]int
	acquireCalls int
}

func newFakePool(limit int) *fakePool {
	return &fakePool{limit: limit, counts: make(map[string]int)}
}

func (p *fakePool) Acquire(accountID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.acquireCalls++
	if p.counts[accountID] >= p.limit {
		return false
	}
	p.counts[accountID]++
	return true
}

func (p *fakePool) Release(accountID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.counts[accountID] > 0 {
		p.counts[accountID]--
	}
}

func (p *fakePool) count(accountID string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.counts[accountID]
}

func (p *fakePool) acquireCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.acquireCalls
}

func TestAccountCallbacksAdapter(t *testing.T) {
	pool := newFakePool(1)
	c := mustNew(t, admission.Config{}, admission.NewAccountCallbacks(pool.Acquire, pool.Release))

	r1, err := c.TryAcquireAccount("acct-1")
	if err != nil {
		t.Fatalf("acct-1 acquire: %v", err)
	}
	_, err = c.TryAcquireAccount("acct-1")
	limitErr := requireAdmissionError(t, err)
	if limitErr.Layer != admission.LayerAccount || limitErr.Scope != "acct-1" || limitErr.HTTPStatus() != 429 {
		t.Fatalf("account rejection = %+v", limitErr)
	}
	if got := limitErr.RetryAfterHeader(); got != "1" {
		t.Fatalf("account Retry-After = %q, want 1", got)
	}
	r2, err := c.TryAcquireAccount("acct-2")
	if err != nil {
		t.Fatalf("acct-2 must be isolated from acct-1: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r1()
		}()
	}
	wg.Wait()
	if got := pool.count("acct-1"); got != 0 {
		t.Fatalf("pool acct-1 count = %d, want 0 after idempotent release", got)
	}
	r1Again, err := c.TryAcquireAccount("acct-1")
	if err != nil {
		t.Fatalf("acct-1 acquire after release: %v", err)
	}
	r1Again()
	r2()
	r2()
	if got := pool.count("acct-1"); got != 0 {
		t.Fatalf("pool acct-1 count = %d, want 0", got)
	}
	if got := pool.count("acct-2"); got != 0 {
		t.Fatalf("pool acct-2 count = %d, want 0", got)
	}

	before := pool.acquireCount()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	release, err := c.AcquireAccount(ctx, "acct-1")
	if release == nil {
		t.Fatal("canceled AcquireAccount returned nil release")
	}
	release()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled AcquireAccount error = %v, want context.Canceled", err)
	}
	if got := pool.acquireCount(); got != before {
		t.Fatalf("pool callback called on canceled context: before=%d after=%d", before, got)
	}

	// The adapter must make even a non-idempotent raw release idempotent.
	var releaseCalls atomic.Int32
	adapter := admission.NewAccountCallbacks(
		func(string) bool { return true },
		func(string) { releaseCalls.Add(1) },
	)
	c2 := mustNew(t, admission.Config{}, adapter)
	rawRelease, err := c2.TryAcquireAccount("acct-x")
	if err != nil {
		t.Fatalf("raw callback acquire: %v", err)
	}
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rawRelease()
		}()
	}
	wg.Wait()
	if got := releaseCalls.Load(); got != 1 {
		t.Fatalf("raw release called %d times, want 1", got)
	}

	// A zero callback adapter disables account admission.
	c3 := mustNew(t, admission.Config{}, admission.AccountCallbacks{})
	disabled, err := c3.TryAcquireAccount("acct-disabled")
	if err != nil {
		t.Fatalf("disabled account adapter rejected request: %v", err)
	}
	disabled()
	disabled()
}

type errorAccount struct{ err error }

func (a errorAccount) AcquireAccount(context.Context, string) (func(), error) {
	return nil, a.err
}

func TestUnavailableAndInvalidInputs(t *testing.T) {
	var nilController *admission.Controller
	release, err := nilController.TryAcquireGlobal()
	if release == nil {
		t.Fatal("nil controller returned nil release")
	}
	release()
	nilControllerErr := requireAdmissionError(t, err)
	if !errors.Is(err, admission.ErrServiceUnavailable) || nilControllerErr.HTTPStatus() != 503 || nilControllerErr.Code() != admission.CodeServiceUnavailable {
		t.Fatalf("nil controller error = %v, status=%d code=%q", err, nilControllerErr.HTTPStatus(), nilControllerErr.Code())
	}
	_, err = nilController.Acquire(context.Background(), admission.AcquireRequest{Memory: admission.MemoryClaim{EstimatedBytes: 1}})
	if !errors.Is(err, admission.ErrServiceUnavailable) {
		t.Fatalf("nil controller Acquire error = %v, want ErrServiceUnavailable", err)
	}
	_, err = nilController.TryReserveMemoryBytes(1)
	if !errors.Is(err, admission.ErrServiceUnavailable) {
		t.Fatalf("nil controller memory error = %v, want ErrServiceUnavailable", err)
	}

	var nilMemory *admission.MemoryBudget
	release, err = nilMemory.TryReserveBytes(1)
	if release == nil {
		t.Fatal("nil memory budget returned nil release")
	}
	release()
	nilMemoryErr := requireAdmissionError(t, err)
	if !errors.Is(err, admission.ErrServiceUnavailable) || nilMemoryErr.HTTPStatus() != 503 || nilMemoryErr.Code() != admission.CodeServiceUnavailable {
		t.Fatalf("nil memory error = %v, status=%d code=%q", err, nilMemoryErr.HTTPStatus(), nilMemoryErr.Code())
	}

	// An unexpected account-admission error is normalized to a 503 service
	// unavailable rejection while preserving the cause.
	c := mustNew(t, admission.Config{
		GlobalMaxInFlight:   1,
		APIKeyMaxInFlight:   1,
		ProviderMaxInFlight: 1,
		MemoryBudgetBytes:   100,
	}, errorAccount{err: errors.New("pool offline")})
	release, err = c.TryAcquire(admission.AcquireRequest{
		APIKeyID:  "key-a",
		Provider:  "provider-a",
		AccountID: "acct-a",
		Memory:    admission.MemoryClaim{EstimatedBytes: 10},
	})
	if release == nil {
		t.Fatal("unavailable account returned nil release")
	}
	release()
	accountErr := requireAdmissionError(t, err)
	if !errors.Is(err, admission.ErrServiceUnavailable) || accountErr.HTTPStatus() != 503 || accountErr.Code() != admission.CodeServiceUnavailable {
		t.Fatalf("account unavailable error = %v, status=%d code=%q", err, accountErr.HTTPStatus(), accountErr.Code())
	}
	assertIdle(t, c, []string{"key-a"}, []string{"provider-a"})

	if _, err := admission.NewMemoryBudget(-1); !errors.Is(err, admission.ErrInvalidConfig) {
		t.Fatalf("negative memory budget error = %v, want ErrInvalidConfig", err)
	}
	valid := mustNew(t, admission.Config{}, nil)
	if _, err := valid.TryReserveMemoryBytes(-1); !errors.Is(err, admission.ErrInvalidClaim) {
		t.Fatalf("negative memory claim error = %v, want ErrInvalidClaim", err)
	}
	if _, err := valid.TryReserveMemory(admission.MemoryClaim{DeclaredBytes: -1}); !errors.Is(err, admission.ErrInvalidClaim) {
		t.Fatalf("negative declared claim error = %v, want ErrInvalidClaim", err)
	}
}

func TestReleasePanicStillReleasesOtherLayers(t *testing.T) {
	account := admission.NewAccountCallbacks(
		func(string) bool { return true },
		func(string) { panic("account release panic") },
	)
	c := mustNew(t, admission.Config{
		GlobalMaxInFlight:   1,
		APIKeyMaxInFlight:   1,
		ProviderMaxInFlight: 1,
		MemoryBudgetBytes:   100,
	}, account)
	release, err := c.TryAcquire(admission.AcquireRequest{
		APIKeyID:  "key-a",
		Provider:  "provider-a",
		AccountID: "acct-a",
		Memory:    admission.MemoryClaim{EstimatedBytes: 50},
	})
	if err != nil {
		t.Fatalf("TryAcquire: %v", err)
	}
	func() {
		defer func() {
			if recovered := recover(); recovered == nil {
				t.Fatal("expected release panic to propagate")
			}
		}()
		release()
	}()
	assertIdle(t, c, []string{"key-a"}, []string{"provider-a"})
	// sync.Once semantics make the repeated call a no-op even after a panic.
	release()
	assertIdle(t, c, []string{"key-a"}, []string{"provider-a"})
}

func TestErrorRetryAfterRounding(t *testing.T) {
	err := &admission.Error{
		Layer:      admission.LayerGlobal,
		Limit:      1,
		RetryAfter: 1500 * time.Millisecond,
		Cause:      admission.ErrRateLimited,
	}
	if got := err.RetryAfterSeconds(); got != 2 {
		t.Fatalf("RetryAfterSeconds = %d, want 2", got)
	}
	if got := err.RetryAfterHeader(); got != "2" {
		t.Fatalf("RetryAfterHeader = %q, want 2", got)
	}
}
