package runtime

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/providers/qoder"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

type recordingProcess struct {
	url      string
	mu       sync.Mutex
	stopped  bool
	done     chan error
	stopOnce sync.Once
}

func (p *recordingProcess) URL() string        { return p.url }
func (p *recordingProcess) Done() <-chan error { return p.done }
func (p *recordingProcess) PID() int           { return 0 }
func (p *recordingProcess) Stop() error {
	p.mu.Lock()
	p.stopped = true
	p.mu.Unlock()
	p.stopOnce.Do(func() {
		select {
		case p.done <- nil:
		default:
		}
	})
	return nil
}
func (p *recordingProcess) wasStopped() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopped
}

type recordingStarter struct {
	mu       sync.Mutex
	ports    []int
	procs    []*recordingProcess
	failNext int
	urlFor   func(port int) string
}

func (s *recordingStarter) Start(_ context.Context, _ accounts.Account, _ string, port int) (ManagedProcess, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ports = append(s.ports, port)
	if s.failNext > 0 {
		s.failNext--
		return nil, errors.New("simulated start failure")
	}
	url := "http://127.0.0.1:" + strconv.Itoa(port)
	if s.urlFor != nil {
		url = s.urlFor(port)
	}
	proc := &recordingProcess{url: url, done: make(chan error, 1)}
	s.procs = append(s.procs, proc)
	return proc, nil
}

func (s *recordingStarter) snapshot() (ports []int, procs []*recordingProcess) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.ports...), append([]*recordingProcess(nil), s.procs...)
}

func newLifecycleManager(t *testing.T, starter ProcessStarter, basePort int, startup time.Duration) (*Manager, *sqlstore.Store) {
	t.Helper()
	dataDir := t.TempDir()
	store, err := sqlstore.OpenStore(filepath.Join(dataDir, "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	manager := NewManager(ManagerConfig{
		DataDir: dataDir, BasePort: basePort, RestartDelay: 10 * time.Millisecond,
		StartupTimeout: startup,
	}, store, starter)
	t.Cleanup(func() { _ = manager.Close() })
	return manager, store
}

func createRuntimeAccount(t *testing.T, store *sqlstore.Store, name string) accounts.Account {
	t.Helper()
	account, err := store.Create(context.Background(), accounts.CreateAccount{Name: name, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCredential(context.Background(), account.ID, "native", accounts.NativeCredential{
		UserBlob: []byte("blob"), MachineID: "machine",
	}); err != nil {
		t.Fatal(err)
	}
	return account
}

func TestWorkerPortAllocationReusesReleasedPortsAndNoLeakOnFailure(t *testing.T) {
	ctx := context.Background()
	starter := &recordingStarter{failNext: 1}
	manager, store := newLifecycleManager(t, starter, 33100, 5*time.Second)
	failed := createRuntimeAccount(t, store, "failed")
	if err := manager.startAccountInternal(ctx, failed); err == nil {
		t.Fatal("expected simulated start failure")
	}
	first := createRuntimeAccount(t, store, "first")
	if err := manager.startAccountInternal(ctx, first); err != nil {
		t.Fatal(err)
	}
	second := createRuntimeAccount(t, store, "second")
	if err := manager.startAccountInternal(ctx, second); err != nil {
		t.Fatal(err)
	}
	item, _ := manager.Pool().ByID(first.ID)
	if item.URL != "http://127.0.0.1:33100" {
		t.Fatalf("failed start leaked port; first account URL = %q, want 33100", item.URL)
	}
	item2, _ := manager.Pool().ByID(second.ID)
	if item2.URL != "http://127.0.0.1:33101" {
		t.Fatalf("second account URL = %q, want 33101", item2.URL)
	}
	if err := manager.StopAccount(first.ID); err != nil {
		t.Fatal(err)
	}
	third := createRuntimeAccount(t, store, "third")
	if err := manager.startAccountInternal(ctx, third); err != nil {
		t.Fatal(err)
	}
	item3, _ := manager.Pool().ByID(third.ID)
	if item3.URL != "http://127.0.0.1:33100" {
		t.Fatalf("released port not reused: %q", item3.URL)
	}
}

func TestInProcessCredentialConversionStopsLegacyWorkerAndRemovesHome(t *testing.T) {
	ctx := context.Background()
	starter := &recordingStarter{}
	manager, store := newLifecycleManager(t, starter, 33200, 5*time.Second)
	account := createRuntimeAccount(t, store, "convert")
	if err := manager.startAccountInternal(ctx, account); err != nil {
		t.Fatal(err)
	}
	_, procs := starter.snapshot()
	if len(procs) != 1 || manager.TestProcess(account.ID) == nil {
		t.Fatalf("legacy worker not started: procs=%d process=%v", len(procs), manager.TestProcess(account.ID))
	}
	home := filepath.Join(manager.config.DataDir, "runtime", account.ID)
	if _, err := os.Stat(home); err != nil {
		t.Fatalf("runtime home missing before conversion: %v", err)
	}
	if err := store.SaveCredentialPayload(ctx, account.ID, qoder.PATCredentialFormat, []byte(`{"pat":"test"}`)); err != nil {
		t.Fatal(err)
	}
	if err := manager.startAccountInternal(ctx, account); err != nil {
		t.Fatal(err)
	}
	if !procs[0].wasStopped() {
		t.Fatal("legacy worker was not stopped after PAT conversion")
	}
	if manager.TestProcess(account.ID) != nil {
		t.Fatal("legacy process remained in the process table after PAT conversion")
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("legacy HOME was not removed: %v", err)
	}
	item, ok := manager.Pool().ByID(account.ID)
	if !ok || item.Runtime != string(providers.RuntimeInProcess) || item.Ready == nil || !*item.Ready {
		t.Fatalf("converted pool item = %+v ok=%v", item, ok)
	}
	other := createRuntimeAccount(t, store, "after-conversion")
	if err := manager.startAccountInternal(ctx, other); err != nil {
		t.Fatal(err)
	}
	otherItem, _ := manager.Pool().ByID(other.ID)
	if otherItem.URL != "http://127.0.0.1:33200" {
		t.Fatalf("converted account port was not released: %q", otherItem.URL)
	}
}

func TestWorkerStartupTimeoutRestartsUnreachableProcess(t *testing.T) {
	ctx := context.Background()
	starter := &recordingStarter{}
	manager, store := newLifecycleManager(t, starter, 33300, 30*time.Millisecond)
	account := createRuntimeAccount(t, store, "stuck-start")
	if err := manager.startAccountInternal(ctx, account); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, procs := starter.snapshot()
		if len(procs) >= 2 {
			if !procs[0].wasStopped() {
				t.Fatal("timed-out process was not stopped")
			}
			ports, _ := starter.snapshot()
			if ports[0] != 33300 || ports[1] != 33300 {
				t.Fatalf("startup restart did not reuse released port: %v", ports)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("unreachable worker was not restarted after startup timeout")
}

func TestWorkerStartupTimeoutKeepsAliveUnreadyWorker(t *testing.T) {
	ctx := context.Background()
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"ready":false,"hot":false,"hasAuthManager":false}`))
	}))
	defer health.Close()
	starter := &recordingStarter{urlFor: func(int) string { return health.URL }}
	manager, store := newLifecycleManager(t, starter, 33400, 30*time.Millisecond)
	account := createRuntimeAccount(t, store, "warming")
	if err := manager.startAccountInternal(ctx, account); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	_, procs := starter.snapshot()
	if len(procs) != 1 || procs[0].wasStopped() {
		t.Fatalf("alive but unready worker was restarted: count=%d stopped=%v", len(procs), len(procs) > 0 && procs[0].wasStopped())
	}
}
