package runtime

import (
	"testing"
	"time"
)

func TestCredentialBackoffLadder(t *testing.T) {
	cases := []struct {
		failures int
		want     time.Duration
	}{
		{0, time.Minute},
		{1, time.Minute},
		{2, 5 * time.Minute},
		{3, 30 * time.Minute},
		{4, 2 * time.Hour},
		{9, 2 * time.Hour},
	}
	for _, tc := range cases {
		if got := credentialBackoff(tc.failures); got != tc.want {
			t.Fatalf("backoff(%d)=%s want %s", tc.failures, got, tc.want)
		}
	}
}

func TestRefreshDueHonorsRetryDeadline(t *testing.T) {
	manager := &Manager{
		refreshFailures: map[string]int{},
		refreshNextAt:   map[string]time.Time{},
	}
	now := time.Now()
	account := Account{ID: "account"}
	if !manager.refreshDue(now, account) {
		t.Fatal("an unknown account must be due")
	}
	manager.maintMu.Lock()
	manager.refreshFailures["account"] = 1
	manager.refreshNextAt["account"] = now.Add(time.Minute)
	manager.maintMu.Unlock()
	if manager.refreshDue(now, account) {
		t.Fatal("retry deadline must delay the next renewal")
	}
	if !manager.refreshDue(now.Add(2*time.Minute), account) {
		t.Fatal("renewal must be due after the retry deadline")
	}
}
