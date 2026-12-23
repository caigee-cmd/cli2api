package runtime_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/events"
	"github.com/caigee-cmd/cli2api/internal/executor"
	accountruntime "github.com/caigee-cmd/cli2api/internal/runtime"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

func TestAccountEventPublishesModelCooldownSnapshot(t *testing.T) {
	ctx := context.Background()
	store, err := sqlstore.OpenStore(filepath.Join(t.TempDir(), "cooldown-events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "WorkBuddy", Provider: "workbuddy", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	manager := accountruntime.NewManager(accountruntime.ManagerConfig{DataDir: t.TempDir()}, store, &fakeStarter{})
	defer manager.Close()

	ready := true
	manager.Pool().Upsert(executor.Item{
		ID: account.ID, Provider: "workbuddy", Ready: &ready,
		Models: []string{"hy4flash-free", "deepseek-v4.1-flash"},
	})
	stream, cancel := manager.SubscribeEvents(0)
	defer cancel()
	manager.Pool().MarkClassified(account.ID, executor.Classified{
		Kind: accounts.KindRateLimit, Model: "hy4flash-free", Cooldown: time.Minute,
		Message: "WorkBuddy 6004", Source: executor.CooldownSourceUpstream,
	})

	select {
	case event := <-stream:
		state, ok := event.Data.(events.AccountState)
		if !ok {
			t.Fatalf("event data = %#v, want AccountState", event.Data)
		}
		until := state.ModelCooldowns["hy4flash-free"]
		if until == "" || state.ModelCooldownSources["hy4flash-free"] != accounts.CooldownSourceUpstream {
			t.Fatalf("model cooldown projection = %+v / %+v", state.ModelCooldowns, state.ModelCooldownSources)
		}
		if len(state.ModelCooldowns) != 1 || state.Ready == false {
			t.Fatalf("account event = %+v, want only the limited model and a ready account", state)
		}
	case <-time.After(time.Second):
		t.Fatal("account cooldown event not published")
	}
}

func TestSplitCooldownClocksPersistRestoreAndQuotaRecovery(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "cooldowns.db")
	store, err := sqlstore.OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	account, err := store.Create(ctx, accounts.CreateAccount{Name: "DualClock", Enabled: true, Provider: "trae"})
	if err != nil {
		t.Fatal(err)
	}
	manager := accountruntime.NewManager(accountruntime.ManagerConfig{DataDir: t.TempDir()}, store, &fakeStarter{})
	if err := manager.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	pool := manager.Pool()
	pool.MarkClassified(account.ID, executor.Classified{
		Kind: accounts.KindQuota, Cooldown: time.Hour, Message: "quota",
		Source: executor.CooldownSourceUpstream,
	})
	pool.MarkClassified(account.ID, executor.Classified{
		Kind: accounts.KindNotReady, Cooldown: 30 * time.Second, Message: "not ready",
		Source: executor.CooldownSourceGateway,
	})
	pool.MarkClassified(account.ID, executor.Classified{
		Kind: accounts.KindRateLimit, Model: "glm-5.2", Cooldown: 40 * time.Second, Message: "429",
		Source: executor.CooldownSourceUpstream,
	})
	pool.MarkClassified(account.ID, executor.Classified{
		Kind: accounts.KindUnavailable, Model: "glm-5.3", Cooldown: 20 * time.Second, Message: "idle",
		Source: executor.CooldownSourceGateway,
	})
	manager.Flush()

	rows, err := store.LoadCooldowns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	type rowKey struct{ model, source string }
	persisted := map[rowKey]accounts.CooldownRow{}
	for _, row := range rows {
		if row.AccountID == account.ID {
			persisted[rowKey{row.Model, row.Source}] = row
		}
	}
	for _, key := range []rowKey{{"", accounts.CooldownSourceUpstream}, {"", accounts.CooldownSourceGateway}, {"glm-5.2", accounts.CooldownSourceUpstream}, {"glm-5.3", accounts.CooldownSourceGateway}} {
		if _, ok := persisted[key]; !ok {
			t.Fatalf("missing persisted cooldown row %+v, got %+v", key, persisted)
		}
	}
	if persisted[rowKey{"", accounts.CooldownSourceUpstream}].Kind != accounts.KindQuota ||
		persisted[rowKey{"", accounts.CooldownSourceGateway}].Kind != accounts.KindNotReady {
		t.Fatalf("account rows lost their source kinds: %+v", persisted)
	}

	views, err := manager.Accounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var view accounts.AccountView
	for _, candidate := range views {
		if candidate.ID == account.ID {
			view = candidate
		}
	}
	if view.UpstreamDownUntil == "" || view.GatewayDownUntil == "" {
		t.Fatalf("view split clocks missing: %+v", view)
	}
	if view.ModelCooldownSources["glm-5.2"] != accounts.CooldownSourceUpstream ||
		view.ModelCooldownSources["glm-5.3"] != accounts.CooldownSourceGateway {
		t.Fatalf("model cooldown sources = %+v", view.ModelCooldownSources)
	}

	// Quota recovery must clear only the upstream quota clock while the gateway
	// clock (and its kind) stays active.
	pool.ClearAccountQuotaCooldown(account.ID)
	item, _ := pool.ByID(account.ID)
	if !item.UpstreamDownUntil.IsZero() || item.UpstreamKind != "" {
		t.Fatalf("upstream quota clock not cleared: %+v", item)
	}
	if item.GatewayDownUntil.IsZero() || item.GatewayKind != accounts.KindNotReady {
		t.Fatalf("gateway clock damaged by quota recovery: %+v", item)
	}
	manager.Flush()
	if err := manager.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// A fresh process restores the surviving gateway clock and model clocks.
	restarted := accountruntime.NewManager(accountruntime.ManagerConfig{DataDir: t.TempDir()}, store, &fakeStarter{})
	if err := restarted.Start(ctx); err != nil {
		t.Fatalf("restart: %v", err)
	}
	defer restarted.Close()
	restored, ok := restarted.Pool().ByID(account.ID)
	if !ok {
		t.Fatal("account missing from restarted pool")
	}
	if !restored.UpstreamDownUntil.IsZero() || restored.UpstreamKind != "" {
		t.Fatalf("cleared upstream clock came back: %+v", restored)
	}
	if restored.GatewayDownUntil.IsZero() || restored.GatewayKind != accounts.KindNotReady {
		t.Fatalf("gateway clock/kind not restored: %+v", restored)
	}
	if restored.ModelUpstreamDownUntil["glm-5.2"].IsZero() || restored.ModelGatewayDownUntil["glm-5.3"].IsZero() {
		t.Fatalf("model split clocks not restored: up=%v gw=%v", restored.ModelUpstreamDownUntil, restored.ModelGatewayDownUntil)
	}
	if restored.AccountUpstreamQuotaCooling(time.Now()) {
		t.Fatal("restored account must not be treated as upstream quota cooling")
	}
}
