package executor

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/providers"
	qoder "github.com/caigee-cmd/cli2api/internal/providers/qoder"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type stubContexts struct {
	value int
	ok    bool
	err   error
	got   string
}

func (s *stubContexts) GetModelContext(_ context.Context, modelID string) (int, bool, error) {
	s.got = modelID
	return s.value, s.ok, s.err
}

type stubCatalogs struct {
	calls int
}

func (s *stubCatalogs) EnsureModelCatalogs(context.Context, bool) {
	s.calls++
}

type stubLogs struct {
	entries []accounts.RequestLog
}

func (s *stubLogs) Start(entry accounts.RequestLog) {
	s.entries = append(s.entries, entry)
}

func TestPrepareRejectsBareModelWhenPoolDisabled(t *testing.T) {
	ex := NewChatExecutor(NewPool(nil, nil), "")
	_, err := ex.Prepare(PrepareInput{
		Request: translate.ChatRequest{Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
	})
	var prepared *PrepareError
	if err == nil || !asPrepareError(err, &prepared) || prepared.Code != "provider_prefix_required" || prepared.Status != 400 {
		t.Fatalf("err=%v", err)
	}
}

func TestPrepareStripsPrefixAndChecksGrants(t *testing.T) {
	ex := NewChatExecutor(NewPool(nil, nil), "")
	got, err := ex.Prepare(PrepareInput{
		Request: translate.ChatRequest{Model: "workbuddy/glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity: auth.KeyIdentity(accounts.APIKey{
			ID: "key_1", Name: "ci", Providers: []string{"qoder", "workbuddy"}, Enabled: true,
		}),
		PreferAccount: "account-a",
		NewRequestID:  func() string { return "req_fixed" },
		Now:           time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ProviderFilter != "workbuddy" || got.Prefer != "account-a" || got.Request.Model != "glm-5.2" || got.PublicModel != "workbuddy/glm-5.2" {
		t.Fatalf("%+v", got)
	}
	if got.Route.RouteModel != "glm-5.2" || got.Route.PublicModel != "workbuddy/glm-5.2" {
		t.Fatalf("prepare split the names incorrectly: %+v", got.Route)
	}
	if got.RequestID != "req_fixed" {
		t.Fatalf("request id=%s", got.RequestID)
	}
}

func TestPrepareAggregationKeyAliasesAndLogicalModels(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{
		ID: "q1", Provider: "qoder", Models: []string{"kimi-k2.6"},
		ModelAliases: map[string]string{"kimi-k3": "kimi-k2.6"},
	})
	ex := NewChatExecutor(pool, "")
	identity := auth.KeyIdentity(accounts.APIKey{
		ID: "key_agg", Name: "agg", Providers: []string{"qoder"}, Enabled: true, ModelAggregation: true,
	})
	request := translate.ChatRequest{Model: "kimi-k3", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}}
	got, err := ex.Prepare(PrepareInput{
		Request: request, Identity: identity, ModelAggregation: true,
		NewRequestID: func() string { return "req_agg" },
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Request.Model != "kimi-k3" || got.PublicModel != "kimi-k3" || got.ProviderFilter != "" {
		t.Fatalf("aggregation prepare=%+v", got)
	}

	for _, model := range []string{"glm-5.2", "qoder/kimi-k3"} {
		_, err := ex.Prepare(PrepareInput{
			Request:          translate.ChatRequest{Model: model, Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
			Identity:         identity,
			ModelAggregation: true,
		})
		var prepared *PrepareError
		if err == nil || !asPrepareError(err, &prepared) || prepared.Code != "model_not_aggregated" {
			t.Fatalf("model=%s err=%v", model, err)
		}
	}

	// An alias defined only on an ungranted provider is not reachable.
	identity.AllowedProviders = []string{"workbuddy"}
	if _, err := ex.Prepare(PrepareInput{
		Request:          translate.ChatRequest{Model: "kimi-k3", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity:         identity,
		ModelAggregation: true,
	}); err == nil {
		t.Fatal("ungranted provider alias was accepted")
	}
}

func TestPrepareAggregationKeyAcceptsLogicalModel(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Models: []string{"kimi-k2.6"}})
	ex := NewChatExecutor(pool, "")
	identity := auth.KeyIdentity(accounts.APIKey{
		ID: "key_agg", Name: "agg", Providers: []string{"qoder"}, Enabled: true, ModelAggregation: true,
	})
	resolver := stubAggregationResolver{agg: accounts.Aggregation{
		ID: "glm-5.2", Enabled: true,
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "kimi-k2.6"}},
	}}
	got, err := ex.Prepare(PrepareInput{
		Request:          translate.ChatRequest{Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity:         identity,
		ModelAggregation: true,
		Aggregations:     resolver,
	})
	if err != nil {
		t.Fatalf("logical model on aggregation key: %v", err)
	}
	plan := got.Route.AggregatePlan
	if plan == nil || plan.ID != "glm-5.2" || len(plan.Members) != 1 {
		t.Fatalf("plan=%+v", plan)
	}

	// A logical model whose members are all outside the key's grants stays
	// unreachable.
	identity.AllowedProviders = []string{"workbuddy"}
	if _, err := ex.Prepare(PrepareInput{
		Request:          translate.ChatRequest{Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity:         identity,
		ModelAggregation: true,
		Aggregations:     resolver,
	}); err == nil {
		t.Fatal("logical model outside provider grants was accepted")
	}
}

type stubAggregationResolver struct {
	agg        accounts.Aggregation
	onResolve  func()
	catalog    map[string]accounts.Aggregation
	catalogErr error
}

func (s stubAggregationResolver) Resolve(_ context.Context, id string, allowed map[string]bool) (accounts.Aggregation, error) {
	if s.onResolve != nil {
		s.onResolve()
	}
	if id != s.agg.ID {
		return accounts.Aggregation{}, accounts.ErrAggregationNotFound
	}
	out := s.agg
	out.Members = nil
	for _, member := range s.agg.Members {
		if allowed == nil || allowed[member.Provider] {
			out.Members = append(out.Members, member)
		}
	}
	return out, nil
}

func (s stubAggregationResolver) Catalog(context.Context) (map[string]accounts.Aggregation, error) {
	return s.catalog, s.catalogErr
}

func TestPrepareDeniesUngrantedProvider(t *testing.T) {
	ex := NewChatExecutor(NewPool(nil, nil), "")
	_, err := ex.Prepare(PrepareInput{
		Request: translate.ChatRequest{Model: "workbuddy/glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity: auth.KeyIdentity(accounts.APIKey{
			ID: "key_1", Name: "ci", Providers: []string{"qoder"}, Enabled: true,
		}),
	})
	var prepared *PrepareError
	if err == nil || !asPrepareError(err, &prepared) || prepared.Code != "provider_not_allowed" || prepared.Status != 403 {
		t.Fatalf("err=%v", err)
	}
}

func TestPrepareChecksPureErrorsBeforeAdmission(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input PrepareInput
		code  string
	}{
		{
			name:  "missing provider prefix",
			input: PrepareInput{Request: translate.ChatRequest{Model: "glm-5.2"}},
			code:  "provider_prefix_required",
		},
		{
			name: "explicit provider out of grant",
			input: PrepareInput{
				Request:  translate.ChatRequest{Model: "qoder-cn/glm-5.2"},
				Identity: auth.Identity{AllowedProviders: []string{"workbuddy"}},
			},
			code: "provider_not_allowed",
		},
		{
			name: "aggregation key with a reserved provider prefix",
			input: PrepareInput{
				Request:          translate.ChatRequest{Model: "qoder-cn/model"},
				ModelAggregation: true,
			},
			code: "model_not_aggregated",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.input.BeforeSideEffects = func() error {
				t.Fatal("pure rejection must not acquire a key slot")
				return nil
			}
			tc.input.Aggregations = stubAggregationResolver{onResolve: func() {
				t.Fatal("pure rejection must not access the aggregation resolver")
			}}
			_, err := (ChatExecutor{}).Prepare(tc.input)
			var prepared *PrepareError
			if !asPrepareError(err, &prepared) || prepared.Code != tc.code {
				t.Fatalf("err=%v, want %s", err, tc.code)
			}
		})
	}
}

func TestPrepareStopsBeforeSideEffectsWhenAdmissionFails(t *testing.T) {
	rejected := &PrepareError{Status: 429, Code: "at_capacity"}
	catalogs := &stubCatalogs{}
	contexts := &stubContexts{}
	logs := &stubLogs{}
	calls := 0
	_, err := (ChatExecutor{}).Prepare(PrepareInput{
		Request:           translate.ChatRequest{Model: "logical"},
		CrossProviderPool: true,
		Aggregations: stubAggregationResolver{onResolve: func() {
			t.Fatal("denied request reached the resolver")
		}},
		Catalogs:      catalogs,
		ModelContexts: contexts,
		Logs:          logs,
		NewRequestID: func() string {
			t.Fatal("denied request generated a log ID")
			return ""
		},
		BeforeSideEffects: func() error { calls++; return rejected },
	})
	if err != rejected || calls != 1 {
		t.Fatalf("err=%v calls=%d, want unchanged admission error and one call", err, calls)
	}
	if contexts.got != "" || catalogs.calls != 0 || len(logs.entries) != 0 {
		t.Fatalf("denied request ran side effects: model=%q catalog=%d logs=%d", contexts.got, catalogs.calls, len(logs.entries))
	}
}

func TestPrepareClassifierUsesOwnRouteAfterAdmission(t *testing.T) {
	for _, tc := range []struct {
		name       string
		region     string
		wantCalls  int
		wantMember string
	}{
		{name: "classify with granted account", wantCalls: 1, wantMember: "planner"},
		{name: "different explicitly requested region is forbidden", region: "global", wantMember: "fallback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := NewPool(nil, nil)
			for _, region := range []string{"global", "cn"} {
				pool.Upsert(Item{ID: region, Provider: "qoder", Region: region, Runtime: "in_process", Models: []string{"glm-5.2", "wrong"}})
			}
			ex := NewChatExecutor(pool, "")
			fake := &recordingIntentChat{}
			ex.Providers = providers.NewRegistry()
			ex.Providers.Register(providers.Adapter{ID: "qoder", Chat: fake})
			ex.SessionAffinity.Bind("stale-session", "global")
			ctx := WithSessionKey(context.Background(), "stale-session")
			ctx = WithConversation(ctx, "stale-conversation")
			ctx = WithRequestID(ctx, "stale-request")
			ctx = WithRegionFilter(ctx, "global")
			ctx = WithAllowedProviders(ctx, []string{"workbuddy"})
			ctx = WithAggregatePlan(ctx, NewAggregatePlan(accounts.Aggregation{
				ID: "stale-plan", Members: []accounts.AggregationMember{{Provider: "qoder", Model: "wrong"}},
			}))
			admitted := 0
			agg := accounts.Aggregation{ID: "logical", Document: `{"version":1,"steps":[
				{"id":"branch","kind":"branch","classifier":{"provider":"qoder","region":"` + tc.region + `","model":"glm-5.2"},"paths":[
					{"id":"plan","label":"Plan","intent":"ok","steps":[{"id":"p","kind":"member","provider":"qoder","model":"planner"}]},
					{"id":"default","label":"Default","fallback":true,"steps":[{"id":"f","kind":"member","provider":"qoder","model":"fallback"}]}
				]}]}`,
			}
			got, err := ex.Prepare(PrepareInput{
				Context: ctx,
				Request: translate.ChatRequest{
					Model: "logical", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
				},
				Identity:          auth.Identity{AllowedProviders: []string{"qoder:cn"}},
				CrossProviderPool: true,
				BeforeSideEffects: func() error { admitted++; return nil },
				Aggregations: stubAggregationResolver{agg: agg, onResolve: func() {
					if admitted != 1 {
						t.Fatalf("resolver ran before exactly one admission: calls=%d", admitted)
					}
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if admitted != 1 || fake.calls != tc.wantCalls {
				t.Fatalf("admission calls=%d classifier calls=%d, want 1 and %d", admitted, fake.calls, tc.wantCalls)
			}
			if fake.calls > 0 && (fake.accountID != "cn" || fake.conversation != "" || fake.requestID != "") {
				t.Fatalf("classifier used account=%q conversation=%q requestID=%q, want cn with no parent metadata", fake.accountID, fake.conversation, fake.requestID)
			}
			if plan := got.Route.AggregatePlan; plan == nil || len(plan.Members) != 1 || plan.Members[0].Model != tc.wantMember {
				t.Fatalf("plan=%+v, want member %q", plan, tc.wantMember)
			}
			if stats := ex.SessionAffinity.Stats(); stats.Bindings != 1 || stats.Hits != 0 || stats.Misses != 0 || stats.Escapes != 0 {
				t.Fatalf("classifier touched affinity: %+v", stats)
			}
		})
	}
}

type recordingIntentChat struct {
	fakeInProcessChat
	accountID    string
	conversation string
	requestID    string
}

func (f *recordingIntentChat) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	f.accountID, f.conversation = accountID, providers.ConversationFromContext(ctx)
	f.requestID = RequestIDFromContext(ctx)
	return f.fakeInProcessChat.ChatNonStream(ctx, accountID, req)
}

func TestPrepareDoesNotFallBackOnAggregationCatalogError(t *testing.T) {
	for _, catalogErr := range []error{errors.New("backend detail"), accounts.ErrAggregationNotFound} {
		got, err := (ChatExecutor{}).Prepare(PrepareInput{
			Request:           translate.ChatRequest{Model: "same-name"},
			CrossProviderPool: true,
			Aggregations: stubAggregationResolver{
				agg:        accounts.Aggregation{ID: "same-name", Enabled: true, Document: `{"version":1,"steps":[{"id":"m","kind":"member","provider":"qoder","model":"real"}]}`},
				catalogErr: catalogErr,
			},
		})
		var prepareErr *PrepareError
		if !errors.As(err, &prepareErr) || prepareErr.Status != http.StatusServiceUnavailable || prepareErr.Code != "aggregation_unavailable" {
			t.Fatalf("catalog error %v: prepared=%+v err=%v", catalogErr, got, err)
		}
		if prepareErr.Message == catalogErr.Error() {
			t.Fatalf("prepare exposed catalog internals: %v", prepareErr)
		}
	}
}

func TestPrepareDispatchesOnlyClassifiersInSelectedPipelineBranch(t *testing.T) {
	root := accounts.Aggregation{ID: "logical", Enabled: true, Document: `{
		"version":1,"steps":[{"id":"root","kind":"branch","classifier":{"provider":"workbuddy","model":"root-classifier"},"paths":[
			{"id":"direct","label":"Direct","intent":"direct","steps":[{"id":"answer","kind":"member","provider":"workbuddy","model":"direct-answer"}]},
			{"id":"group","label":"Group","fallback":true,"steps":[{"id":"nested","kind":"group","aggregation_id":"nested"}]}
		]}]}`}
	nested := accounts.Aggregation{ID: "nested", Enabled: true, Document: `{
		"version":1,"steps":[{"id":"child","kind":"branch","classifier":{"provider":"workbuddy","model":"nested-classifier"},"paths":[
			{"id":"deep","label":"Deep","intent":"deep","steps":[{"id":"answer","kind":"member","provider":"workbuddy","model":"nested-answer"}]}
		]}]}`}
	for _, tc := range []struct {
		name      string
		rootLabel string
		want      []string
	}{
		{name: "unselected subtree makes no request", rootLabel: "direct", want: []string{"root-classifier", "direct-answer"}},
		{name: "selected subtree gets a label", rootLabel: "unknown", want: []string{"root-classifier", "nested-classifier", "nested-answer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &pipelineRecordingChat{replies: map[string]string{
				"root-classifier": tc.rootLabel, "nested-classifier": "deep", "nested-answer": "nested", "direct-answer": "direct",
			}}
			pool := NewPool(nil, nil)
			pool.Upsert(Item{ID: "workbuddy", Provider: "workbuddy", Region: "cn", Runtime: "in_process",
				Models: []string{"root-classifier", "nested-classifier", "direct-answer", "nested-answer"},
			})
			ex := NewChatExecutor(pool, "")
			ex.Providers = providers.NewRegistry()
			ex.Providers.Register(providers.Adapter{ID: "workbuddy", Chat: fake})
			prepared, err := ex.Prepare(PrepareInput{
				Request: translate.ChatRequest{
					Model: "logical", Messages: []translate.ChatMessage{{Role: "user", Content: "select a path"}},
				},
				Identity:          auth.Identity{AllowedProviders: []string{"workbuddy:cn"}},
				CrossProviderPool: true,
				Aggregations:      stubAggregationResolver{agg: root, catalog: map[string]accounts.Aggregation{"nested": nested}},
			})
			if err != nil || prepared.Route.AggregatePlan == nil {
				t.Fatalf("prepare route=%+v err=%v", prepared.Route, err)
			}
			result, err := ex.ChatNonStreamPrepared(prepared.Context, prepared.Request, prepared.Route)
			if err != nil || result.Model != tc.want[len(tc.want)-1] || !reflect.DeepEqual(fake.models, tc.want) {
				t.Fatalf("dispatch result=%+v err=%v calls=%v want=%v", result, err, fake.models, tc.want)
			}
		})
	}
}

type pipelineRecordingChat struct {
	fakeInProcessChat
	replies map[string]string
	models  []string
}

func (f *pipelineRecordingChat) ChatNonStream(_ context.Context, _ string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	f.models = append(f.models, req.Model)
	return providers.ChatOutcome{Model: req.Model, Content: f.replies[req.Model]}, nil
}

func TestClassifyIntentDoesNotOverrideInheritedHardRegion(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "qoder-cn", Provider: "qoder", Region: "cn", Runtime: "in_process", Models: []string{"glm-5.2"}})
	pool.Upsert(Item{ID: "qoder-global", Provider: "qoder", Region: "global", Runtime: "in_process", Models: []string{"glm-5.2"}})
	ex := NewChatExecutor(pool, "")
	fake := &recordingIntentChat{}
	ex.Providers = providers.NewRegistry()
	ex.Providers.Register(providers.Adapter{ID: "qoder", Chat: fake})
	ctx := WithRegionFilter(context.Background(), " CN ")
	conflict := accounts.ClassifierTarget{Provider: "qoder", Region: "gl", Model: "glm-5.2"}
	if labels := ex.ClassifyIntent(ctx, []accounts.ClassifierTarget{conflict}, "hello"); len(labels) != 0 || fake.calls != 0 {
		t.Fatalf("conflicting target dispatched: labels=%v calls=%d", labels, fake.calls)
	}
	for i, region := range []string{"cn", "", "auto"} {
		target := accounts.ClassifierTarget{Provider: "qoder", Region: region, Model: "glm-5.2"}
		if labels := ex.ClassifyIntent(ctx, []accounts.ClassifierTarget{target}, "hello"); labels[target.Key()] != "OK" || fake.calls != i+1 || fake.accountID != "qoder-cn" {
			t.Fatalf("target %+v: labels=%v calls=%d account=%q", target, labels, fake.calls, fake.accountID)
		}
	}
}

func TestPrepareQoderWindowGoesToMaxInputTokens(t *testing.T) {
	ex := NewChatExecutor(NewPool(nil, nil), "")
	contexts := &stubContexts{value: 500000, ok: true}
	catalogs := &stubCatalogs{}
	logs := &stubLogs{}
	got, err := ex.Prepare(PrepareInput{
		Request: translate.ChatRequest{
			Model: "qoder/glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
			ReasoningEffort: json.RawMessage(`"high"`),
		},
		ModelContexts: contexts,
		Catalogs:      catalogs,
		Logs:          logs,
		NewRequestID:  func() string { return "req_log" },
		Now:           time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if contexts.got != "glm-5.2" {
		t.Fatalf("context key=%s", contexts.got)
	}
	if len(got.Request.ContextLength) != 0 {
		t.Fatalf("qoder chat must not carry a parameters window override: %s", got.Request.ContextLength)
	}
	if string(got.Request.MaxInputTokens) != "500000" {
		t.Fatalf("window must go to MaxInputTokens: %s", got.Request.MaxInputTokens)
	}
	if catalogs.calls != 1 {
		t.Fatalf("catalog calls=%d", catalogs.calls)
	}
	if len(logs.entries) != 1 || logs.entries[0].ID != "req_log" || logs.entries[0].Status != accounts.RequestStatusStarted {
		t.Fatalf("logs=%+v", logs.entries)
	}
	if logs.entries[0].RequestedReasoning != "high" {
		t.Fatalf("requested reasoning=%q", logs.entries[0].RequestedReasoning)
	}
}

func TestPrepareNativeResponsesKeepsCompatSeedAndReasoning(t *testing.T) {
	ex := NewChatExecutor(NewPool(nil, nil), "")
	native, err := translate.ParseNativeResponses([]byte(`{"model":"codex/gpt-5.5","input":[{"role":"user","content":"hi"}],"reasoning":{"effort":"high"},"instructions":"rules"}`))
	if err != nil {
		t.Fatal(err)
	}
	compat, err := native.Compat()
	if err != nil {
		t.Fatal(err)
	}
	logs := &stubLogs{}
	got, err := ex.Prepare(PrepareInput{
		Request:       compat.Chat,
		NativeRequest: native,
		Logs:          logs,
		Identity:      auth.ConsoleIdentity(),
	})
	if err != nil {
		t.Fatal(err)
	}
	chatOnly, err := ex.Prepare(PrepareInput{Request: compat.Chat, Identity: auth.ConsoleIdentity()})
	if err != nil {
		t.Fatal(err)
	}
	if got.Route.SessionKey == "" || got.Route.SessionKey != chatOnly.Route.SessionKey {
		t.Fatal("native request replaced the compatibility session seed")
	}
	if len(logs.entries) != 1 || logs.entries[0].RequestedReasoning != "high" {
		t.Fatalf("native reasoning log=%+v", logs.entries)
	}
}

func TestPrepareSkipsNonQoderContextDefaults(t *testing.T) {
	ex := NewChatExecutor(NewPool(nil, nil), "")
	contexts := &stubContexts{value: 500000, ok: true}
	got, err := ex.Prepare(PrepareInput{
		Request:       translate.ChatRequest{Model: "trae/glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		ModelContexts: contexts,
	})
	if err != nil {
		t.Fatal(err)
	}
	if contexts.got != "" {
		t.Fatalf("trae must not read qoder context, got %q", contexts.got)
	}
	if len(got.Request.ContextLength) != 0 {
		t.Fatalf("context=%s", got.Request.ContextLength)
	}
}

func TestPrepareBareModelEmptyFilterWhenPoolEnabled(t *testing.T) {
	ex := NewChatExecutor(NewPool(nil, nil), "")
	got, err := ex.Prepare(PrepareInput{
		Request:           translate.ChatRequest{Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		CrossProviderPool: true,
		Identity: auth.KeyIdentity(accounts.APIKey{
			ID: "key_1", Name: "ci", Providers: []string{"qoder"}, Enabled: true,
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ProviderFilter != "" || got.Request.Model != "glm-5.2" {
		t.Fatalf("%+v", got)
	}
}

func TestPrepareDoesNotInheritLegacyRouteOrConversation(t *testing.T) {
	t.Setenv("CLI2API_MSGSTAT_SHARDS", "0")
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "only", Provider: "workbuddy", Region: "global", Runtime: "in_process", Models: []string{"glm-5.2"}})
	ex := NewChatExecutor(pool, "")
	fake := &recordingIntentChat{}
	ex.Providers = providers.NewRegistry()
	ex.Providers.Register(providers.Adapter{ID: "workbuddy", Chat: fake})
	ex.SessionAffinity.Bind("stale-session", "missing")

	ctx := WithRequestID(context.Background(), "stale-request")
	ctx = WithClientUserAgent(ctx, "test-agent")
	ctx = WithConversation(ctx, "stale-conversation")
	ctx = WithSessionKey(ctx, "stale-session")
	ctx = WithRegionFilter(ctx, "cn")
	ctx = WithAllowedProviders(ctx, []string{"qoder:cn"})
	ctx = WithAggregatePlan(ctx, NewAggregatePlan(accounts.Aggregation{
		ID: "stale-plan", Members: []accounts.AggregationMember{{Provider: "qoder", Region: "cn", Model: "wrong"}},
	}))
	got, err := ex.Prepare(PrepareInput{
		Context:           ctx,
		Request:           translate.ChatRequest{Model: "glm-5.2"},
		Identity:          auth.ConsoleIdentity(),
		CrossProviderPool: true,
		NewRequestID:      func() string { return "new-request" },
	})
	if err != nil {
		t.Fatal(err)
	}
	route := got.Route
	if route.RequestID != "new-request" || route.PublicModel != "glm-5.2" || route.ProviderFilter != "" ||
		route.RegionFilter != "" || route.Prefer != "" || route.SessionKey != "" ||
		len(route.AllowedProviders) != 0 || route.AggregatePlan != nil {
		t.Fatalf("prepared route inherited stale constraints: %+v", route)
	}
	if providers.ConversationFromContext(got.Context) != "" || RequestIDFromContext(got.Context) != route.RequestID ||
		ClientUserAgentFromContext(got.Context) != "test-agent" || providers.ConversationFromContext(ctx) != "stale-conversation" {
		t.Fatal("prepared context did not replace request/conversation metadata or preserve the user agent")
	}
	before := ex.SessionAffinity.Stats()
	result, err := ex.ChatNonStreamPrepared(got.Context, got.Request, route)
	if err != nil || result.AccountID != "only" || fake.calls != 1 || fake.conversation != "" || fake.requestID != route.RequestID {
		t.Fatalf("prepared result=%+v err=%v calls=%d conversation=%q requestID=%q", result, err, fake.calls, fake.conversation, fake.requestID)
	}
	if after := ex.SessionAffinity.Stats(); before != after {
		t.Fatalf("empty explicit session touched the cache: before=%+v after=%+v", before, after)
	}
}

func TestRouteInputFromContextKeepsLegacySnapshot(t *testing.T) {
	req := translate.ChatRequest{Model: "glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "from legacy"}}}
	plan := NewAggregatePlan(accounts.Aggregation{ID: "legacy-plan"})
	ctx := WithRequestID(context.Background(), "req-legacy")
	ctx = WithRegionFilter(ctx, "cn")
	ctx = WithAllowedProviders(ctx, []string{"qoder:cn"})
	ctx = WithAggregatePlan(ctx, plan)
	route := routeInputFromContext(ctx, req, " account ", " QODER ")
	if route.RequestID != "req-legacy" || route.PublicModel != req.Model || route.RouteModel != req.Model || route.ProviderFilter != "qoder" ||
		route.RegionFilter != "cn" || route.Prefer != "account" || route.SessionKey != contentSessionKey(req) ||
		route.SessionKey == "" || route.AggregatePlan != plan || len(route.AllowedProviders) != 1 || route.AllowedProviders[0] != "qoder:cn" {
		t.Fatalf("legacy route snapshot=%+v", route)
	}
	route.AllowedProviders[0] = "other"
	if allowedProvidersFrom(ctx)[0] != "qoder:cn" {
		t.Fatal("legacy context allowlist was aliased")
	}
	if keyed := routeInputFromContext(WithSessionKey(ctx, "legacy-key"), req, "", ""); keyed.SessionKey != "legacy-key" {
		t.Fatalf("explicit key did not override content: %q", keyed.SessionKey)
	}
}

func TestRouteInputFromContextParsesPrefixOnce(t *testing.T) {
	ctx := WithRegionFilter(context.Background(), "global")
	req := translate.ChatRequest{Model: "qoder-cn/example"}
	route := routeInputFromContext(ctx, req, "", "workbuddy")
	if route.PublicModel != "qoder-cn/example" || route.RouteModel != "example" || route.ProviderFilter != "qoder" || route.RegionFilter != "cn" {
		t.Fatalf("route with explicit prefix = %+v", route)
	}
	req.Model = "command/deepseek/example"
	route = routeInputFromContext(ctx, req, "", "")
	if route.RouteModel != "deepseek/example" || route.ProviderFilter != "command" || route.RegionFilter != "global" {
		t.Fatalf("route with namespace and legacy region = %+v", route)
	}
}

func TestPreparedDispatchUsesRouteModelRatherThanDisplayName(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "workbuddy", Provider: "workbuddy", Runtime: "in_process", Models: []string{"glm-5.2"}})
	ex := NewChatExecutor(pool, "")
	fake := &recordingIntentChat{}
	ex.Providers = providers.NewRegistry()
	ex.Providers.Register(providers.Adapter{ID: "workbuddy", Chat: fake})
	res, err := ex.ChatNonStreamPrepared(context.Background(), translate.ChatRequest{Model: "not-the-route-model"}, RouteInput{
		PublicModel: "qoder-cn/display-name", RouteModel: "glm-5.2", ProviderFilter: "workbuddy", RegionFilter: "global",
	})
	if err != nil || res.Model != "glm-5.2" || fake.calls != 1 || fake.accountID != "workbuddy" {
		t.Fatalf("dispatch disagrees with explicit route: res=%+v err=%v calls=%d account=%s", res, err, fake.calls, fake.accountID)
	}
}

func TestPrepareSessionKeyIsolatesByIdentity(t *testing.T) {
	ex := NewChatExecutor(NewPool(nil, nil), "")
	req := translate.ChatRequest{Model: "qoder/glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}}
	console, err := ex.Prepare(PrepareInput{Request: req, Identity: auth.ConsoleIdentity()})
	if err != nil {
		t.Fatal(err)
	}
	keyed, err := ex.Prepare(PrepareInput{
		Request: req,
		Identity: auth.KeyIdentity(accounts.APIKey{
			ID: "key_1", Name: "ci", Providers: []string{"qoder"}, Enabled: true,
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if console.Route.SessionKey == "" || console.Route.SessionKey == keyed.Route.SessionKey {
		t.Fatalf("session keys must differ by identity")
	}
	if providers.ConversationFromContext(console.Context) != console.Route.SessionKey {
		t.Fatal("conversation id source must follow the session key")
	}
	header, err := ex.Prepare(PrepareInput{
		Request:       req,
		Identity:      auth.ConsoleIdentity(),
		SessionHeader: "explicit",
	})
	if err != nil {
		t.Fatal(err)
	}
	if header.Route.SessionKey == console.Route.SessionKey {
		t.Fatal("header session must not reuse content seed")
	}
}

func TestPreparePreservesExplicitContext(t *testing.T) {
	ex := NewChatExecutor(NewPool(nil, nil), "")
	contexts := &stubContexts{value: 111, ok: true}
	got, err := ex.Prepare(PrepareInput{
		Request: translate.ChatRequest{
			Model:          "qoder/glm-5.2",
			Messages:       []translate.ChatMessage{{Role: "user", Content: "hi"}},
			ContextLength:  json.RawMessage("222"),
			MaxInputTokens: json.RawMessage("333"),
		},
		ModelContexts: contexts,
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Request.ContextLength) != "222" || string(got.Request.MaxInputTokens) != "333" {
		t.Fatalf("explicit values overwritten: %s %s", got.Request.ContextLength, got.Request.MaxInputTokens)
	}
}

func TestResolveProviderFilterCoversAllRegisteredProviderPrefixes(t *testing.T) {
	for _, prefix := range []string{
		"qoder", "workbuddy", "trae", "devin", "command", "codex",
		"zhipu", "qwenwork", "kimi", "codearts", "kiro", "meta", "muse",
	} {
		req := translate.ChatRequest{Model: prefix + "/demo-model"}
		provider, region := ResolveProviderFilter(&req, false)
		want := accounts.NormalizeProviderFamily(prefix)
		if provider != want || req.Model != "demo-model" || region != "" {
			t.Fatalf("%s prefix => provider=%q model=%q region=%q", prefix, provider, req.Model, region)
		}
	}
}

func TestRequestedReasoningLevelFromThinkingBudget(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		want string
	}{
		{name: "enabled low budget", raw: `{"type":"enabled","budget_tokens":2048}`, want: "low"},
		{name: "enabled high budget", raw: `{"type":"enabled","budget_tokens":16384}`, want: "high"},
		{name: "missing budget", raw: `{"type":"enabled"}`, want: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := RequestedReasoningLevel(translate.ChatRequest{Thinking: json.RawMessage(test.raw)})
			if got != test.want {
				t.Fatalf("level=%q, want %q", got, test.want)
			}
		})
	}
	if got := RequestedReasoningLevel(translate.ChatRequest{ReasoningEffort: json.RawMessage(`"ultra"`)}); got != "max" {
		t.Fatalf("ultra=%q, want max", got)
	}
}

func asPrepareError(err error, out **PrepareError) bool {
	if err == nil {
		return false
	}
	got, ok := err.(*PrepareError)
	if !ok {
		return false
	}
	*out = got
	return true
}

func TestProviderPrefixRecognizesCommand(t *testing.T) {
	cases := map[string]string{
		"qoder/glm-5.2":                    "qoder",
		"workbuddy/deepseek-v4-pro":        "workbuddy",
		"trae/kimi-k2.6":                   "trae",
		"devin/swe-2":                      "devin",
		"codex/gpt-5.5":                    "codex",
		"zhipu/glm-5.2":                    "zhipu",
		"command/deepseek/deepseek-v4-pro": "command",
		"command/moonshotai/Kimi-K3":       "command",
		"codearts/GLM-5.2":                 "codearts",
		"kiro/claude-sonnet-4.5":           "kiro",
		"doubaowork/doubao-auto":           "doubaowork",
		"opencode/glm-5.3":                 "opencode",
		// Region-qualified dash form.
		"workbuddy-cn/glm-5.3-flash":   "workbuddy",
		"workbuddy-gl/glm-5.3-flash":   "workbuddy",
		"workbuddy-auto/glm-5.3-flash": "workbuddy",
		"qoder-auto/glm-5.2":           "qoder",
		// A bare org-namespaced Command Code id must NOT be read as a provider.
		"deepseek/deepseek-v4-pro": "",
		"moonshotai/Kimi-K3":       "",
	}
	for model, want := range cases {
		if got := ProviderPrefix(model); got != want {
			t.Errorf("ProviderPrefix(%q) = %q, want %q", model, got, want)
		}
	}
}

func TestResolveProviderFilterRegionPrefix(t *testing.T) {
	cases := []struct {
		model        string
		wantProvider string
		wantRegion   string
		wantStripped string
	}{
		{"workbuddy-cn/glm-5.3-flash", "workbuddy", "cn", "glm-5.3-flash"},
		{"workbuddy-gl/glm-5.3-flash", "workbuddy", "global", "glm-5.3-flash"},
		{"workbuddy/glm-5.3-flash", "workbuddy", "", "glm-5.3-flash"},
		{"qoder-cn/glm-5.2", "qoder", "cn", "glm-5.2"},
		{"qoder-auto/glm-5.2", "qoder", "", "glm-5.2"},
		{"workbuddy-auto/glm-5.3-flash", "workbuddy", "", "glm-5.3-flash"},
		{"command/deepseek/deepseek-v4-pro", "command", "", "deepseek/deepseek-v4-pro"},
		{"codearts/GLM-5.2", "codearts", "", "GLM-5.2"},
		{"kiro/claude-sonnet-4.5", "kiro", "", "claude-sonnet-4.5"},
		{"opencode/glm-5.3", "opencode", "", "glm-5.3"},
	}
	for _, tc := range cases {
		req := translate.ChatRequest{Model: tc.model}
		provider, region := ResolveProviderFilter(&req, false)
		if provider != tc.wantProvider || region != tc.wantRegion || req.Model != tc.wantStripped {
			t.Errorf("ResolveProviderFilter(%q) = (%q, %q, %q), want (%q, %q, %q)",
				tc.model, provider, region, req.Model,
				tc.wantProvider, tc.wantRegion, tc.wantStripped)
		}
	}
}

func TestPrepareStripsAutoPrefix(t *testing.T) {
	ex := NewChatExecutor(NewPool(nil, nil), "")
	got, err := ex.Prepare(PrepareInput{
		Request:      translate.ChatRequest{Model: "qoder-auto/qwen3.8-max", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity:     auth.KeyIdentity(accounts.APIKey{ID: "k", Name: "ci", Providers: []string{"qoder"}, Enabled: true}),
		NewRequestID: func() string { return "req_a" },
	})
	if err != nil {
		t.Fatalf("Prepare error: %v", err)
	}
	if got.ProviderFilter != "qoder" {
		t.Errorf("ProviderFilter = %q, want qoder", got.ProviderFilter)
	}
	if got.Request.Model != "qwen3.8-max" {
		t.Errorf("Request.Model = %q, want qwen3.8-max (prefix stripped)", got.Request.Model)
	}
	if r := got.Route.RegionFilter; r != "" {
		t.Errorf("region = %q, want empty (auto selects region in pool)", r)
	}
}

func TestPrepareStripsRegionPrefixIntoRoute(t *testing.T) {
	ex := NewChatExecutor(NewPool(nil, nil), "")
	got, err := ex.Prepare(PrepareInput{
		Request: translate.ChatRequest{Model: "workbuddy-cn/glm-5.3-flash", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity: auth.KeyIdentity(accounts.APIKey{
			ID: "key_1", Name: "ci", Providers: []string{"qoder", "workbuddy"}, Enabled: true,
		}),
		NewRequestID: func() string { return "req_r" },
		Now:          time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ProviderFilter != "workbuddy" || got.Request.Model != "glm-5.3-flash" || got.PublicModel != "workbuddy-cn/glm-5.3-flash" {
		t.Fatalf("provider=%q model=%q publicModel=%q", got.ProviderFilter, got.Request.Model, got.PublicModel)
	}
	if r := got.Route.RegionFilter; r != "cn" {
		t.Fatalf("regionFilter = %q, want cn", r)
	}
}

func TestPrepareBarePrefixSetsNoRegionFilter(t *testing.T) {
	// A bare "qoder/model" must not default to cn: no region filter reaches the
	// route loop, so international-only pools still route.
	ex := NewChatExecutor(NewPool(nil, nil), "")
	got, err := ex.Prepare(PrepareInput{
		Request:      translate.ChatRequest{Model: "qoder/qwen3.8-max", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity:     auth.KeyIdentity(accounts.APIKey{ID: "k", Name: "ci", Providers: []string{"qoder"}, Enabled: true}),
		NewRequestID: func() string { return "req_b" },
	})
	if err != nil {
		t.Fatalf("Prepare error: %v", err)
	}
	if got.ProviderFilter != "qoder" || got.Request.Model != "qwen3.8-max" {
		t.Errorf("provider=%q model=%q, want qoder / qwen3.8-max", got.ProviderFilter, got.Request.Model)
	}
	if r := got.Route.RegionFilter; r != "" {
		t.Errorf("region = %q, want empty (bare prefix must not pin cn)", r)
	}
}

func TestPrepareStripsCommandPrefix(t *testing.T) {
	ex := NewChatExecutor(NewPool(nil, nil), "")
	got, err := ex.Prepare(PrepareInput{
		Request:  translate.ChatRequest{Model: "command/deepseek/deepseek-v4-pro", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity: auth.KeyIdentity(accounts.APIKey{ID: "k", Name: "ci", Providers: []string{"command"}, Enabled: true}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ProviderFilter != "command" || got.Request.Model != "deepseek/deepseek-v4-pro" {
		t.Fatalf("filter=%q model=%q, want command / deepseek/deepseek-v4-pro", got.ProviderFilter, got.Request.Model)
	}
}

// TestPrepareQoder1MToggleFlowsToUpstreamBody proves the full chain is useful:
// Prepare (qoder model + a 1M model-context entry, exactly what the /providers
// "1M context window" toggle stores) must populate req.MaxInputTokens, and
// BuildPlainChatBody — invoked by Direct.chatStreamOnce with the same request —
// must place that window in model_config.max_input_tokens while never emitting
// parameters.contextWindow/context_length (which Qoder rejects with a
// context-length error). This is the end-to-end check that the fix actually
// produces a valid upstream request, not just a unit-passing body.
func TestPrepareQoder1MToggleFlowsToUpstreamBody(t *testing.T) {
	ex := NewChatExecutor(NewPool(nil, nil), "")
	contexts := &stubContexts{value: 1000000, ok: true} // 1M toggle stored window
	got, err := ex.Prepare(PrepareInput{
		Request: translate.ChatRequest{
			Model: "qoder/glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
		},
		ModelContexts: contexts,
		Now:           time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Request.MaxInputTokens) != "1000000" {
		t.Fatalf("Prepare must populate MaxInputTokens for qoder: %s", got.Request.MaxInputTokens)
	}
	if len(got.Request.ContextLength) != 0 {
		t.Fatalf("Prepare must not set ContextLength for qoder: %s", got.Request.ContextLength)
	}

	// Replicate Direct.chatStreamOnce's body construction with the prepared request.
	body := qoder.BuildPlainChatBody(got.Request, time.Date(2026, 9, 18, 12, 0, 1, 0, time.UTC))
	params, _ := body["parameters"].(map[string]any)
	if _, ok := params["contextWindow"]; ok {
		t.Error("parameters.contextWindow must be absent in the upstream body")
	}
	if _, ok := params["context_length"]; ok {
		t.Error("parameters.context_length must be absent in the upstream body")
	}
	if _, ok := params["max_input_tokens"]; ok {
		t.Error("parameters.max_input_tokens must be absent in the upstream body")
	}
	modelCfg, _ := body["model_config"].(map[string]any)
	if got, ok := modelCfg["max_input_tokens"].(int); !ok || got != 1000000 {
		t.Errorf("model_config.max_input_tokens = %v, want 1000000 (1M must reach upstream)", modelCfg["max_input_tokens"])
	}
}

func TestPrepareAppliesAggregationDefaultReasoning(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Models: []string{"kimi-k2.6"}})
	ex := NewChatExecutor(pool, "")
	identity := auth.KeyIdentity(accounts.APIKey{
		ID: "key_agg", Name: "agg", Providers: []string{"qoder"}, Enabled: true, ModelAggregation: true,
	})
	resolver := stubAggregationResolver{agg: accounts.Aggregation{
		ID: "pool-model", Enabled: true, ReasoningEffort: "high",
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "kimi-k2.6"}},
	}}
	base := translate.ChatRequest{Model: "pool-model", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}}

	got, err := ex.Prepare(PrepareInput{
		Request: base, Identity: identity, ModelAggregation: true, Aggregations: resolver,
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Request.ReasoningEffort) != `"high"` {
		t.Fatalf("default reasoning = %s", got.Request.ReasoningEffort)
	}

	explicit := base
	explicit.ReasoningEffort = json.RawMessage(`"low"`)
	got, err = ex.Prepare(PrepareInput{
		Request: explicit, Identity: identity, ModelAggregation: true, Aggregations: resolver,
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Request.ReasoningEffort) != `"low"` {
		t.Fatalf("client level was overridden: %s", got.Request.ReasoningEffort)
	}

	disabled := base
	disabled.Thinking = json.RawMessage(`{"type":"disabled"}`)
	got, err = ex.Prepare(PrepareInput{
		Request: disabled, Identity: identity, ModelAggregation: true, Aggregations: resolver,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Request.ReasoningEffort) != 0 {
		t.Fatalf("disabled thinking must not pick up the default: %s", got.Request.ReasoningEffort)
	}
}

func TestPrepareAppliesAggregationDefaultReasoningToNativeResponses(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Models: []string{"kimi-k2.6"}})
	ex := NewChatExecutor(pool, "")
	identity := auth.KeyIdentity(accounts.APIKey{
		ID: "key_agg", Name: "agg", Providers: []string{"qoder"}, Enabled: true, ModelAggregation: true,
	})
	resolver := stubAggregationResolver{agg: accounts.Aggregation{
		ID: "pool-model", Enabled: true, ReasoningEffort: "high",
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "kimi-k2.6"}},
	}}
	native, err := translate.ParseNativeResponses([]byte(`{"model":"pool-model","input":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ex.Prepare(PrepareInput{
		Request:       translate.ChatRequest{Model: "pool-model", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		NativeRequest: native, Identity: identity, ModelAggregation: true, Aggregations: resolver,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.NativeRequest == nil || got.NativeRequest.RequestedReasoningEffort() != "high" {
		t.Fatalf("native reasoning = %v", got.NativeRequest)
	}
}
