package control

import (
	"context"
	"fmt"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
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
	got, err := svc.Resolve(context.Background(), "my-model", []string{"qoder", "workbuddy"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(got.Members) != 2 || got.Members[0].Provider != "qoder" || got.Members[1].Provider != "workbuddy" {
		t.Fatalf("unexpected members: %+v", got.Members)
	}
}

func TestAggregationResolveHonorsRegionScopedGrants(t *testing.T) {
	store := &aggTestStore{agg: accounts.Aggregation{
		ID: "pool", Name: "Pool", Enabled: true,
		Strategy: accounts.AggregationPriority, AllowFallbacks: true, MaxAttempts: 3,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Region: "global", Model: "m", Priority: 0},
			{Provider: "workbuddy", Region: "cn", Model: "m", Priority: 1},
			{Provider: "qoder", Region: "cn", Model: "m", Priority: 2},
			{Provider: "workbuddy", Model: "regional-model", Priority: 3},
		},
	}}
	svc := NewAggregations(store)
	got, err := svc.Resolve(context.Background(), "pool", []string{"workbuddy:cn"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(got.Members) != 2 || got.Members[0].Provider != "workbuddy" || got.Members[0].Region != "cn" ||
		got.Members[1].Provider != "workbuddy" || got.Members[1].Region != "" || got.Members[1].Model != "regional-model" {
		t.Fatalf("region-scoped grant must keep the CN and unpinned members, got %+v", got.Members)
	}
}

func TestAggregationResolveAggregationOnlyGrantKeepsLogicalMembers(t *testing.T) {
	store := &aggTestStore{agg: accounts.Aggregation{
		ID: "pool", Name: "Pool", Enabled: true,
		Strategy: accounts.AggregationPriority, AllowFallbacks: true, MaxAttempts: 3,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Region: "global", Model: "logical", Priority: 0},
			{Provider: "trae", Region: "cn", Model: "logical", Priority: 1},
		},
	}}
	got, err := NewAggregations(store).Resolve(context.Background(), "pool", []string{accounts.AggregationProvider})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(got.Members) != 2 {
		t.Fatalf("aggregation-only grant lost logical members: %+v", got.Members)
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
	items     []accounts.Aggregation // optional multi-row list; when set, List returns it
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
	if s.items != nil {
		return s.items, nil
	}
	return []accounts.Aggregation{s.agg}, nil
}
func (s *aggTestStore) DeleteAggregation(_ context.Context, _ string) error { return nil }

func TestAggregationResolveAcceptsDisplayNameAlias(t *testing.T) {
	store := &aggTestStore{items: []accounts.Aggregation{
		{
			ID: "deepseek-v4-1-flash", Name: "deepseek-v4.1-flash", Enabled: true,
			Strategy: accounts.AggregationPriority,
			Members:  []accounts.AggregationMember{{Provider: "workbuddy", Model: "deepseek-v4.1-flash", Priority: 0}},
		},
	}}
	svc := NewAggregations(store)
	// A client that sends the console display name (dot) instead of the
	// logical id (hyphen) must still enter the ordered group, not fall through
	// to the unconstrained cross-provider pool.
	got, err := svc.Resolve(context.Background(), "deepseek-v4.1-flash", nil)
	if err != nil {
		t.Fatalf("display-name alias should resolve: %v", err)
	}
	if got.ID != "deepseek-v4-1-flash" {
		t.Fatalf("resolved id=%q, want deepseek-v4-1-flash", got.ID)
	}
	if len(got.Members) != 1 || got.Members[0].Provider != "workbuddy" {
		t.Fatalf("alias resolved wrong members: %+v", got.Members)
	}
	// The logical id advertised by /v1/models still resolves directly.
	if _, err := svc.Resolve(context.Background(), "deepseek-v4-1-flash", nil); err != nil {
		t.Fatalf("logical id should still resolve: %v", err)
	}
}

func TestAggregationResolveDisplayNameAliasRejectsAmbiguousDisabledAndUnknown(t *testing.T) {
	// Duplicate enabled display names are ambiguous: never silently pick one.
	ambiguous := &aggTestStore{items: []accounts.Aggregation{
		{ID: "a", Name: "same-name", Enabled: true, Members: []accounts.AggregationMember{{Provider: "qoder", Model: "m1"}}},
		{ID: "b", Name: "same-name", Enabled: true, Members: []accounts.AggregationMember{{Provider: "qoder", Model: "m2"}}},
	}}
	if _, err := NewAggregations(ambiguous).Resolve(context.Background(), "same-name", nil); err != ErrAggregationNotFound {
		t.Fatalf("ambiguous display name should be not-found, got %v", err)
	}

	// A disabled name match must not resolve; an unknown name stays not-found
	// so the ordinary bare-model route (cross-provider pool) is preserved.
	disabled := &aggTestStore{items: []accounts.Aggregation{
		{ID: "c", Name: "off-name", Enabled: false, Members: []accounts.AggregationMember{{Provider: "qoder", Model: "m1"}}},
	}}
	svc := NewAggregations(disabled)
	if _, err := svc.Resolve(context.Background(), "off-name", nil); err != ErrAggregationNotFound {
		t.Fatalf("disabled display name should be not-found, got %v", err)
	}
	if _, err := svc.Resolve(context.Background(), "totally-unknown", nil); err != ErrAggregationNotFound {
		t.Fatalf("unknown model should be not-found, got %v", err)
	}

	// An exact id that is disabled wins over a same-named enabled alias: do
	// not silently reroute an explicit id to a different group.
	idDisabled := &aggTestStore{items: []accounts.Aggregation{
		{ID: "x", Name: "x-id", Enabled: false, Members: []accounts.AggregationMember{{Provider: "qoder", Model: "m1"}}},
		{ID: "y", Name: "x", Enabled: true, Members: []accounts.AggregationMember{{Provider: "qoder", Model: "m2"}}},
	}}
	if _, err := NewAggregations(idDisabled).Resolve(context.Background(), "x", nil); err != ErrAggregationNotFound {
		t.Fatalf("disabled exact id must not fall back to a same-named alias, got %v", err)
	}
}
