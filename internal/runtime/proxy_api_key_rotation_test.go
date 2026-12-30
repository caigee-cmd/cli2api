package runtime_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	accountruntime "github.com/caigee-cmd/cli2api/internal/runtime"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

type apiKeyRotationStarter struct {
	mu sync.Mutex

	key             string
	rotatedKey      string
	rotatedStarts   int
	failRotatedAt   int
	activeProcesses map[string]*apiKeyRotationProcess
}

func (s *apiKeyRotationStarter) SetProxyAPIKey(key string) {
	s.mu.Lock()
	s.key = key
	s.mu.Unlock()
}

func (s *apiKeyRotationStarter) Start(_ context.Context, account accounts.Account, _ string, port int) (accountruntime.ManagedProcess, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.key == s.rotatedKey {
		s.rotatedStarts++
		if s.rotatedStarts == s.failRotatedAt {
			return nil, errors.New("simulated worker restart failure")
		}
	}
	if s.activeProcesses == nil {
		s.activeProcesses = make(map[string]*apiKeyRotationProcess)
	}
	process := &apiKeyRotationProcess{
		starter: s,
		account: account.ID,
		key:     s.key,
		url:     "http://127.0.0.1:" + itoa(port),
		done:    make(chan error, 1),
	}
	s.activeProcesses[account.ID] = process
	return process, nil
}

func (s *apiKeyRotationStarter) activeKeys() (string, map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make(map[string]string, len(s.activeProcesses))
	for accountID, process := range s.activeProcesses {
		keys[accountID] = process.key
	}
	return s.key, keys
}

type apiKeyRotationProcess struct {
	starter *apiKeyRotationStarter
	account string
	key     string
	url     string
	done    chan error
	once    sync.Once
}

func (p *apiKeyRotationProcess) URL() string        { return p.url }
func (p *apiKeyRotationProcess) Done() <-chan error { return p.done }
func (p *apiKeyRotationProcess) PID() int           { return 0 }

func (p *apiKeyRotationProcess) Stop() error {
	p.once.Do(func() {
		p.starter.mu.Lock()
		if p.starter.activeProcesses[p.account] == p {
			delete(p.starter.activeProcesses, p.account)
		}
		p.starter.mu.Unlock()
		p.done <- nil
	})
	return nil
}

func TestReplaceProxyAPIKeyRestoresWorkersAfterPartialRestartFailure(t *testing.T) {
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "proxy-api-key-rollback.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	for _, name := range []string{"first", "second"} {
		if _, err := store.Create(ctx, accounts.CreateAccount{Name: name, Provider: "qoder", Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	starter := &apiKeyRotationStarter{
		key:             "previous-key",
		rotatedKey:      "rotated-key",
		failRotatedAt:   2,
		activeProcesses: make(map[string]*apiKeyRotationProcess),
	}
	manager := accountruntime.NewManager(accountruntime.ManagerConfig{
		DataDir: t.TempDir(), ProxyAPIKey: "previous-key",
	}, store, starter)
	t.Cleanup(func() { _ = manager.Close() })
	if err := manager.Start(ctx); err != nil {
		t.Fatalf("start manager: %v", err)
	}
	_, active := starter.activeKeys()
	if len(active) != 2 {
		t.Fatalf("initial active workers = %d, want 2", len(active))
	}

	if err := manager.ReplaceProxyAPIKey(ctx, "rotated-key"); err == nil {
		t.Fatal("partial restart failure was not returned")
	}
	if got := manager.ProxyAPIKey(); got != "previous-key" {
		t.Fatalf("manager proxy API key = %q, want previous-key", got)
	}
	starterKey, active := starter.activeKeys()
	if starterKey != "previous-key" {
		t.Fatalf("starter proxy API key = %q, want previous-key", starterKey)
	}
	if len(active) != 2 {
		t.Fatalf("active workers after rollback = %d, want 2", len(active))
	}
	for accountID, key := range active {
		if key != "previous-key" {
			t.Errorf("account %s still uses proxy API key %q", accountID, key)
		}
	}
}
