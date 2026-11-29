package store

import (
	"context"
	"database/sql"
	"errors"
	"github.com/caigee-cmd/cli2api/internal/accounts"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestStoreCreatesAndReloadsAccount(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "qoder.db")

	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	created, err := store.Create(ctx, accounts.CreateAccount{
		Name:        "Work",
		Enabled:     true,
		MaxInFlight: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == "" {
		t.Fatal("expected generated account id")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.Get(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Work" || !got.Enabled || got.MaxInFlight != 4 {
		t.Fatalf("reloaded account = %+v", got)
	}
}

func TestStorePersistsModelContextSettings(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "qoder.db")
	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetModelContext(ctx, "minimax-m3", 500000); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, ok, err := reopened.GetModelContext(ctx, "minimax-m3")
	if err != nil {
		t.Fatal(err)
	}
	if !ok || got != 500000 {
		t.Fatalf("model context = %d, %v", got, ok)
	}
	if err := reopened.SetModelContext(ctx, "minimax-m3", -1); err == nil {
		t.Fatal("expected negative context length to fail")
	}
	if err := reopened.SetModelContext(ctx, "minimax-m3", 0); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := reopened.GetModelContext(ctx, "minimax-m3"); err != nil || ok {
		t.Fatalf("deleted model context ok=%v err=%v", ok, err)
	}
}

func TestStorePersistsAppSecrets(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "qoder.db")
	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSecret(ctx, "proxy_api_key", "secret-value"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, ok, err := reopened.GetSecret(ctx, "proxy_api_key")
	if err != nil || !ok || got != "secret-value" {
		t.Fatalf("secret = %q, %v, %v", got, ok, err)
	}
}

func TestStoreMigratesLegacyModelContextKeys(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "qoder.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE model_settings (
  model_id TEXT PRIMARY KEY,
  context_length INTEGER NOT NULL,
  updated_at TEXT NOT NULL
);
INSERT INTO model_settings (model_id, context_length, updated_at) VALUES
  ('mmodel', 750000, '2026-01-01T00:00:00Z'),
  ('qmodel', 250000, '2026-01-01T00:00:00Z');`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for model, want := range map[string]int{
		"minimax-m3":   750000,
		"qwen3.7-plus": 250000,
		"glm-5.2":      250000,
	} {
		got, ok, err := reopened.GetModelContext(ctx, model)
		if err != nil || !ok || got != want {
			t.Fatalf("model context %s = %d, %v, %v", model, got, ok, err)
		}
	}
}

func TestAccountModelRoutingRoundTrip(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "qoder.db")
	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "one", Provider: "qoder", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(ctx, account.ID, accounts.UpdateAccount{
		SetModelRouting: true,
		ModelAliases:    map[string]string{"Kimi K3": "kimi-k2.6"},
		EnabledModels:   []string{"kimi-k2.6", "glm-5.2"},
	}); err != nil {
		t.Fatal(err)
	}
	store.Close()

	reopened, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.Get(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ModelAliases["kimi-k3"] != "kimi-k2.6" || !got.ModelsRestricted || len(got.EnabledModels) != 2 {
		t.Fatalf("routing=%+v restricted=%v enabled=%v", got.ModelAliases, got.ModelsRestricted, got.EnabledModels)
	}
}

func TestProviderModelMaxModeIsIndependentOfQoderContext(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetModelContext(ctx, "glm-5.2", 500000); err != nil {
		t.Fatal(err)
	}
	if err := store.SetProviderModelMaxMode(ctx, "trae", "glm-5.2", true); err != nil {
		t.Fatal(err)
	}
	got, ok, err := store.GetModelContext(ctx, "glm-5.2")
	if err != nil || !ok || got != 500000 {
		t.Fatalf("qoder context changed: %d %v %v", got, ok, err)
	}
	maxMode, err := store.GetProviderModelMaxMode(ctx, "trae", "glm-5.2")
	if err != nil || !maxMode {
		t.Fatalf("trae max mode=%v %v", maxMode, err)
	}
	if err := store.SetProviderModelMaxMode(ctx, "trae", "glm-5.2", false); err != nil {
		t.Fatal(err)
	}
	maxMode, err = store.GetProviderModelMaxMode(ctx, "trae", "glm-5.2")
	if err != nil || maxMode {
		t.Fatalf("reset max mode=%v %v", maxMode, err)
	}
}

func TestProviderModelReasoningEffortPersistsWithMaxMode(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetProviderModelSetting(ctx, "workbuddy", "glm-5.3", accounts.ProviderModelSetting{ReasoningEffort: "xhigh"}); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetProviderModelSetting(ctx, "workbuddy", "glm-5.3")
	if err != nil || got.MaxMode || got.ReasoningEffort != "xhigh" {
		t.Fatalf("workbuddy setting=%+v %v", got, err)
	}
	if err := store.SetProviderModelSetting(ctx, "trae", "glm-5.3", accounts.ProviderModelSetting{MaxMode: true, ReasoningEffort: "low"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetProviderModelMaxMode(ctx, "trae", "glm-5.3", false); err != nil {
		t.Fatal(err)
	}
	got, err = store.GetProviderModelSetting(ctx, "trae", "glm-5.3")
	if err != nil || got.MaxMode || got.ReasoningEffort != "low" {
		t.Fatalf("trae setting after max off=%+v %v", got, err)
	}
}

func TestStoreCreatesNamedAPIKeys(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	secret := "sk_store_test_secret"
	all, err := store.InsertAPIKey(ctx, accounts.StoredAPIKey{
		Name: "All", Prefix: accounts.APIKeyPrefix(secret), KeyHash: accounts.HashAPIKey(secret), Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if all.Providers == nil || len(all.Providers) != 0 || all.Secret != "" {
		t.Fatalf("empty allowlist providers = %#v", all)
	}
	listedAll, err := store.ListAPIKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(listedAll) != 1 || listedAll[0].Providers == nil || listedAll[0].Secret != "" {
		t.Fatalf("listed empty allowlist = %+v", listedAll)
	}
	if err := store.DeleteAPIKey(ctx, all.ID); err != nil {
		t.Fatal(err)
	}

	created, err := store.InsertAPIKey(ctx, accounts.StoredAPIKey{
		Name: "CI", Prefix: accounts.APIKeyPrefix(secret), KeyHash: accounts.HashAPIKey(secret),
		Providers: []string{"qoder"}, Enabled: true, MaxInFlight: 3, ModelAggregation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Secret != "" || created.ID == "" || created.Prefix == "" || created.MaxInFlight != 3 || !created.ModelAggregation {
		t.Fatalf("created key leaked secret fields: %+v", created)
	}
	listed, err := store.ListAPIKeys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].Secret != "" || listed[0].ID != created.ID {
		t.Fatalf("listed = %+v", listed)
	}
	got, ok, err := store.LookupAPIKey(ctx, secret)
	if err != nil || !ok || got.ID != created.ID {
		t.Fatalf("lookup = %+v ok=%v err=%v", got, ok, err)
	}
	updated, err := store.SaveAPIKey(ctx, accounts.StoredAPIKey{
		ID: created.ID, Name: "CI prod", Prefix: created.Prefix, Providers: []string{"qoder", "trae"}, Enabled: false,
		MaxInFlight: 6, ModelAggregation: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "CI prod" || updated.Enabled || len(updated.Providers) != 2 || updated.Secret != "" || updated.MaxInFlight != 6 || updated.ModelAggregation {
		t.Fatalf("updated = %+v", updated)
	}
	if err := store.DeleteAPIKey(ctx, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetAPIKey(ctx, created.ID); !errors.Is(err, accounts.ErrAPIKeyNotFound) {
		t.Fatalf("deleted key err = %v", err)
	}
}

func TestStoreSavesNativeCredential(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "Imported", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	want := accounts.NativeCredential{UserBlob: []byte("encrypted-user"), MachineID: "machine-1"}
	if err := store.SaveCredential(ctx, account.ID, "native", want); err != nil {
		t.Fatal(err)
	}
	got, err := store.LoadCredential(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if string(got.UserBlob) != string(want.UserBlob) || got.MachineID != want.MachineID {
		t.Fatalf("credential = %+v", got)
	}
	updated, err := store.Get(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.AuthType != "native" {
		t.Fatalf("auth type = %q", updated.AuthType)
	}
}

func TestStoreListsUpdatesAndDeletesAccounts(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	first, _ := store.Create(ctx, accounts.CreateAccount{Name: "A", Enabled: true})
	_, _ = store.Create(ctx, accounts.CreateAccount{Name: "B", Enabled: false})

	if err := store.Update(ctx, first.ID, accounts.UpdateAccount{Name: "Primary", Enabled: boolPtr(false), MaxInFlight: intPtr(7)}); err != nil {
		t.Fatal(err)
	}
	items, err := store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Name != "Primary" || items[0].Enabled || items[0].MaxInFlight != 7 {
		t.Fatalf("accounts = %+v", items)
	}
	if err := store.Delete(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, first.ID); !errors.Is(err, accounts.ErrAccountNotFound) {
		t.Fatalf("get deleted account error = %v", err)
	}
}

func TestStoreDefaultsDropSystemPromptOn(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "wb", Provider: "workbuddy", Region: "cn"})
	if err != nil {
		t.Fatal(err)
	}
	if !account.DropSystemPrompt {
		t.Fatalf("new account must default to dropping system prompts: %+v", account)
	}
	reloaded, err := store.Get(ctx, account.ID)
	if err != nil || !reloaded.DropSystemPrompt {
		t.Fatalf("reloaded=%+v err=%v", reloaded, err)
	}
	if err := store.Update(ctx, account.ID, accounts.UpdateAccount{DropSystemPrompt: boolPtr(false)}); err != nil {
		t.Fatal(err)
	}
	updated, err := store.Get(ctx, account.ID)
	if err != nil || updated.DropSystemPrompt {
		t.Fatalf("updated=%+v err=%v", updated, err)
	}
}

func TestStoreDefaultsTraeKeepsSystemPrompt(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "trae", Provider: "trae", Region: "cn"})
	if err != nil {
		t.Fatal(err)
	}
	if account.DropSystemPrompt {
		t.Fatalf("new trae account must keep system prompts: %+v", account)
	}
	on := true
	explicit, err := store.Create(ctx, accounts.CreateAccount{
		Name: "trae-drop", Provider: "trae", Region: "cn", DropSystemPrompt: &on,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !explicit.DropSystemPrompt {
		t.Fatalf("explicit trae drop must stick: %+v", explicit)
	}
}

func TestStoreMigratesExistingTraeToKeepSystemPrompt(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "qoder.db")
	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	account, err := store.Create(ctx, accounts.CreateAccount{
		Name: "legacy-trae", Provider: "trae", Region: "cn", DropSystemPrompt: boolPtr(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE accounts SET drop_system_prompt = 1 WHERE id = ?`, account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `DELETE FROM schema_migrations WHERE filename = ?`, "024_trae_keep_system_prompt.sql"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	got, err := reopened.Get(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DropSystemPrompt {
		t.Fatalf("migration 024 must keep existing trae system prompts: %+v", got)
	}
}

func TestStoreCreateHonorsDropSystemPromptAndInFlight(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	account, err := store.Create(ctx, accounts.CreateAccount{
		Name: "wb", Provider: "workbuddy", Region: "cn",
		MaxInFlight: 6, Priority: 80, DropSystemPrompt: boolPtr(false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if account.MaxInFlight != 6 || account.Priority != 80 || account.DropSystemPrompt {
		t.Fatalf("created=%+v", account)
	}
	reloaded, err := store.Get(ctx, account.ID)
	if err != nil || reloaded.MaxInFlight != 6 || reloaded.Priority != 80 || reloaded.DropSystemPrompt {
		t.Fatalf("reloaded=%+v err=%v", reloaded, err)
	}
}

func TestStoreDefaultsWorkBuddyAutoCheckinOff(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "wb", Provider: "workbuddy", Region: "cn"})
	if err != nil {
		t.Fatal(err)
	}
	if account.WorkBuddyAutoCheckin {
		t.Fatalf("auto check-in must default off: %+v", account)
	}
	if account.WorkBuddyCheckinTime != "09:00" {
		t.Fatalf("default check-in time=%q", account.WorkBuddyCheckinTime)
	}
	if err := store.Update(ctx, account.ID, accounts.UpdateAccount{
		WorkBuddyAutoCheckin: boolPtr(true), WorkBuddyCheckinTime: stringPtr("18:30"),
	}); err != nil {
		t.Fatal(err)
	}
	updated, err := store.Get(ctx, account.ID)
	if err != nil || !updated.WorkBuddyAutoCheckin || updated.WorkBuddyCheckinTime != "18:30" {
		t.Fatalf("updated=%+v err=%v", updated, err)
	}
	at := time.Date(2026, 8, 30, 9, 5, 0, 0, time.UTC)
	if err := store.RecordCheckin(ctx, account.ID, "success", "签到成功", at); err != nil {
		t.Fatal(err)
	}
	recorded, err := store.Get(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if recorded.LastCheckinMsg != "签到成功" || recorded.LastCheckinStatus != "success" || recorded.LastCheckinAt == "" {
		t.Fatalf("recorded=%+v", recorded)
	}
	records, err := store.ListCheckinRecords(ctx, account.ID, 20)
	if err != nil || len(records) != 1 || records[0].Status != "success" || records[0].Message != recorded.LastCheckinMsg {
		t.Fatalf("records=%+v err=%v", records, err)
	}
}

func TestStoreCreateWorkBuddyCheckinTimeFallsBackToAuto(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SetSecret(ctx, accounts.WorkBuddyCheckinTimeSecret, "07:15"); err != nil {
		t.Fatal(err)
	}
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "wb", Provider: "workbuddy", Region: "cn"})
	if err != nil {
		t.Fatal(err)
	}
	if account.WorkBuddyCheckinTime != "07:15" {
		t.Fatalf("created time=%q", account.WorkBuddyCheckinTime)
	}
	if err := store.Update(ctx, account.ID, accounts.UpdateAccount{WorkBuddyCheckinTime: stringPtr("")}); err != nil {
		t.Fatal(err)
	}
	updated, err := store.Get(ctx, account.ID)
	if err != nil || updated.WorkBuddyCheckinTime != "07:15" {
		t.Fatalf("updated=%+v err=%v", updated, err)
	}
}

func TestStoreRejectsInvalidWorkBuddyCheckinTime(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.Create(ctx, accounts.CreateAccount{
		Name: "wb", Provider: "workbuddy", Region: "cn", WorkBuddyCheckinTime: "9:00",
	}); err == nil {
		t.Fatal("expected invalid create time")
	}
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "wb", Provider: "workbuddy", Region: "cn"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(ctx, account.ID, accounts.UpdateAccount{WorkBuddyCheckinTime: stringPtr("24:00")}); err == nil {
		t.Fatal("expected invalid update time")
	}
}

func boolPtr(value bool) *bool       { return &value }
func intPtr(value int) *int          { return &value }
func stringPtr(value string) *string { return &value }

func TestCooldownsSurviveReopen(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "qoder.db")

	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "Work", Enabled: true, MaxInFlight: 4})
	if err != nil {
		t.Fatal(err)
	}
	future := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	past := time.Now().UTC().Add(-time.Hour)
	rows := []accounts.CooldownRow{
		{AccountID: account.ID, DownUntil: future, BackoffLevel: 3, Kind: accounts.KindRateLimit, Message: "slow down"},
		{AccountID: account.ID, Model: "glm-5.3", DownUntil: future, BackoffLevel: 2, Kind: accounts.KindQuota, Message: "out of quota"},
		{AccountID: account.ID, Model: "expired-model", DownUntil: past, Kind: accounts.KindRateLimit},
	}
	if err := store.SaveCooldowns(ctx, account.ID, rows); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	loaded, err := reopened.LoadCooldowns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 2 {
		t.Fatalf("expired rows must be pruned, got %d: %+v", len(loaded), loaded)
	}
	byModel := map[string]accounts.CooldownRow{}
	for _, row := range loaded {
		key := row.Model
		if key == "" {
			key = "<account>"
		}
		byModel[key] = row
	}
	accountWide, ok := byModel["<account>"]
	if !ok || accountWide.BackoffLevel != 3 || !accountWide.DownUntil.Equal(future) {
		t.Fatalf("account cooldown lost: %+v", accountWide)
	}
	scoped, ok := byModel["glm-5.3"]
	if !ok || scoped.BackoffLevel != 2 || scoped.Kind != accounts.KindQuota {
		t.Fatalf("model cooldown lost: %+v", scoped)
	}
}

func TestSaveCooldownsReplacesStaleRows(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "qoder.db")
	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "Work", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	future := time.Now().UTC().Add(time.Hour)
	if err := store.SaveCooldowns(ctx, account.ID, []accounts.CooldownRow{
		{AccountID: account.ID, Model: "old-model", DownUntil: future, Kind: accounts.KindRateLimit},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveCooldowns(ctx, account.ID, []accounts.CooldownRow{
		{AccountID: account.ID, Model: "new-model", DownUntil: future, Kind: accounts.KindRateLimit},
	}); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.LoadCooldowns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 || loaded[0].Model != "new-model" {
		t.Fatalf("save must replace the account's rows, got %+v", loaded)
	}
}

func TestLoadCooldownsPrunesExpired(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "qoder.db")
	store, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "Work", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	stale := time.Now().UTC().Add(-time.Minute)
	if err := store.SaveCooldowns(ctx, account.ID, []accounts.CooldownRow{
		{AccountID: account.ID, DownUntil: stale, Kind: accounts.KindRateLimit},
	}); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.LoadCooldowns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 0 {
		t.Fatalf("expired cooldown must not be written or returned, got %+v", loaded)
	}
}

func TestStorePersistsQuotaAndStatus(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "Quota", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	quota := &accounts.QuotaSnapshot{Used: 100, Total: 100, Remaining: 0, Percentage: 100, Unit: "credits", Exceeded: true}
	if err := store.SaveQuota(ctx, account.ID, quota); err != nil {
		t.Fatal(err)
	}
	stored, err := store.Get(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Quota == nil || stored.Quota.Remaining != 0 || stored.Quota.Exceeded != true {
		t.Fatalf("quota = %+v", stored.Quota)
	}
	if stored.Status != "quota_exhausted" || !stored.Enabled {
		t.Fatalf("account state = %+v", stored)
	}
	if err := store.SaveQuota(ctx, account.ID, &accounts.QuotaSnapshot{Used: 10, Total: 100, Remaining: 90, Percentage: 10, Unit: "credits"}); err != nil {
		t.Fatal(err)
	}
	stored, err = store.Get(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != "ready" || stored.Quota == nil || stored.Quota.Remaining != 90 {
		t.Fatalf("recovered account state = %+v", stored)
	}
	if err := store.SaveQuota(ctx, account.ID, &accounts.QuotaSnapshot{
		Used: 100, Total: 100, Percentage: 100, Exceeded: false,
		HasResourcePackage: true, ResourcePackageRemaining: 25,
	}); err != nil {
		t.Fatal(err)
	}
	stored, err = store.Get(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != "ready" || stored.Quota == nil || stored.Quota.Exceeded {
		t.Fatalf("resource-package account state = %+v", stored)
	}
}

func TestListRawBatchesAccountRouting(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "routing-batch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	first, err := store.Create(ctx, accounts.CreateAccount{Name: "first", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Create(ctx, accounts.CreateAccount{Name: "second", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx,
		`INSERT INTO account_model_aliases (account_id, alias, model_id) VALUES (?, ?, ?), (?, ?, ?)`,
		first.ID, "fast", "qwen3-coder", second.ID, "smart", "qwen3-max"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx,
		`INSERT INTO account_enabled_models (account_id, model_id) VALUES (?, ?), (?, ?)`,
		second.ID, "qwen3-coder", second.ID, "qwen3-max"); err != nil {
		t.Fatal(err)
	}

	list, err := store.ListRaw(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("accounts = %d, want 2", len(list))
	}
	byID := make(map[string]accounts.Account, len(list))
	for _, account := range list {
		byID[account.ID] = account
	}
	if got := byID[first.ID].ModelAliases["fast"]; got != "qwen3-coder" {
		t.Fatalf("first alias = %q", got)
	}
	if byID[first.ID].ModelsRestricted {
		t.Fatal("first account should not be model-restricted")
	}
	if got := byID[second.ID].ModelAliases["smart"]; got != "qwen3-max" {
		t.Fatalf("second alias = %q", got)
	}
	if got := len(byID[second.ID].EnabledModels); got != 2 {
		t.Fatalf("second enabled models = %d, want 2", got)
	}
	if !byID[second.ID].ModelsRestricted {
		t.Fatal("second account should be model-restricted")
	}
}
