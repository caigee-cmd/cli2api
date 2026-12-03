package executor

import (
	"context"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type nativeOnlyStreamer struct {
	called bool
	model  string
	input  string
}

func (s *nativeOnlyStreamer) ResponsesStream(_ context.Context, _ string, req *translate.NativeResponsesRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	s.called = true
	s.model = options.Model
	s.input = string(req.Fields()["input"])
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[]}}\n\n")),
		Header:     make(http.Header),
	}, providers.ResolvedChat{}, nil
}

func TestNativeResponsesDispatchDoesNotRequireChatCompatibility(t *testing.T) {
	native, err := translate.ParseNativeResponses([]byte(`{"model":"m","input":[{"type":"input_file","file_id":"file_1"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := native.Compat(); err == nil {
		t.Fatal("fixture must be incompatible with ChatRequest")
	}
	streamer := &nativeOnlyStreamer{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "native", NativeResponses: streamer})
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "native-1", Provider: "native", Region: "global", Runtime: "in_process", Models: []string{"m"}})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry

	result, err := ex.ChatStreamProxyNativeResponses(context.Background(), translate.ChatRequest{Model: "m"}, native, "", "native")
	if err != nil {
		t.Fatal(err)
	}
	defer result.Response.Body.Close()
	if !result.NativeResponses || !streamer.called {
		t.Fatalf("native dispatch result=%+v called=%v", result, streamer.called)
	}
	if streamer.model != "m" || !strings.Contains(streamer.input, `"input_file"`) {
		t.Fatalf("native request changed: model=%q input=%s", streamer.model, streamer.input)
	}
}

// A native-only adapter can fail either before the first frame is exposed or
// after response.created while the non-stream handler is buffering. Both
// failures must use the real member and the original request budget.
func TestNativeAggregateFailureUsesSameBudgetAndTarget(t *testing.T) {
	for _, tc := range []struct {
		name       string
		firstEvent string
		stream     bool
		fallback   bool
	}{
		{name: "first-frame", stream: true, fallback: true},
		{name: "collect", firstEvent: "data: {\"type\":\"response.created\"}\n\n", fallback: true},
		{name: "single-attempt", firstEvent: "data: {\"type\":\"response.created\"}\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var models []string
			adapter := nativeDispatchFunc(func(accountID, upstreamModel string) string {
				if accountID != "native-1" {
					t.Errorf("account ID = %q", accountID)
				}
				models = append(models, upstreamModel)
				if upstreamModel == "native-A" {
					return tc.firstEvent + "event: response.failed\n" +
						`data: {"type":"response.failed",` + "\n" +
						`data: "response":{"status":"failed","error":{"status_code":429,"code":"tight_budget","message":"busy","retry_after":120}}}` + "\n\n"
				}
				return `data: {"type":"response.completed","response":{"status":"completed","output":[]}}` + "\n\n"
			})
			p := NewPool(nil, nil)
			p.Upsert(Item{
				ID: "native-1", Provider: "codex", Runtime: "in_process", MaxInFlight: 1,
				Models: []string{"real-a", "real-b"}, ModelAliases: map[string]string{"alias-a": "real-a"},
				NativeModels: map[string]string{"real-a": "native-A", "real-b": "native-B"},
			})
			e := NewChatExecutor(p, "")
			e.Providers = providers.NewRegistry()
			e.Providers.Register(providers.Adapter{ID: "codex", NativeResponses: adapter})
			e.MaxAttempts = 1 // a prepared aggregate uses its own upper bound
			var attempts []accounts.RequestAttempt
			e.OnAttempt = func(a accounts.RequestAttempt) { attempts = append(attempts, a) }
			plan := NewAggregatePlan(accounts.Aggregation{ID: "logical", Strategy: accounts.AggregationPriority,
				AllowFallbacks: tc.fallback, MaxAttempts: 2, Members: []accounts.AggregationMember{
					{Provider: "codex", Model: "alias-a", Priority: 0},
					{Provider: "codex", Model: "real-b", Priority: 1},
				},
			})
			req := translate.ChatRequest{Model: "logical", Stream: tc.stream}
			route := RouteInput{RequestID: "native-test", RouteModel: req.Model, AggregatePlan: plan}
			native, err := translate.ParseNativeResponses([]byte(`{"model":"logical","input":"hi"}`))
			if err != nil {
				t.Fatal(err)
			}
			if tc.stream {
				result, err := e.ChatStreamProxyNativeResponsesPrepared(t.Context(), req, native, route)
				if err != nil || result.CooldownModel != "real-b" || result.AttemptCount != 2 {
					t.Fatalf("stream = %+v, err=%v", result, err)
				}
				defer result.Response.Body.Close()
				_, err = translate.CollectResponses(result.Response.Body)
				if err != nil {
					t.Fatal(err)
				}
				e.FinishStream(t.Context(), result, nil)
				result.Response.Body.Close()
			} else {
				result, err := e.NativeResponsesNonStreamPrepared(t.Context(), req, native, route)
				if tc.fallback {
					if err != nil || result.CooldownModel != "real-b" || result.AttemptCount != 2 {
						t.Fatalf("buffered = %+v, err=%v", result, err)
					}
				} else if classified := ClassifyError(err); err == nil || result.AttemptCount != 1 || classified.Code != "tight_budget" || classified.Status != 429 || classified.RetryAfter != 120*time.Second {
					t.Fatalf("terminal = %+v, class=%+v, err=%v", result, classified, err)
				}
			}
			want := []string{"native-A"}
			if tc.fallback {
				want = append(want, "native-B")
			}
			if !slices.Equal(models, want) || len(attempts) != len(want) {
				t.Fatalf("models=%v attempts=%+v, want %v", models, attempts, want)
			}
			for i, a := range attempts {
				if a.AttemptIndex != i || a.AccountID != "native-1" || a.RequestID != route.RequestID {
					t.Fatalf("attempt #%d = %+v", i, a)
				}
			}
			item, _ := p.ByID("native-1")
			if item.InFlight != 0 || len(item.ModelDownUntil) != 1 || item.ModelDownUntil["real-a"].IsZero() || !item.DownUntil.IsZero() {
				t.Fatalf("feedback = %+v", item)
			}
		})
	}
}

type nativeDispatchFunc func(accountID, upstreamModel string) string

func (f nativeDispatchFunc) ResponsesStream(_ context.Context, id string, _ *translate.NativeResponsesRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(f(id, options.Model)))}, providers.ResolvedChat{}, nil
}

func TestNativeCapabilityProbeLeavesPoolAndAffinityUntouched(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "workbuddy", Region: "cn", Models: []string{"model"}, MaxInFlight: 1})
	p.Upsert(Item{ID: "b", Provider: "workbuddy", Region: "cn", Models: []string{"model"}, MaxInFlight: 1})
	if !p.Acquire("a") {
		t.Fatal("cannot occupy the first account")
	}
	p.MarkClassified("b", Classified{Kind: accounts.KindRateLimit, Model: "model", Cooldown: time.Hour})
	e := NewChatExecutor(p, "")
	e.Providers = providers.NewRegistry()
	e.Providers.Register(providers.Adapter{ID: "workbuddy", NativeResponses: &nativeOnlyStreamer{}})
	e.SessionAffinity.Bind("missing", "deleted")
	before := e.SessionAffinity.Stats()
	cursor, region := maps.Clone(p.lastPicked), maps.Clone(p.lastRegion)
	req := translate.ChatRequest{Model: "model"}
	route := RouteInput{RouteModel: req.Model, SessionKey: "missing", AllowedProviders: []string{"workbuddy:cn"}}
	if !e.HasNativeResponsesRoutePrepared(t.Context(), req, route) {
		t.Fatal("cooldown and contention hid an in-scope native route")
	}
	plan := NewAggregatePlan(accounts.Aggregation{ID: "logical", Strategy: accounts.AggregationPriority, Members: []accounts.AggregationMember{{Provider: "workbuddy", Model: "model"}}})
	route.AggregatePlan, route.RouteModel = plan, plan.ID
	if !e.HasNativeResponsesRoutePrepared(t.Context(), req, route) {
		t.Fatal("cooldown and contention hid an in-scope aggregate native route")
	}
	route.RegionFilter = "global"
	if e.HasNativeResponsesRoutePrepared(t.Context(), req, route) {
		t.Fatal("probe bypassed the region/grant intersection")
	}
	a, _ := p.ByID("a")
	b, _ := p.ByID("b")
	if a.InFlight != 1 || b.InFlight != 0 || b.ModelDownUntil["model"].IsZero() || !maps.Equal(cursor, p.lastPicked) || !maps.Equal(region, p.lastRegion) {
		t.Fatalf("probe changed the pool: a=%+v b=%+v", a, b)
	}
	if got := e.SessionAffinity.Stats(); got != before {
		t.Fatalf("probe changed affinity statistics: before=%+v after=%+v", before, got)
	}
	if bound, ok := e.SessionAffinity.Peek("missing"); !ok || bound != "deleted" {
		t.Fatalf("probe changed the prior binding: %q, %t", bound, ok)
	}
	p.Release("a")
}
