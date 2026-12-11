package accounts

import (
	"context"
	"testing"
)

func TestNormalizeProviderPolicyKeepsManualCheckinTime(t *testing.T) {
	manual := false
	policy, err := NormalizeProviderPolicy(ProviderPolicy{Provider: "qoder", Region: "cn", CheckinTime: "02:30", CheckinAuto: &manual})
	if err != nil {
		t.Fatalf("manual check-in rejected: %v", err)
	}
	if policy.CheckinTime != "02:30" || policy.CheckinScheduleAuto() {
		t.Fatalf("manual policy=%+v", policy)
	}
}

func TestNormalizeProviderPolicyRejectsManualWithoutClock(t *testing.T) {
	manual := false
	if _, err := NormalizeProviderPolicy(ProviderPolicy{Provider: "qoder", Region: "cn", CheckinAuto: &manual}); err == nil {
		t.Fatal("manual check-in without a clock was accepted")
	}
	// A provider without check-in support keeps the switch inert; saving it must
	// not fail just because there is no clock to store.
	if _, err := NormalizeProviderPolicy(ProviderPolicy{Provider: "devin", Region: "global", CheckinAuto: &manual}); err != nil {
		t.Fatalf("unsupported provider rejected: %v", err)
	}
}

func TestApplyProviderPolicyManualClockWinsOverAutoTime(t *testing.T) {
	manual := false
	policy, err := NormalizeProviderPolicy(ProviderPolicy{Provider: "qoder", Region: "cn", CheckinTime: "02:30", CheckinAuto: &manual})
	if err != nil {
		t.Fatal(err)
	}
	account := Account{Provider: "qoder", CheckinAutoTime: "11:00"}
	ApplyProviderPolicy(&account, policy)
	if account.CheckinTime != "02:30" {
		t.Fatalf("manual clock not applied: %q", account.CheckinTime)
	}
	effective, err := ResolveCheckinTime(context.Background(), stubCheckinStore{}, account)
	if err != nil || effective != "02:30" {
		t.Fatalf("effective=%q err=%v", effective, err)
	}

	auto := true
	policy, err = NormalizeProviderPolicy(ProviderPolicy{Provider: "qoder", Region: "cn", CheckinAuto: &auto})
	if err != nil {
		t.Fatal(err)
	}
	account = Account{Provider: "qoder", CheckinAutoTime: "11:00"}
	ApplyProviderPolicy(&account, policy)
	if account.CheckinTime != "" {
		t.Fatalf("auto mode kept a manual clock: %q", account.CheckinTime)
	}
	effective, err = ResolveCheckinTime(context.Background(), stubCheckinStore{}, account)
	if err != nil || effective != "11:00" {
		t.Fatalf("auto effective=%q err=%v", effective, err)
	}
}

type stubCheckinStore struct{}

func (stubCheckinStore) GetSecret(context.Context, string) (string, bool, error) {
	return "", false, nil
}
