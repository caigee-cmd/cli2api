package runtime

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

type inProcessProbeStep struct {
	health providers.AccountHealth
	err    error
}

type inProcessRecoveryProber struct {
	mu    sync.Mutex
	steps []inProcessProbeStep
	calls int
}

type inProcessBarrierStep struct {
	health        providers.AccountHealth
	err           error
	started       chan struct{}
	release       chan struct{}
	ignoreContext bool
}

type inProcessBarrierProber struct {
	mu    sync.Mutex
	steps []inProcessBarrierStep
	calls int
}

func (p *inProcessBarrierProber) Probe(ctx context.Context, _ string) (providers.AccountHealth, error) {
	p.mu.Lock()
	index := p.calls
	p.calls++
	if index >= len(p.steps) {
		p.mu.Unlock()
		return providers.AccountHealth{}, nil
	}
	step := p.steps[index]
	p.mu.Unlock()

	if step.started != nil {
		close(step.started)
	}
	if step.release != nil {
		if step.ignoreContext {
			<-step.release
		} else {
			select {
			case <-step.release:
			case <-ctx.Done():
				return providers.AccountHealth{}, ctx.Err()
			}
		}
	}
	return step.health, step.err
}

func (p *inProcessBarrierProber) Quota(context.Context, string) (*providers.QuotaInfo, error) {
	return nil, nil
}

func (p *inProcessBarrierProber) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *inProcessRecoveryProber) Probe(context.Context, string) (providers.AccountHealth, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if len(p.steps) == 0 {
		return providers.AccountHealth{}, nil
	}
	index := p.calls - 1
	if index >= len(p.steps) {
		index = len(p.steps) - 1
	}
	step := p.steps[index]
	return step.health, step.err
}

func (p *inProcessRecoveryProber) Quota(context.Context, string) (*providers.QuotaInfo, error) {
	return nil, nil
}

func (p *inProcessRecoveryProber) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func newInProcessRecoveryFixture(t *testing.T, prober providers.AccountProber) (*Manager, *sqlstore.Store, accounts.Account) {
	t.Helper()
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "runtime.db"))
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.Create(ctx, accounts.CreateAccount{
		Name: "transient", Provider: "workbuddy", Region: "cn", Enabled: true,
	})
	if err != nil {
		store.Close()
		t.Fatal(err)
	}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Prober: prober})
	manager := NewManager(ManagerConfig{DataDir: t.TempDir()}, store, &noopStarter{})
	manager.SetProviders(registry)
	manager.Pool().Upsert(executor.Item{
		ID: account.ID, Provider: "workbuddy", Runtime: string(providers.RuntimeInProcess),
	})
	t.Cleanup(func() {
		_ = manager.Close()
		_ = store.Close()
	})
	return manager, store, account
}

func markInProcessRecoveryDue(manager *Manager, accountID string) {
	manager.Pool().MergeHealth(accountID, false, false, 0, 0, "temporary upstream failure")
	manager.mu.Lock()
	manager.inProcessRecovery[accountID] = inProcessRecoveryState{}
	manager.mu.Unlock()
}

func waitInProcessProbeRefs(t *testing.T, manager *Manager, accountID string, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		manager.inProcessProbeMu.Lock()
		gate := manager.inProcessProbeGates[accountID]
		refs := 0
		if gate != nil {
			refs = gate.refs
		}
		manager.inProcessProbeMu.Unlock()
		if refs == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("probe gate refs=%d, want %d", refs, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func waitInProcessProbeGone(t *testing.T, manager *Manager, accountID string) {
	t.Helper()
	waitInProcessProbeRefs(t, manager, accountID, 0)
	manager.inProcessProbeMu.Lock()
	_, present := manager.inProcessProbeGates[accountID]
	manager.inProcessProbeMu.Unlock()
	if present {
		t.Fatal("idle probe gate was not removed")
	}
}

func TestInProcessRecoveryBackoffTiers(t *testing.T) {
	want := []time.Duration{2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, 30 * time.Minute}
	for failures, expected := range want {
		if got := inProcessRecoveryDelay(failures); got != expected {
			t.Fatalf("backoff after %d recovery failures = %s, want %s", failures, got, expected)
		}
	}
}

func TestRecoverUnreadyInProcessAfterTransientFailure(t *testing.T) {
	transient := &providers.Error{Kind: accounts.KindUnavailable, Status: 503, Message: "temporary upstream 503"}
	prober := &inProcessRecoveryProber{steps: []inProcessProbeStep{
		{err: transient},
		{health: providers.AccountHealth{Ready: true, UID: "uid-1"}},
	}}
	manager, store, account := newInProcessRecoveryFixture(t, prober)
	ctx := context.Background()

	if err := manager.RefreshAccount(ctx, account.ID, false); err == nil {
		t.Fatal("transient probe failure unexpectedly returned nil")
	}
	stored, err := store.Get(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != "error" || stored.LastErrorKind != accounts.KindUnavailable {
		t.Fatalf("transient failure not persisted: %+v", stored)
	}
	item, _ := manager.Pool().ByID(account.ID)
	if item.Ready == nil || *item.Ready {
		t.Fatalf("transient failure must temporarily remove routing readiness: %+v", item)
	}

	base := time.Now().UTC()
	delay := inProcessRecoveryDelay(0)
	manager.recoverUnreadyInProcess(ctx, base)
	if got := prober.callCount(); got != 1 {
		t.Fatalf("first sweep retried before the quiet window: calls=%d", got)
	}
	manager.recoverUnreadyInProcess(ctx, base.Add(delay-time.Second))
	if got := prober.callCount(); got != 1 {
		t.Fatalf("sweep retried before backoff expired: calls=%d", got)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	manager.recoverUnreadyInProcess(canceled, base.Add(delay+time.Second))
	if got := prober.callCount(); got != 1 {
		t.Fatalf("canceled maintenance sweep probed upstream: calls=%d", got)
	}

	manager.recoverUnreadyInProcess(ctx, base.Add(delay+time.Second))
	if got := prober.callCount(); got != 2 {
		t.Fatalf("due recovery probe calls=%d, want 2", got)
	}
	item, _ = manager.Pool().ByID(account.ID)
	if item.Ready == nil || !*item.Ready || item.RuntimeState != "ready" {
		t.Fatalf("successful recovery did not restore routing: %+v", item)
	}
	stored, err = store.Get(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != "ready" || stored.RemoteUID != "uid-1" {
		t.Fatalf("successful recovery not persisted: %+v", stored)
	}
	manager.mu.Lock()
	_, scheduled := manager.inProcessRecovery[account.ID]
	manager.mu.Unlock()
	if scheduled {
		t.Fatal("successful recovery left a retry schedule behind")
	}
}

func TestRecoverUnreadyInProcessBacksOffRepeatedFailures(t *testing.T) {
	transient := &providers.Error{Kind: accounts.KindUnavailable, Status: 503, Message: "temporary upstream 503"}
	prober := &inProcessRecoveryProber{steps: []inProcessProbeStep{
		{err: transient},
		{err: transient},
		{health: providers.AccountHealth{Ready: true, Hot: true, UID: "uid-2"}},
	}}
	manager, _, account := newInProcessRecoveryFixture(t, prober)
	ctx := context.Background()
	if err := manager.RefreshAccount(ctx, account.ID, false); err == nil {
		t.Fatal("transient probe failure unexpectedly returned nil")
	}

	base := time.Now().UTC()
	firstDelay := inProcessRecoveryDelay(0)
	manager.recoverUnreadyInProcess(ctx, base)
	attempt := base.Add(firstDelay + time.Second)
	manager.recoverUnreadyInProcess(ctx, attempt)
	if got := prober.callCount(); got != 2 {
		t.Fatalf("first due recovery calls=%d, want 2", got)
	}

	manager.mu.Lock()
	state := manager.inProcessRecovery[account.ID]
	manager.mu.Unlock()
	if state.failures != 1 || !state.next.Equal(attempt.Add(inProcessRecoveryDelay(1))) {
		t.Fatalf("failure backoff state=%+v", state)
	}
	manager.recoverUnreadyInProcess(ctx, attempt.Add(time.Second))
	if got := prober.callCount(); got != 2 {
		t.Fatalf("repeated failure did not back off: calls=%d", got)
	}

	manager.recoverUnreadyInProcess(ctx, state.next.Add(time.Second))
	if got := prober.callCount(); got != 3 {
		t.Fatalf("second due recovery calls=%d, want 3", got)
	}
	item, _ := manager.Pool().ByID(account.ID)
	if item.Ready == nil || !*item.Ready {
		t.Fatalf("third probe did not restore readiness: %+v", item)
	}
}

func TestRecoverUnreadyInProcessNeverPromotesAuthFailure(t *testing.T) {
	authErr := &providers.Error{Kind: accounts.KindAuth, Status: 401, Message: "invalid credential"}
	prober := &inProcessRecoveryProber{steps: []inProcessProbeStep{
		{err: authErr},
		{health: providers.AccountHealth{Ready: true, Hot: true, UID: "must-not-be-used"}},
	}}
	manager, store, account := newInProcessRecoveryFixture(t, prober)
	ctx := context.Background()
	if err := manager.RefreshAccount(ctx, account.ID, false); err == nil {
		t.Fatal("auth probe failure unexpectedly returned nil")
	}
	stored, err := store.Get(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != "login_required" || stored.LastErrorKind != accounts.KindAuth {
		t.Fatalf("auth failure not persisted: %+v", stored)
	}

	base := time.Now().UTC()
	manager.recoverUnreadyInProcess(ctx, base)
	manager.recoverUnreadyInProcess(ctx, base.Add(24*time.Hour))
	if got := prober.callCount(); got != 1 {
		t.Fatalf("auth account was automatically re-probed: calls=%d", got)
	}
	item, _ := manager.Pool().ByID(account.ID)
	if item.Ready == nil || *item.Ready {
		t.Fatalf("auth account was promoted without a credential change: %+v", item)
	}
	stored, err = store.Get(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != "login_required" || stored.LastErrorKind != accounts.KindAuth {
		t.Fatalf("auth status changed during automatic recovery: %+v", stored)
	}
}

func TestInProcessProbeGateSerializesOldAutomaticFailureBeforeManualSuccess(t *testing.T) {
	transient := &providers.Error{Kind: accounts.KindUnavailable, Status: 503, Message: "stale automatic failure"}
	automaticStarted := make(chan struct{})
	releaseAutomatic := make(chan struct{})
	prober := &inProcessBarrierProber{steps: []inProcessBarrierStep{
		{err: transient, started: automaticStarted, release: releaseAutomatic},
		{health: providers.AccountHealth{Ready: true, Hot: true, UID: "manual-success"}},
	}}
	manager, store, account := newInProcessRecoveryFixture(t, prober)
	markInProcessRecoveryDue(manager, account.ID)

	automaticDone := make(chan struct{})
	go func() {
		manager.recoverUnreadyInProcess(context.Background(), time.Now().Add(24*time.Hour))
		close(automaticDone)
	}()
	<-automaticStarted

	manualDone := make(chan error, 1)
	go func() {
		manualDone <- manager.RefreshAccount(context.Background(), account.ID, false)
	}()
	waitInProcessProbeRefs(t, manager, account.ID, 2)
	close(releaseAutomatic)

	if err := <-manualDone; err != nil {
		t.Fatalf("manual refresh: %v", err)
	}
	<-automaticDone
	if got := prober.callCount(); got != 2 {
		t.Fatalf("probe calls=%d, want automatic then manual", got)
	}
	item, ok := manager.Pool().ByID(account.ID)
	if !ok || item.Ready == nil || !*item.Ready || item.Hot == nil || !*item.Hot {
		t.Fatalf("old automatic failure overwrote manual success: %+v ok=%v", item, ok)
	}
	stored, err := store.Get(context.Background(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != "ready" || stored.RemoteUID != "manual-success" {
		t.Fatalf("manual success was not the final persisted state: %+v", stored)
	}
}

func TestAutomaticRecoverySkipsProbeAfterManualRestoresReadyAccount(t *testing.T) {
	manualStarted := make(chan struct{})
	releaseManual := make(chan struct{})
	prober := &inProcessBarrierProber{steps: []inProcessBarrierStep{
		{health: providers.AccountHealth{Ready: true, Hot: true, UID: "manual-ready"}, started: manualStarted, release: releaseManual},
		{err: &providers.Error{Kind: accounts.KindUnavailable, Status: 503, Message: "must not run"}},
	}}
	manager, _, account := newInProcessRecoveryFixture(t, prober)
	markInProcessRecoveryDue(manager, account.ID)

	manualDone := make(chan error, 1)
	go func() {
		manualDone <- manager.RefreshAccount(context.Background(), account.ID, false)
	}()
	<-manualStarted

	automaticDone := make(chan struct{})
	go func() {
		manager.recoverUnreadyInProcess(context.Background(), time.Now().Add(24*time.Hour))
		close(automaticDone)
	}()
	waitInProcessProbeRefs(t, manager, account.ID, 2)
	close(releaseManual)

	if err := <-manualDone; err != nil {
		t.Fatalf("manual refresh: %v", err)
	}
	<-automaticDone
	if got := prober.callCount(); got != 1 {
		t.Fatalf("automatic recovery issued a stale Probe: calls=%d, want 1", got)
	}
	item, ok := manager.Pool().ByID(account.ID)
	if !ok || item.Ready == nil || !*item.Ready {
		t.Fatalf("manual readiness lost after automatic recheck: %+v ok=%v", item, ok)
	}
}

func TestInProcessProbeGateKeepsLaterManualAuthFailure(t *testing.T) {
	automaticStarted := make(chan struct{})
	releaseAutomatic := make(chan struct{})
	authErr := &providers.Error{Kind: accounts.KindAuth, Status: 401, Message: "later manual auth failure"}
	prober := &inProcessBarrierProber{steps: []inProcessBarrierStep{
		{health: providers.AccountHealth{Ready: true, Hot: true, UID: "automatic-success"}, started: automaticStarted, release: releaseAutomatic},
		{err: authErr},
	}}
	manager, store, account := newInProcessRecoveryFixture(t, prober)
	markInProcessRecoveryDue(manager, account.ID)

	automaticDone := make(chan struct{})
	go func() {
		manager.recoverUnreadyInProcess(context.Background(), time.Now().Add(24*time.Hour))
		close(automaticDone)
	}()
	<-automaticStarted

	manualDone := make(chan error, 1)
	go func() {
		manualDone <- manager.RefreshAccount(context.Background(), account.ID, false)
	}()
	waitInProcessProbeRefs(t, manager, account.ID, 2)
	close(releaseAutomatic)

	if err := <-manualDone; !providers.IsAuthFailure(err) {
		t.Fatalf("manual auth failure error=%v", err)
	}
	<-automaticDone
	item, ok := manager.Pool().ByID(account.ID)
	if !ok || item.Ready == nil || *item.Ready {
		t.Fatalf("automatic success remained ready after the later manual auth failure: %+v ok=%v", item, ok)
	}
	stored, err := store.Get(context.Background(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != "login_required" || stored.LastErrorKind != accounts.KindAuth {
		t.Fatalf("manual auth failure was not the final persisted state: %+v", stored)
	}
}

func TestInProcessProbeCanceledWhileWaitingDoesNotProbe(t *testing.T) {
	prober := &inProcessBarrierProber{steps: []inProcessBarrierStep{{
		health: providers.AccountHealth{Ready: true},
	}}}
	manager, _, account := newInProcessRecoveryFixture(t, prober)

	holderCtx := context.Background()
	holder, ok := manager.acquireInProcessProbe(holderCtx, account.ID)
	if !ok {
		t.Fatal("could not acquire probe gate for cancellation test")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- manager.RefreshAccount(ctx, account.ID, false)
	}()
	waitInProcessProbeRefs(t, manager, account.ID, 2)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter error=%v, want context.Canceled", err)
	}
	if got := prober.callCount(); got != 0 {
		t.Fatalf("canceled waiter issued %d Probe calls", got)
	}
	holder.release()
	waitInProcessProbeGone(t, manager, account.ID)
}

func TestInProcessProbeCanceledInFlightDoesNotApply(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	prober := &inProcessBarrierProber{steps: []inProcessBarrierStep{{
		health:        providers.AccountHealth{Ready: true, UID: "must-not-apply"},
		started:       started,
		release:       release,
		ignoreContext: true,
	}}}
	manager, store, account := newInProcessRecoveryFixture(t, prober)
	markInProcessRecoveryDue(manager, account.ID)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- manager.RefreshAccount(ctx, account.ID, false)
	}()
	<-started
	cancel()
	close(release)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled in-flight Probe error=%v, want context.Canceled", err)
	}
	item, ok := manager.Pool().ByID(account.ID)
	if !ok || item.Ready == nil || *item.Ready {
		t.Fatalf("canceled Probe changed readiness: %+v ok=%v", item, ok)
	}
	stored, err := store.Get(context.Background(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status == "ready" || stored.RemoteUID == "must-not-apply" {
		t.Fatalf("canceled Probe wrote account state: %+v", stored)
	}
	waitInProcessProbeGone(t, manager, account.ID)
}

func TestInProcessProbeResultIsFencedAfterStopAndRestart(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	prober := &inProcessBarrierProber{steps: []inProcessBarrierStep{{
		health:  providers.AccountHealth{Ready: true, UID: "must-not-apply"},
		started: started,
		release: release,
	}}}
	manager, store, account := newInProcessRecoveryFixture(t, prober)
	markInProcessRecoveryDue(manager, account.ID)

	done := make(chan error, 1)
	go func() {
		done <- manager.RefreshAccount(context.Background(), account.ID, false)
	}()
	<-started
	if err := manager.stopAccount(account.ID); err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	_, scheduled := manager.inProcessRecovery[account.ID]
	manager.mu.Unlock()
	if scheduled {
		t.Fatal("stop left an automatic recovery schedule behind")
	}
	if err := manager.startAccount(context.Background(), account); err != nil {
		t.Fatalf("restart account: %v", err)
	}
	close(release)
	if err := <-done; !errors.Is(err, errInProcessProbeObsolete) {
		t.Fatalf("probe outcome after stop error=%v, want obsolete", err)
	}
	item, ok := manager.Pool().ByID(account.ID)
	if !ok || item.RuntimeState != "starting" {
		t.Fatalf("old Probe changed the restarted item: %+v ok=%v", item, ok)
	}
	stored, err := store.Get(context.Background(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status == "ready" || stored.RemoteUID == "must-not-apply" {
		t.Fatalf("restarted account received stale probe result: %+v", stored)
	}
	waitInProcessProbeGone(t, manager, account.ID)
}
