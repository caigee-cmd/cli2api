package control

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/executor"
)

func TestEnsureReliabilitySettingsSeedsPersonalDefault(t *testing.T) {
	store := make(mapSecretStore)
	got, err := EnsureReliabilitySettings(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	want := executor.PersonalReliabilitySettings()
	if got.Circuit.RateLimit != want.Circuit.RateLimit || got.Retry.Timeout != want.Retry.Timeout {
		t.Fatalf("got=%+v want=%+v", got, want)
	}
	raw, ok, err := store.GetSecret(context.Background(), reliabilitySettingsSecret)
	if err != nil || !ok || raw == "" {
		t.Fatalf("secret missing ok=%v err=%v", ok, err)
	}
	decoded, err := executor.DecodeReliabilitySettings(raw)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Circuit.Unavailable != want.Circuit.Unavailable {
		t.Fatalf("decoded=%+v", decoded)
	}
}

func TestEnsureReliabilitySettingsRejectsCorruptJSON(t *testing.T) {
	store := mapSecretStore{reliabilitySettingsSecret: "{not-json"}
	if _, err := EnsureReliabilitySettings(context.Background(), store); err == nil {
		t.Fatal("corrupt JSON must fail")
	}
}

// mapSecretStore implements SecretStore for bootstrap unit tests.

func TestSystemPatchAppliesReliabilitySettings(t *testing.T) {
	svc, _, store, _ := newTestServices()
	pool := executor.NewPool(nil, nil)
	exec := executor.NewChatExecutor(pool, "test-key")
	var cross atomic.Bool
	sys := &System{Settings: svc.Settings, Accounts: svc.Accounts, Pool: pool, Executor: &exec, CrossProviderPool: &cross}
	view := ReliabilitySettingsView{
		Circuit: executor.CircuitPolicyView{
			Auth: 0, Quota: 0, NotReady: 0, RateLimit: 2, Unavailable: 3, Default: 0, WindowSeconds: 120,
		},
		Retry:            executor.RetryPolicy{RateLimit: 10, Timeout: 3, Unavailable: 5, Auth: 1, Quota: 1, Default: 10},
		WallClockSeconds: 180,
	}
	if err := sys.Patch(context.Background(), SystemSettingsPatch{Reliability: &view}); err != nil {
		t.Fatal(err)
	}
	current := sys.Current(context.Background())
	if current.Reliability.Circuit.RateLimit != 2 || current.Reliability.Circuit.WindowSeconds != 120 {
		t.Fatalf("reliability=%+v", current.Reliability)
	}
	if current.Reliability.Retry.Timeout != 3 || current.Reliability.WallClockSeconds != 180 {
		t.Fatalf("retry/wall=%+v", current.Reliability)
	}
	if pool.CircuitPolicySnapshot().Unavailable != 3 {
		t.Fatalf("pool circuit=%+v", pool.CircuitPolicySnapshot())
	}
	if exec.RouteWallClock != 180*time.Second {
		t.Fatalf("wall clock=%v", exec.RouteWallClock)
	}
	raw := store.secrets[reliabilitySettingsSecret]
	if raw == "" {
		t.Fatal("reliability secret not persisted")
	}
}

type mapSecretStore map[string]string

func (m mapSecretStore) GetSecret(_ context.Context, name string) (string, bool, error) {
	value, ok := m[name]
	return value, ok, nil
}

func (m mapSecretStore) SetSecret(_ context.Context, name, value string) error {
	m[name] = value
	return nil
}
