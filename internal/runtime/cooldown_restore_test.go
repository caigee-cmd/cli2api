package runtime_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	accountruntime "github.com/caigee-cmd/cli2api/internal/runtime"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

// A persisted rate_limit cooldown can outlive the current clamp if it was
// written by an older build. Restore must bound it to the same maximum used by
// fresh classification, while quota/auth/unavailable rows keep their persisted
// deadlines and already-expired rows stay gone.
func TestRestoreClampsRateLimitCooldownAndPreservesOtherKinds(t *testing.T) {
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Now().UTC()
	overLong := now.Add(18 * time.Hour)
	short := now.Add(2 * time.Minute)
	quotaUntil := now.Add(12 * time.Hour)
	authUntil := now.Add(5 * time.Hour)
	clamped := now.Add(accounts.MaxRateLimitCooldown)

	rateAccount, err := store.Create(ctx, accounts.CreateAccount{Name: "rate", Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	quotaAccount, err := store.Create(ctx, accounts.CreateAccount{Name: "quota", Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	authAccount, err := store.Create(ctx, accounts.CreateAccount{Name: "auth", Enabled: false})
	if err != nil {
		t.Fatal(err)
	}

	if err := store.SaveCooldowns(ctx, rateAccount.ID, []accounts.CooldownRow{
		{
			AccountID: rateAccount.ID, Source: accounts.CooldownSourceUpstream, DownUntil: overLong,
			BackoffLevel: 2, Kind: accounts.KindRateLimit, Message: "workbuddy 6004 reset too far",
		},
		{
			AccountID: rateAccount.ID, Model: "glm-long", Source: accounts.CooldownSourceUpstream, DownUntil: overLong,
			BackoffLevel: 1, Kind: accounts.KindRateLimit, Message: "429", ModelKind: accounts.KindRateLimit,
		},
		{
			AccountID: rateAccount.ID, Model: "hy4flash-free", Source: accounts.CooldownSourceUpstream, DownUntil: overLong,
			BackoffLevel: 1, Kind: accounts.KindRateLimit,
			Message: "您的使用量已超出频率限制，将在 2026-12-24 02:00:00 UTC+8 重置", ModelKind: accounts.KindRateLimit,
		},
		{
			AccountID: rateAccount.ID, Model: "glm-short", Source: accounts.CooldownSourceUpstream, DownUntil: short,
			Kind: accounts.KindRateLimit, Message: "429", ModelKind: accounts.KindRateLimit,
		},
		{
			AccountID: rateAccount.ID, Model: "glm-quota", Source: accounts.CooldownSourceUpstream, DownUntil: quotaUntil,
			Kind: accounts.KindQuota, Message: "quota", ModelKind: accounts.KindQuota,
		},
		{
			AccountID: rateAccount.ID, Model: "glm-auth", Source: accounts.CooldownSourceUpstream, DownUntil: authUntil,
			Kind: accounts.KindAuth, Message: "auth", ModelKind: accounts.KindAuth,
		},
		{
			AccountID: rateAccount.ID, Model: "glm-unavailable", Source: accounts.CooldownSourceGateway, DownUntil: overLong,
			Kind: accounts.KindUnavailable, Message: "idle", ModelKind: accounts.KindUnavailable,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCooldowns(ctx, quotaAccount.ID, []accounts.CooldownRow{{
		AccountID: quotaAccount.ID, Source: accounts.CooldownSourceUpstream, DownUntil: quotaUntil,
		Kind: accounts.KindQuota, Message: "quota",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCooldowns(ctx, authAccount.ID, []accounts.CooldownRow{{
		AccountID: authAccount.ID, Source: accounts.CooldownSourceUpstream, DownUntil: authUntil,
		Kind: accounts.KindAuth, Message: "auth",
	}}); err != nil {
		t.Fatal(err)
	}
	// SaveCooldowns refuses expired rows by design, so seed one directly to
	// prove restore's LoadCooldowns path prunes legacy expired rows.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO account_cooldowns (account_id, model, source, down_until, backoff_level, kind, message, model_kind, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rateAccount.ID, "glm-expired", accounts.CooldownSourceUpstream,
		now.Add(-time.Hour).UTC().Format(time.RFC3339Nano), 0, accounts.KindRateLimit, "expired", accounts.KindRateLimit,
		now.UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}

	manager := accountruntime.NewManager(accountruntime.ManagerConfig{DataDir: t.TempDir()}, store, &fakeStarter{})
	defer manager.Close()
	for _, id := range []string{rateAccount.ID, quotaAccount.ID, authAccount.ID} {
		manager.Pool().Upsert(executor.Item{ID: id, URL: "http://127.0.0.1:1"})
	}
	manager.TestRestoreCooldownsAt(ctx, now)

	rateItem, _ := manager.Pool().ByID(rateAccount.ID)
	if !rateItem.UpstreamDownUntil.Equal(clamped) {
		t.Fatalf("account-wide rate_limit cooldown = %s, want clamp %s", rateItem.UpstreamDownUntil, clamped)
	}
	if !rateItem.DownUntil.Equal(clamped) {
		t.Fatalf("account-wide DownUntil = %s, want clamp %s", rateItem.DownUntil, clamped)
	}
	if !rateItem.ModelUpstreamDownUntil["glm-long"].Equal(clamped) ||
		!rateItem.ModelDownUntil["glm-long"].Equal(clamped) {
		t.Fatalf("model rate_limit cooldown = %s / %s, want clamp %s",
			rateItem.ModelUpstreamDownUntil["glm-long"], rateItem.ModelDownUntil["glm-long"], clamped)
	}
	if !rateItem.ModelUpstreamDownUntil["hy4flash-free"].Equal(overLong) {
		t.Fatalf("WorkBuddy reset cooldown = %s, want full provider reset %s", rateItem.ModelUpstreamDownUntil["hy4flash-free"], overLong)
	}
	if rateItem.ModelLastKind["glm-long"] != accounts.KindRateLimit || rateItem.ModelBackoff["glm-long"] != 1 {
		t.Fatalf("rate_limit metadata lost: kind=%q backoff=%d", rateItem.ModelLastKind["glm-long"], rateItem.ModelBackoff["glm-long"])
	}
	if !rateItem.ModelUpstreamDownUntil["glm-short"].Equal(short) {
		t.Fatalf("short rate_limit cooldown changed: %s, want %s", rateItem.ModelUpstreamDownUntil["glm-short"], short)
	}
	if !rateItem.ModelUpstreamDownUntil["glm-quota"].Equal(quotaUntil) {
		t.Fatalf("quota cooldown changed: %s, want %s", rateItem.ModelUpstreamDownUntil["glm-quota"], quotaUntil)
	}
	if !rateItem.ModelUpstreamDownUntil["glm-auth"].Equal(authUntil) {
		t.Fatalf("auth cooldown changed: %s, want %s", rateItem.ModelUpstreamDownUntil["glm-auth"], authUntil)
	}
	if !rateItem.ModelGatewayDownUntil["glm-unavailable"].Equal(overLong) {
		t.Fatalf("unavailable gateway cooldown changed: %s, want %s", rateItem.ModelGatewayDownUntil["glm-unavailable"], overLong)
	}
	if _, ok := rateItem.ModelDownUntil["glm-expired"]; ok {
		t.Fatal("expired cooldown was restored")
	}
	if _, ok := rateItem.ModelUpstreamDownUntil["glm-expired"]; ok {
		t.Fatal("expired model cooldown was restored")
	}
	var expiredRows int
	if err := store.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM account_cooldowns WHERE account_id = ? AND model = ?`, rateAccount.ID, "glm-expired").Scan(&expiredRows); err != nil {
		t.Fatal(err)
	}
	if expiredRows != 0 {
		t.Fatalf("expired cooldown row still in SQLite: %d", expiredRows)
	}

	quotaItem, _ := manager.Pool().ByID(quotaAccount.ID)
	if !quotaItem.UpstreamDownUntil.Equal(quotaUntil) || quotaItem.UpstreamKind != accounts.KindQuota {
		t.Fatalf("account quota cooldown changed: %s/%q", quotaItem.UpstreamDownUntil, quotaItem.UpstreamKind)
	}
	authItem, _ := manager.Pool().ByID(authAccount.ID)
	if !authItem.UpstreamDownUntil.Equal(authUntil) || authItem.UpstreamKind != accounts.KindAuth {
		t.Fatalf("account auth cooldown changed: %s/%q", authItem.UpstreamDownUntil, authItem.UpstreamKind)
	}
}
