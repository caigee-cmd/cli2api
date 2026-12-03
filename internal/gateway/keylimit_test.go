package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestKeyConcurrencyLimitRejectsTheExtraRequest(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	h, closeAll := newKeyLimitHandler(t, 1, func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model":   "mock",
			"choices": []any{map[string]any{"message": map[string]any{"content": "ok"}, "finish_reason": "stop"}},
		})
	})
	defer closeAll()

	firstDone := make(chan int, 1)
	go func() {
		firstDone <- postChat(h, "key-a")
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first request did not reach upstream")
	}

	if got := postChat(h, "key-a"); got != http.StatusTooManyRequests {
		t.Fatalf("second request status = %d, want 429", got)
	}

	close(release)
	if got := <-firstDone; got != http.StatusOK {
		t.Fatalf("first request status = %d, want 200", got)
	}
	if got := postChat(h, "key-a"); got != http.StatusOK {
		t.Fatalf("request after release status = %d, want 200", got)
	}
}

type testAggregationResolver func(context.Context, string, map[string]bool) (accounts.Aggregation, error)

func (f testAggregationResolver) Resolve(ctx context.Context, id string, allowed map[string]bool) (accounts.Aggregation, error) {
	return f(ctx, id, allowed)
}

type testCatalogPreparer func()

func (f testCatalogPreparer) EnsureModelCatalogs(context.Context, bool) { f() }

type testRequestStarter func(accounts.RequestLog)

func (f testRequestStarter) Start(entry accounts.RequestLog) { f(entry) }

func callGateway(handler http.HandlerFunc, path, body string, identity auth.Identity) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	handler(w, r.WithContext(auth.WithIdentity(r.Context(), identity)))
	return w
}

func TestKeyConcurrencyRejectsBeforeAggregationClassifier(t *testing.T) {
	const pipeline = `{ "version":1, "steps":[
		{"id":"route","kind":"branch","classifier":{"provider":"qoder","model":"classify"},"paths":[
			{"id":"answer","label":"Answer","intent":"answer","steps":[{"id":"m","kind":"member","provider":"qoder","model":"answer"}]}
		]}
	]}`
	var resolveCalls, classifyCalls, answerCalls, catalogCalls, requestStarts atomic.Int32
	classifierStarted := make(chan struct{})
	allowClassifier := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(allowClassifier) })
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req translate.ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode worker request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch req.Model {
		case "classify":
			if classifyCalls.Add(1) == 1 {
				close(classifierStarted)
				<-allowClassifier
			}
		case "answer":
			answerCalls.Add(1)
		default:
			t.Errorf("unexpected worker model %q", req.Model)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprint(w, `{"model":"answer","choices":[{"message":{"content":"answer"},"finish_reason":"stop"}]}`)
	}))
	defer worker.Close()
	defer unblock()
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "qoder", URL: worker.URL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{"classify", "answer"}, MaxInFlight: 8})
	ex := executor.NewChatExecutor(pool, "")
	ex.HTTPClient = worker.Client()
	crossProvider := &atomic.Bool{}
	crossProvider.Store(true)
	h := &Handler{Executor: ex, Pool: pool, KeyLimits: &KeyInFlight{}, CrossProviderPool: crossProvider,
		Aggregations: testAggregationResolver(func(_ context.Context, id string, _ map[string]bool) (accounts.Aggregation, error) {
			resolveCalls.Add(1)
			return accounts.Aggregation{ID: id, Name: "Pipeline", Enabled: true, Document: pipeline}, nil
		}),
		Catalogs: testCatalogPreparer(func() { catalogCalls.Add(1) }),
		Logs: testRequestStarter(func(entry accounts.RequestLog) {
			if entry.Status != accounts.RequestStatusStarted || entry.APIKeyID != "limited" {
				t.Errorf("unexpected log start: %+v", entry)
			}
			requestStarts.Add(1)
		}),
	}
	id := auth.Identity{Kind: auth.KindKey, KeyID: "limited", MaxInFlight: 1, AllowedProviders: []string{"qoder"}}
	const chatBody = `{"model":%q,"messages":[{"role":"user","content":"hello"}]}`
	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		firstDone <- callGateway(h.HandleChatCompletions, "/v1/chat/completions", fmt.Sprintf(chatBody, "pipeline"), id)
	}()
	select {
	case <-classifierStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first request did not start the aggregation classifier")
	}

	catalogBefore, startsBefore := catalogCalls.Load(), requestStarts.Load()
	for _, tc := range []struct {
		path, body, limitError, forbiddenError string
		handler                                http.HandlerFunc
	}{
		{"/v1/chat/completions", chatBody, `"code":"rate_limit"`, `"code":"provider_not_allowed"`, h.HandleChatCompletions},
		{"/v1/messages", `{"model":%q,"messages":[{"role":"user","content":"hello"}],"max_tokens":16}`, `"type":"rate_limit_error"`, `"type":"invalid_request_error"`, h.HandleAnthropicMessages},
		{"/v1/responses", `{"model":%q,"input":"hello"}`, `"code":"rate_limit"`, `"code":"provider_not_allowed"`, h.HandleResponses},
	} {
		t.Run(tc.path, func(t *testing.T) {
			got := callGateway(tc.handler, tc.path, fmt.Sprintf(tc.body, "pipeline"), id)
			if got.Code != http.StatusTooManyRequests || got.Header().Get("Retry-After") != "1" || got.Header().Get("X-Request-Id") != "" || !strings.Contains(got.Body.String(), tc.limitError) {
				t.Fatalf("limited response: %d %v %s", got.Code, got.Header(), got.Body.String())
			}
			malformed := callGateway(tc.handler, tc.path, `{`, id)
			if malformed.Code != http.StatusBadRequest || malformed.Header().Get("Retry-After") != "" {
				t.Fatalf("malformed response: %d %v %s", malformed.Code, malformed.Header(), malformed.Body.String())
			}
			forbidden := callGateway(tc.handler, tc.path, fmt.Sprintf(tc.body, "codex/answer"), id)
			if forbidden.Code != http.StatusForbidden || forbidden.Header().Get("Retry-After") != "" || !strings.Contains(forbidden.Body.String(), tc.forbiddenError) {
				t.Fatalf("forbidden response: %d %v %s", forbidden.Code, forbidden.Header(), forbidden.Body.String())
			}
		})
	}
	if resolveCalls.Load() != 1 || classifyCalls.Load() != 1 || answerCalls.Load() != 0 || catalogCalls.Load() != catalogBefore || requestStarts.Load() != startsBefore {
		t.Fatalf("rejected requests ran Prepare effects: resolve=%d classify=%d dispatch=%d catalog=%d starts=%d", resolveCalls.Load(), classifyCalls.Load(), answerCalls.Load(), catalogCalls.Load(), requestStarts.Load())
	}
	unblock()
	select {
	case first := <-firstDone:
		if first.Code != http.StatusOK {
			t.Fatalf("first request: %d %s", first.Code, first.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first request did not finish")
	}
	if after := callGateway(h.HandleChatCompletions, "/v1/chat/completions", fmt.Sprintf(chatBody, "qoder/answer"), id); after.Code != http.StatusOK {
		t.Fatalf("request after release: %d %s", after.Code, after.Body.String())
	}
	if classifyCalls.Load() != 1 || answerCalls.Load() != 2 || requestStarts.Load() != 2 {
		t.Fatalf("accepted counts: classify=%d dispatch=%d starts=%d", classifyCalls.Load(), answerCalls.Load(), requestStarts.Load())
	}
}

func TestKeyConcurrencyUnlimitedDoesNotCount(t *testing.T) {
	limits := &KeyInFlight{}
	identity := auth.Identity{Kind: auth.KindKey, KeyID: "key", MaxInFlight: 0}
	if !limits.acquire(identity) || !limits.acquire(identity) {
		t.Fatal("unlimited keys must not consume a slot")
	}
	console := auth.Identity{Kind: auth.KindConsole, MaxInFlight: 1}
	if !limits.acquire(console) || !limits.acquire(console) {
		t.Fatal("console traffic must not consume a slot")
	}
}

func TestKeyConcurrencySlotsArePerKey(t *testing.T) {
	limits := &KeyInFlight{}
	held := auth.Identity{Kind: auth.KindKey, KeyID: "key-a", MaxInFlight: 1}
	if !limits.acquire(held) {
		t.Fatal("first slot")
	}
	if limits.acquire(held) {
		t.Fatal("same key must stop at its cap")
	}
	other := auth.Identity{Kind: auth.KindKey, KeyID: "key-b", MaxInFlight: 1}
	if !limits.acquire(other) {
		t.Fatal("another key has its own cap")
	}
	unlimited := auth.Identity{Kind: auth.KindKey, KeyID: "key-a", MaxInFlight: 0}
	if !limits.acquire(unlimited) {
		t.Fatal("raising the cap to unlimited must not keep rejecting")
	}
	limits.release(held)
	if !limits.acquire(held) {
		t.Fatal("releasing the slot must allow the next request")
	}
}

func newKeyLimitHandler(t *testing.T, maxInFlight int, upstream http.HandlerFunc) (http.Handler, func()) {
	t.Helper()
	upstreamSrv := httptest.NewServer(upstream)
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "acct", URL: upstreamSrv.URL, Provider: "qoder", Region: "global", Runtime: "child_process", MaxInFlight: 8})
	exec := executor.NewChatExecutor(pool, "")
	exec.HTTPClient = upstreamSrv.Client()
	handler := &Handler{Executor: exec, Pool: pool, KeyLimits: &KeyInFlight{}}

	var mux http.ServeMux
	mux.HandleFunc("/v1/chat/completions", handler.HandleChatCompletions)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := auth.WithIdentity(r.Context(), auth.Identity{
			Kind: auth.KindKey, KeyID: r.Header.Get("X-Test-Key"), MaxInFlight: maxInFlight,
		})
		mux.ServeHTTP(w, r.WithContext(ctx))
	}), upstreamSrv.Close
}

func postChat(handler http.Handler, keyID string) int {
	body := bytes.NewBufferString(`{"model":"qoder/mock","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-Key", keyID)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder.Code
}
