package control

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestAggregationResolveFiltersByProviderAndOrders(t *testing.T) {
	store := &aggTestStore{agg: accounts.Aggregation{
		ID: "my-model", Name: "My Model", Enabled: true,
		Strategy: accounts.AggregationPriority, AllowFallbacks: true, MaxAttempts: 3,
		Members: []accounts.AggregationMember{
			{Provider: "trae", Model: "m3", Priority: 2},
			{Provider: "qoder", Model: "m1", Priority: 0},
			{Provider: "workbuddy", Model: "m2", Priority: 1},
		},
	}}
	svc := NewAggregations(store)
	// Allow only qoder and workbuddy; trae member must be filtered out.
	got, err := svc.Resolve(context.Background(), "my-model", map[string]bool{"qoder": true, "workbuddy": true})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(got.Members) != 2 || got.Members[0].Provider != "qoder" || got.Members[1].Provider != "workbuddy" {
		t.Fatalf("unexpected members: %+v", got.Members)
	}
}

func TestAggregationResolveKeepsDocumentWithoutStoredMembers(t *testing.T) {
	store := &aggTestStore{agg: accounts.Aggregation{
		ID: "my-model", Enabled: true, Document: `{"version":1,"steps":[{"id":"m","kind":"member","provider":"qoder","model":"m1"}]}`,
	}}
	svc := NewAggregations(store)
	got, err := svc.Resolve(context.Background(), "my-model", nil)
	if err != nil {
		t.Fatalf("document aggregation without persisted members should still resolve: %v", err)
	}
	if got.Document == "" || len(got.Members) != 0 {
		t.Fatalf("resolved aggregation lost its document or invented members: %+v", got)
	}
}

func TestAggregationResolveRejectsDisabledAndUnknown(t *testing.T) {
	store := &aggTestStore{agg: accounts.Aggregation{
		ID: "my-model", Enabled: false,
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "m1"}},
	}}
	svc := NewAggregations(store)
	if _, err := svc.Resolve(context.Background(), "my-model", nil); err != ErrAggregationNotFound {
		t.Fatalf("disabled aggregation should be not-found, got %v", err)
	}
	if _, err := svc.Resolve(context.Background(), "nope", nil); err != ErrAggregationNotFound {
		t.Fatalf("unknown aggregation should be not-found, got %v", err)
	}
}

func TestAggregationResolveRetainsEnabledModelAfterFilteringAllMembers(t *testing.T) {
	store := &aggTestStore{agg: accounts.Aggregation{
		ID: "shared", Enabled: true,
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "upstream"}},
	}}
	svc := NewAggregations(store)
	got, err := svc.Resolve(context.Background(), "shared", map[string]bool{"workbuddy": true})
	if err != nil || got.ID != "shared" || !got.Enabled || len(got.Members) != 0 {
		t.Fatalf("resolved aggregation=%+v err=%v, want known enabled model with no members", got, err)
	}
	got, err = svc.Resolve(context.Background(), "shared", nil)
	if err != nil || len(got.Members) != 1 {
		t.Fatalf("filtered lookup mutated the snapshot: %+v err=%v", got, err)
	}
}

func TestAggregationPrepareDoesNotDispatchSameNameOrdinaryModelOnFailure(t *testing.T) {
	const model = "shared"
	for _, tc := range []struct {
		name         string
		agg          accounts.Aggregation
		requestModel string
		listErr      error
		wantCode     string
		wantStatus   int
	}{
		{name: "unknown allows ordinary model"},
		{name: "disabled allows ordinary model", agg: accounts.Aggregation{ID: model}},
		{
			name: "unauthorized members",
			agg: accounts.Aggregation{ID: model, Enabled: true, Members: []accounts.AggregationMember{
				{Provider: "qoder", Model: "upstream"},
			}},
			wantCode: "model_not_available", wantStatus: http.StatusBadRequest,
		},
		{
			name: "stored aggregation ID is matched canonically", requestModel: " ShArEd ",
			agg:      accounts.Aggregation{ID: model, Enabled: true},
			wantCode: "model_not_available", wantStatus: http.StatusBadRequest,
		},
		{
			name:     "invalid pipeline",
			agg:      accounts.Aggregation{ID: model, Enabled: true, Document: `{"version":1,`},
			wantCode: "aggregation_unavailable", wantStatus: http.StatusServiceUnavailable,
		},
		{
			name: "pipeline without reachable members",
			agg: accounts.Aggregation{
				ID: model, Enabled: true,
				Document: `{"version":1,"steps":[{"id":"member","kind":"member","provider":"qoder","model":"upstream"}]}`,
			},
			wantCode: "aggregation_unavailable", wantStatus: http.StatusServiceUnavailable,
		},
		{
			name:     "backend cannot resolve name",
			listErr:  errors.New("aggregation snapshot failed"),
			wantCode: "aggregation_unavailable", wantStatus: http.StatusServiceUnavailable,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := executor.NewPool(nil, nil)
			pool.Upsert(executor.Item{ID: "ordinary", Provider: "workbuddy", Runtime: "in_process", Models: []string{model}})
			chat := &aggregationOrdinaryChat{}
			ex := executor.NewChatExecutor(pool, "")
			ex.Providers = providers.NewRegistry()
			ex.Providers.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
			requestModel := tc.requestModel
			if requestModel == "" {
				requestModel = model
			}
			prepared, err := ex.Prepare(executor.PrepareInput{
				Request:           translate.ChatRequest{Model: requestModel},
				Identity:          auth.Identity{AllowedProviders: []string{"workbuddy"}},
				CrossProviderPool: true,
				Aggregations:      NewAggregations(&aggTestStore{agg: tc.agg, listErr: tc.listErr}),
			})
			if err == nil {
				_, err = ex.ChatNonStreamPrepared(prepared.Context, prepared.Request, prepared.Route)
			}
			if tc.wantCode == "" {
				if err != nil || chat.calls != 1 {
					t.Fatalf("ordinary route calls=%d err=%v, want one successful dispatch", chat.calls, err)
				}
				return
			}
			var prepareError *executor.PrepareError
			if !errors.As(err, &prepareError) || prepareError.Code != tc.wantCode || prepareError.Status != tc.wantStatus || chat.calls != 0 {
				t.Fatalf("ordinary route calls=%d err=%#v; want no dispatch and %s / %d", chat.calls, err, tc.wantCode, tc.wantStatus)
			}
		})
	}
}

type aggregationOrdinaryChat struct {
	calls int
	model string
}

func (f *aggregationOrdinaryChat) ChatNonStream(_ context.Context, _ string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	f.calls++
	f.model = req.Model
	return providers.ChatOutcome{Content: "ordinary"}, nil
}

func (f *aggregationOrdinaryChat) ChatStream(context.Context, string, translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	return nil, providers.ResolvedChat{}, errors.New("unexpected streaming dispatch")
}

func TestAggregationResolveUsesCacheAndInvalidatesOnWrite(t *testing.T) {
	store := &aggTestStore{agg: accounts.Aggregation{
		ID: "my-model", Enabled: true, Strategy: accounts.AggregationRoundRobin,
		MaxAttempts: 3, AllowFallbacks: true,
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "m1"}},
	}}
	svc := NewAggregations(store)
	for i := 0; i < 5; i++ {
		if _, err := svc.Resolve(context.Background(), "my-model", nil); err != nil {
			t.Fatalf("resolve %d: %v", i, err)
		}
	}
	if store.listCalls != 1 {
		t.Fatalf("cache missed: ListAggregations called %d times, want 1", store.listCalls)
	}
	name := "renamed"
	if _, err := svc.Update(context.Background(), "my-model", accounts.UpdateAggregation{Name: &name}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if _, err := svc.Resolve(context.Background(), "my-model", nil); err != nil {
		t.Fatalf("resolve after write: %v", err)
	}
	if store.listCalls != 2 {
		t.Fatalf("cache not invalidated: ListAggregations called %d times, want 2", store.listCalls)
	}
}

func TestAggregationResolveWithCatalogKeepsOneVersion(t *testing.T) {
	ctx := context.Background()
	const doc = `{"steps":[{"id":"nested","kind":"group","aggregation_id":"team/child"}]}`
	old := accounts.Aggregation{ID: "team/root", Enabled: true, Document: doc, Members: []accounts.AggregationMember{{Provider: "qoder", Model: "old"}}}
	child := accounts.Aggregation{ID: "team/child", Enabled: true, Members: old.Members}
	store := &aggTestStore{agg: child, extra: []accounts.Aggregation{old, {ID: "disabled"}}}
	svc := NewAggregations(store)
	root, catalog, err := svc.ResolveWithCatalog(ctx, " TEAM/ROOT ", nil)
	if err != nil || root.ID != old.ID || len(root.Members) != 1 || catalog[child.ID].ID != child.ID || store.listCalls != 1 {
		t.Fatalf("root=%+v catalog=%+v err=%v List calls=%d", root, catalog, err, store.listCalls)
	}
	if filtered, dir, err := svc.ResolveWithCatalog(ctx, old.ID, map[string]bool{"workbuddy": true}); err != nil || len(filtered.Members) != 0 || dir[child.ID].ID != child.ID || store.listCalls != 1 {
		t.Fatalf("known root after filtering=%+v catalog=%+v err=%v List calls=%d", filtered, dir, err, store.listCalls)
	}
	for _, id := range []string{"disabled", "unknown"} {
		if _, dir, err := svc.ResolveWithCatalog(ctx, id, nil); !errors.Is(err, ErrAggregationNotFound) || dir != nil {
			t.Errorf("ResolveWithCatalog(%q) directory=%+v err=%v, want not found", id, dir, err)
		}
	}
	if flat, dir, err := svc.ResolveWithCatalog(ctx, child.ID, nil); err != nil || flat.ID != child.ID || dir != nil {
		t.Fatalf("flat root=%+v catalog=%+v err=%v", flat, dir, err)
	}
	// Disable the child after lookup and before compiling. The in-flight
	// request keeps its original root/catalog; new requests see the update.
	disable := false
	if _, err := svc.Update(ctx, child.ID, accounts.UpdateAggregation{Enabled: &disable}); err != nil {
		t.Fatal(err)
	}
	newRoot, newCatalog, err := svc.ResolveWithCatalog(ctx, old.ID, nil)
	if err != nil || newCatalog[child.ID].Enabled || store.listCalls != 2 {
		t.Fatalf("new catalog=%+v err=%v List calls=%d", newCatalog, err, store.listCalls)
	}
	if _, _, _, err := accounts.CompilePipeline(newRoot, newCatalog, "", nil, nil); err == nil {
		t.Fatal("new request compiled a disabled child")
	}
	got, _, _, err := accounts.CompilePipeline(root, catalog, "", nil, nil)
	if err != nil || len(got.Members) != 1 || got.Members[0].Model != "old" {
		t.Fatalf("in-flight request lost its snapshot: %+v, %v", got, err)
	}
}

func TestAggregationCreateRejectsConflictsWithoutLockingOutOldData(t *testing.T) {
	ctx := context.Background()
	const oldDoc = `{"steps":[{"kind":"branch","paths":[{"fallback":true,"steps":[{"kind":"member","provider":"qoder","model":"a"}]}],"fallback":[{"kind":"member","provider":"qoder","model":"b"}]}]}`
	store := &aggTestStore{agg: accounts.Aggregation{ID: "qoder-cn/legacy", Enabled: true, Document: oldDoc}}
	svc := NewAggregations(store)
	for _, input := range []accounts.CreateAggregation{
		{ID: "qoder-cn/forbidden", Members: []accounts.AggregationMember{{Provider: "qoder", Model: "a"}}},
		{ID: "new-model", Document: oldDoc},
	} {
		_, err := svc.Create(ctx, input)
		var op *OperationError
		if !errors.As(err, &op) || op.Code != "invalid_request" || store.inserts != 0 {
			t.Fatalf("Create(%q) err=%v Inserts=%d", input.ID, err, store.inserts)
		}
	}
	name := "Manage legacy record"
	if got, err := svc.Update(ctx, store.agg.ID, accounts.UpdateAggregation{Name: &name}); err != nil || got.Name != name || got.Document != oldDoc {
		t.Fatalf("old record not manageable: %+v, %v", got, err)
	}
	doc := `{"steps":[{"kind":"member","provider":"qoder","model":"qoder-cn/a"}]}`
	got, err := svc.Update(ctx, store.agg.ID, accounts.UpdateAggregation{Document: &doc})
	if err != nil || len(got.Members) != 1 || got.Members[0].Region != "cn" || got.Members[0].Model != "a" {
		t.Fatalf("corrected document not saved: %+v, %v", got, err)
	}
}

func TestAggregationNestedAliasDispatchesOnlyWithinMemberRegionAndKeyGrant(t *testing.T) {
	ctx := context.Background()
	const childID = "team/child"
	const rootID = "team/root"
	store := &aggTestStore{}
	svc := NewAggregations(store)
	child, err := svc.Create(ctx, accounts.CreateAggregation{
		ID: childID, Enabled: true,
		Document: `{"steps":[{"kind":"member","provider":"workbuddy","model":"workbuddy-cn/fast"}]}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	store.agg = child
	root, err := svc.Create(ctx, accounts.CreateAggregation{
		ID: rootID, Enabled: true, Strategy: accounts.AggregationPriority,
		Document: `{"steps":[{"id":"nested","kind":"group","aggregation_id":" TEAM/CHILD "}]}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	store.extra = []accounts.Aggregation{root}
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{
		ID: "first-global", Provider: "workbuddy", Region: "global", Runtime: "in_process",
		Models: []string{"upstream-global"}, ModelAliases: map[string]string{"fast": "upstream-global"},
	})
	pool.Upsert(executor.Item{
		ID: "second-cn", Provider: "workbuddy", Region: "cn", Runtime: "in_process",
		Models: []string{"upstream-cn"}, ModelAliases: map[string]string{"fast": "upstream-cn"},
	})
	chat := &aggregationOrdinaryChat{}
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = providers.NewRegistry()
	ex.Providers.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
	for _, tc := range []struct {
		grant   string
		allowed bool
	}{{"workbuddy", true}, {"workbuddy:cn", true}, {"workbuddy:global", false}} {
		t.Run(tc.grant, func(t *testing.T) {
			chat.calls, chat.model = 0, ""
			prepared, err := ex.Prepare(executor.PrepareInput{
				Context: ctx, Request: translate.ChatRequest{Model: rootID},
				Identity: auth.Identity{AllowedProviders: []string{tc.grant}}, CrossProviderPool: true, Aggregations: svc,
			})
			if err != nil {
				t.Fatal(err)
			}
			got, err := ex.ChatNonStreamPrepared(prepared.Context, prepared.Request, prepared.Route)
			if !tc.allowed {
				if err == nil || chat.calls != 0 {
					t.Fatalf("conflicting grant dispatched: calls=%d, err=%v", chat.calls, err)
				}
				return
			}
			if err != nil || chat.calls != 1 || got.AccountID != "second-cn" || chat.model != "upstream-cn" {
				t.Fatalf("nested alias: account=%q, upstream=%q, calls=%d, err=%v", got.AccountID, chat.model, chat.calls, err)
			}
		})
	}
}

func TestAggregationCreateRejectsProviderDisabledModel(t *testing.T) {
	store := &aggTestStore{}
	validator := aggregationMemberRejector{model: "disabled-model"}
	svc := NewAggregations(store, validator)
	_, err := svc.Create(context.Background(), accounts.CreateAggregation{
		ID: "logical", Name: "Logical", Strategy: accounts.AggregationPriority,
		Members: []accounts.AggregationMember{{Provider: "qoder", Region: "cn", Model: "disabled-model"}},
	})
	if err == nil {
		t.Fatal("expected provider-disabled model to be rejected")
	}
	if store.inserts != 0 {
		t.Fatalf("rejected aggregation still inserted %d times", store.inserts)
	}
}

func TestAggregationUpdateRejectsProviderDisabledMember(t *testing.T) {
	store := &aggTestStore{agg: accounts.Aggregation{
		ID: "logical", Name: "Logical", Enabled: true, Strategy: accounts.AggregationPriority,
		AllowFallbacks: true, MaxAttempts: 3,
		Members: []accounts.AggregationMember{{Provider: "qoder", Region: "cn", Model: "enabled-model"}},
	}}
	svc := NewAggregations(store, aggregationMemberRejector{model: "disabled-model"})
	members := []accounts.AggregationMember{{Provider: "qoder", Region: "cn", Model: "disabled-model"}}
	_, err := svc.Update(context.Background(), "logical", accounts.UpdateAggregation{Members: &members})
	if err == nil {
		t.Fatal("expected provider-disabled member update to be rejected")
	}
	if store.saves != 0 {
		t.Fatalf("rejected aggregation still saved %d times", store.saves)
	}
}

type aggregationMemberRejector struct {
	model string
}

func (r aggregationMemberRejector) ValidateAggregationMembers(_ context.Context, members []accounts.AggregationMember) error {
	for _, member := range members {
		if member.Model == r.model {
			return fmt.Errorf("model %q is not enabled in provider settings", member.Model)
		}
	}
	return nil
}

// aggTestStore implements only the narrow AggregationStore surface.
type aggTestStore struct {
	agg       accounts.Aggregation
	extra     []accounts.Aggregation
	listErr   error
	listCalls int
	inserts   int
	saves     int
}

func (s *aggTestStore) GetAggregation(_ context.Context, id string) (accounts.Aggregation, error) {
	if id != s.agg.ID {
		return accounts.Aggregation{}, accounts.ErrAggregationNotFound
	}
	return s.agg, nil
}
func (s *aggTestStore) InsertAggregation(_ context.Context, agg accounts.Aggregation) (accounts.Aggregation, error) {
	s.inserts++
	return agg, nil
}
func (s *aggTestStore) SaveAggregation(_ context.Context, agg accounts.Aggregation) (accounts.Aggregation, error) {
	s.saves++
	s.agg = agg
	return agg, nil
}
func (s *aggTestStore) ListAggregations(_ context.Context) ([]accounts.Aggregation, error) {
	s.listCalls++
	return append([]accounts.Aggregation{s.agg}, s.extra...), s.listErr
}
func (s *aggTestStore) DeleteAggregation(_ context.Context, _ string) error { return nil }
