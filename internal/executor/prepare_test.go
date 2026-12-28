package executor

import (
	"context"
	"encoding/json"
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

func (s *stubLogs) StartDurable(ctx context.Context, entry accounts.RequestLog) error {
	s.entries = append(s.entries, entry)
	return nil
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
	if got.RequestID != "req_fixed" {
		t.Fatalf("request id=%s", got.RequestID)
	}
}

func TestPrepareAggregationKeyRejectsBareModelWithoutPlan(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Models: []string{"kimi-k2.6"}})
	ex := NewChatExecutor(pool, "")
	identity := auth.KeyIdentity(accounts.APIKey{
		ID: "key_agg", Name: "agg", Providers: []string{"qoder"}, Enabled: true, ModelAggregation: true,
	})
	for _, model := range []string{"kimi-k3", "glm-5.2", "qoder/kimi-k3"} {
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
	plan := aggregatePlanFrom(got.Context)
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

func TestPrepareAggregationOnlyKeyAcceptsSlashLogicalID(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Models: []string{"kimi-k2.6"}})
	ex := NewChatExecutor(pool, "")
	identity := auth.KeyIdentity(accounts.APIKey{
		ID: "key_agg_only", Name: "agg-only", Providers: []string{accounts.AggregationProvider},
		Enabled: true, ModelAggregation: true,
	})
	resolver := stubAggregationResolver{agg: accounts.Aggregation{
		ID: "workbuddy/team-model", Enabled: true,
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "kimi-k2.6"}},
	}}
	got, err := ex.Prepare(PrepareInput{
		Request:  translate.ChatRequest{Model: resolver.agg.ID, Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity: identity, ModelAggregation: true, Aggregations: resolver, Now: time.Now(),
	})
	if err != nil {
		t.Fatalf("valid slash logical ID was rejected: %v", err)
	}
	plan := aggregatePlanFrom(got.Context)
	if plan == nil || plan.ID != resolver.agg.ID || got.PublicModel != resolver.agg.ID || got.Request.Model != resolver.agg.ID || got.ProviderFilter != "" {
		t.Fatalf("prepared request lost logical aggregation scope: public=%q request=%q provider=%q plan=%+v", got.PublicModel, got.Request.Model, got.ProviderFilter, plan)
	}
}

type stubAggregationResolver struct {
	agg accounts.Aggregation
}

func (s stubAggregationResolver) Resolve(_ context.Context, id string, allowedGrants []string) (accounts.Aggregation, error) {
	if id != s.agg.ID {
		return accounts.Aggregation{}, context.Canceled
	}
	out := s.agg
	out.Members = nil
	for _, member := range s.agg.Members {
		if len(allowedGrants) == 0 || accounts.GrantsAllowed(member.Provider, member.Region, allowedGrants) {
			out.Members = append(out.Members, member)
		}
	}
	return out, nil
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

func TestPrepareDoesNotInventQoderWindowFromStore(t *testing.T) {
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
	if contexts.got != "" {
		t.Fatalf("pass-through must not read model_settings: key=%s", contexts.got)
	}
	if len(got.Request.MaxInputTokens) != 0 {
		t.Fatalf("must not invent MaxInputTokens: %s", got.Request.MaxInputTokens)
	}
	explicit, err := ex.Prepare(PrepareInput{
		Request: translate.ChatRequest{
			Model: "qoder/glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
			MaxInputTokens: json.RawMessage("900000"),
		},
		ModelContexts: contexts,
		Catalogs:      catalogs,
		Logs:          logs,
		NewRequestID:  func() string { return "req_log2" },
		Now:           time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(explicit.Request.MaxInputTokens) != "900000" {
		t.Fatalf("client MaxInputTokens must pass through: %s", explicit.Request.MaxInputTokens)
	}
	if catalogs.calls != 2 {
		t.Fatalf("catalog calls=%d", catalogs.calls)
	}
	if len(logs.entries) != 2 || logs.entries[0].RequestedReasoning != "high" {
		t.Fatalf("logs=%+v", logs.entries)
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
	if sessionKeyFromContext(got.Context) == "" || sessionKeyFromContext(got.Context) != sessionKeyFromContext(chatOnly.Context) {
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
	if sessionKeyFromContext(console.Context) == "" || sessionKeyFromContext(console.Context) == sessionKeyFromContext(keyed.Context) {
		t.Fatalf("session keys must differ by identity")
	}
	if providers.ConversationFromContext(console.Context) != sessionKeyFromContext(console.Context) {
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
	if sessionKeyFromContext(header.Context) == sessionKeyFromContext(console.Context) {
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
	ids := make([]string, 0, len(providers.List())+1)
	for _, descriptor := range providers.List() {
		ids = append(ids, descriptor.ID)
	}
	ids = append(ids, "muse")
	for _, prefix := range ids {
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
		"opencode/glm-5.3":                 "opencode",
		"deveco/GLM-5.3":                   "deveco",
		"custom/gpt-4o":                    "custom",
		"custom/anthropic/claude-sonnet-4": "custom",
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
		{"deveco/GLM-5.3", "deveco", "", "GLM-5.3"},
		{"custom/gpt-4o", "custom", "", "gpt-4o"},
		{"custom/anthropic/claude-sonnet-4", "custom", "", "anthropic/claude-sonnet-4"},
		{"muse/llama", "meta", "", "llama"},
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
	if r := regionFilterFromContext(got.Context); r != "" {
		t.Errorf("region = %q, want empty (auto selects region in pool)", r)
	}
}

func TestPrepareRoutesCustomPrefix(t *testing.T) {
	ex := NewChatExecutor(NewPool(nil, nil), "")
	for _, pool := range []bool{false, true} {
		got, err := ex.Prepare(PrepareInput{
			Request:           translate.ChatRequest{Model: "custom/gpt-4o", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
			CrossProviderPool: pool,
			NewRequestID:      func() string { return "req_custom" },
		})
		if err != nil {
			t.Fatalf("pool=%v: %v", pool, err)
		}
		if got.ProviderFilter != "custom" || got.Request.Model != "gpt-4o" || got.PublicModel != "custom/gpt-4o" {
			t.Fatalf("pool=%v filter=%q model=%q public=%q", pool, got.ProviderFilter, got.Request.Model, got.PublicModel)
		}
	}
}

func TestPrepareStripsRegionPrefixIntoContext(t *testing.T) {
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
	if r := regionFilterFromContext(got.Context); r != "cn" {
		t.Fatalf("regionFilterFromContext = %q, want cn", r)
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
	if r := regionFilterFromContext(got.Context); r != "" {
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

// TestPrepareQoderClientMaxInputFlowsToUpstreamBody proves client MaxInputTokens
// still reach model_config.max_input_tokens, while Prepare no longer invents a
// window from model_settings / the old 1M console toggle.
func TestPrepareQoder1MToggleFlowsToUpstreamBody(t *testing.T) {
	ex := NewChatExecutor(NewPool(nil, nil), "")
	contexts := &stubContexts{value: 1000000, ok: true} // catalog ad only; must not invent
	got, err := ex.Prepare(PrepareInput{
		Request: translate.ChatRequest{
			Model: "qoder/glm-5.2", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
			MaxInputTokens: json.RawMessage(`1000000`),
		},
		ModelContexts: contexts,
		Now:           time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Request.MaxInputTokens) != "1000000" {
		t.Fatalf("client MaxInputTokens must pass through: %s", got.Request.MaxInputTokens)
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

func TestPrepareAggregationDropsOutOfRegionMembers(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "wb-cn", Provider: "workbuddy", Region: "cn", Models: []string{"m"}})
	ex := NewChatExecutor(pool, "")
	identity := auth.KeyIdentity(accounts.APIKey{
		ID: "key_cn", Name: "cn", Providers: []string{"workbuddy:cn"}, Enabled: true, ModelAggregation: true,
	})
	resolver := stubAggregationResolver{agg: accounts.Aggregation{
		ID: "pool", Enabled: true, Strategy: accounts.AggregationPriority, AllowFallbacks: true, MaxAttempts: 3,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Region: "global", Model: "m", Priority: 0},
			{Provider: "workbuddy", Region: "cn", Model: "m", Priority: 1},
		},
	}}
	got, err := ex.Prepare(PrepareInput{
		Request:  translate.ChatRequest{Model: "pool", Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}}},
		Identity: identity, ModelAggregation: true, Aggregations: resolver, CrossProviderPool: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan := aggregatePlanFrom(got.Context)
	if plan == nil || len(plan.Members) != 1 {
		t.Fatalf("plan members = %+v", plan)
	}
	if plan.Members[0].Region != "cn" || plan.Members[0].Provider != "workbuddy" {
		t.Fatalf("expected workbuddy:cn only, got %+v", plan.Members[0])
	}
}

func TestPrepareDoesNotInventAggregationDefaultReasoning(t *testing.T) {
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
	if len(got.Request.ReasoningEffort) != 0 {
		t.Fatalf("must not invent aggregation reasoning: %s", got.Request.ReasoningEffort)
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
		t.Fatalf("client level must pass through: %s", got.Request.ReasoningEffort)
	}
}

func TestPrepareNativeResponsesDoesNotInventAggregationReasoning(t *testing.T) {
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
	if got.NativeRequest != nil && got.NativeRequest.RequestedReasoningEffort() != "" {
		t.Fatalf("must not invent native reasoning = %q", got.NativeRequest.RequestedReasoningEffort())
	}
}
