package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type nativeRouteAdapter func(string, *translate.NativeResponsesRequest, providers.RequestOptions) (*http.Response, providers.ResolvedChat, error)

func (f nativeRouteAdapter) ResponsesStream(_ context.Context, accountID string, req *translate.NativeResponsesRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	return f(accountID, req, options)
}

type observedStreamBody struct {
	io.Reader
	closed bool
}

func (b *observedStreamBody) Close() error {
	b.closed = true
	return nil
}

type unexpectedEOFReader struct{ read bool }

func (r *unexpectedEOFReader) Read([]byte) (int, error) {
	r.read = true
	return 0, io.ErrUnexpectedEOF
}

func TestNativeResponsesStreamIgnoresReadErrorAfterTerminal(t *testing.T) {
	for _, status := range []string{"completed", "incomplete"} {
		t.Run(status, func(t *testing.T) {
			const accountID, model = "codex-pool", "model"
			pool := executor.NewPool(nil, nil)
			pool.Upsert(executor.Item{ID: accountID, Provider: "codex", Region: "global", Runtime: "in_process", Models: []string{model}, MaxInFlight: 1})
			terminalType := "response." + status
			terminal := fmt.Sprintf("event: %s\ndata: %s\n\n", terminalType, fmt.Sprintf(`{"type":%q,"response":{"status":%q,"output":[]}}`, terminalType, status))
			tail := &unexpectedEOFReader{}
			body := &observedStreamBody{Reader: io.MultiReader(strings.NewReader(terminal), tail)}
			registry := providers.NewRegistry()
			registry.Register(providers.Adapter{ID: "codex", NativeResponses: nativeRouteAdapter(func(string, *translate.NativeResponsesRequest, providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: body}, providers.ResolvedChat{}, nil
			})})
			var attempts []accounts.RequestAttempt
			ex := executor.NewChatExecutor(pool, "")
			ex.Providers = registry
			ex.OnAttempt = func(a accounts.RequestAttempt) { attempts = append(attempts, a) }
			h := &Handler{Executor: ex, Pool: pool}
			resp := callGateway(h.HandleResponses, "/v1/responses", `{"model":"codex/model","stream":true,"input":"hi"}`, auth.Identity{})
			if resp.Code != http.StatusOK || resp.Body.String() != terminal || tail.read || !body.closed {
				t.Fatalf("terminal relay: status=%d readTail=%v closed=%v body=%s", resp.Code, tail.read, body.closed, resp.Body.String())
			}
			if len(attempts) != 1 || attempts[0].AccountID != accountID || attempts[0].Status != accounts.AttemptStatusOK || attempts[0].ErrorKind != "" {
				t.Fatalf("successful terminal must not produce failure feedback: %+v", attempts)
			}
			item, _ := pool.ByID(accountID)
			if item.InFlight != 0 || !item.DownUntil.IsZero() || len(item.ModelDownUntil) != 0 || item.LastKind != "" {
				t.Fatalf("successful terminal affected account health or leaked slot: %+v", item)
			}
		})
	}
}

func TestAggregatedNativeResponsesTerminalFailureUsesActualModel(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			const accountID, firstModel, secondModel, logicalModel = "codex-pool", "primary-model", "alternate-model", "logical-model"
			pool := executor.NewPool(nil, nil)
			pool.Upsert(executor.Item{ID: accountID, Provider: "codex", Region: "global", Runtime: "in_process",
				Models: []string{firstModel, secondModel}, NativeModels: map[string]string{firstModel: "provider-primary"}, MaxInFlight: 1})
			var models, quotaRefresh []string
			var attempts []accounts.RequestAttempt
			var body *observedStreamBody
			registry := providers.NewRegistry()
			registry.Register(providers.Adapter{ID: "codex", NativeResponses: nativeRouteAdapter(func(id string, req *translate.NativeResponsesRequest, opts providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
				if id != accountID || !strings.Contains(string(req.Fields()["input"]), `"input_file"`) {
					t.Fatalf("native dispatch did not preserve input or account: %q %s", id, req.Fields()["input"])
				}
				models = append(models, opts.Model)
				source := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"status\":\"in_progress\"}}\n\n"
				if opts.Model == "provider-primary" {
					source += "event: error\ndata: {\"type\":\"error\",\"code\":\"rate_limit_exceeded\",\"message\":\"slow down\"}\n\n"
				} else {
					source += "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"status\":\"completed\",\"output\":[]}}\n\n"
				}
				body = &observedStreamBody{Reader: strings.NewReader(source)}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: body}, providers.ResolvedChat{}, nil
			})})
			ex := executor.NewChatExecutor(pool, "")
			ex.Providers = registry
			ex.OnAttempt = func(a accounts.RequestAttempt) {
				item, ok := pool.ByID(accountID)
				if !ok || item.InFlight != 1 {
					t.Errorf("attempt feedback must precede account slot release: %+v", item)
				}
				attempts = append(attempts, a)
			}
			h := &Handler{Executor: ex, Pool: pool, KeyLimits: &KeyInFlight{},
				Aggregations: testAggregationResolver(func(_ context.Context, id string, _ map[string]bool) (accounts.Aggregation, error) {
					return accounts.Aggregation{ID: id, Enabled: true, Strategy: accounts.AggregationPriority, AllowFallbacks: true, MaxAttempts: 1,
						Members: []accounts.AggregationMember{
							{Provider: "codex", Region: "global", Model: firstModel, Priority: 1, Weight: 1},
							{Provider: "codex", Region: "global", Model: secondModel, Priority: 2, Weight: 1},
						}}, nil
				}),
				AfterAccountUse: func(id, model string, aggregateFEFO bool) {
					if body == nil || !body.closed {
						t.Error("quota invalidation ran before stream body closed")
					}
					quotaRefresh = append(quotaRefresh, id+":"+model)
				},
			}
			identity := auth.Identity{Kind: auth.KindKey, KeyID: "limited", MaxInFlight: 1, ModelAggregation: true, AllowedProviders: []string{accounts.AggregationProvider}}
			input := fmt.Sprintf(`{"model":%q,"stream":%t,"input":[{"type":"input_file","file_id":"fixture"}]}`, logicalModel, stream)
			first := callGateway(h.HandleResponses, "/v1/responses", input, identity)
			if stream {
				if first.Code != http.StatusOK || strings.Count(first.Body.String(), "event: error\n") != 1 {
					t.Fatalf("stream must forward one upstream error: %d %s", first.Code, first.Body.String())
				}
			} else if first.Code != http.StatusTooManyRequests || !strings.Contains(first.Body.String(), "rate_limit_exceeded") {
				t.Fatalf("collecting response should report upstream limit: %d %s", first.Code, first.Body.String())
			}
			item, ok := pool.ByID(accountID)
			if !ok || item.InFlight != 0 || !item.DownUntil.IsZero() || !item.ModelDownUntil[firstModel].After(time.Now()) || len(item.ModelDownUntil) != 1 {
				t.Fatalf("wrong cooldown target or slot state: %+v", item)
			}
			second := callGateway(h.HandleResponses, "/v1/responses", input, identity)
			if second.Code != http.StatusOK || !strings.Contains(second.Body.String(), "resp_ok") {
				t.Fatalf("alternate member on same account should remain available: %d %s", second.Code, second.Body.String())
			}
			if !reflect.DeepEqual(models, []string{"provider-primary", secondModel}) || !reflect.DeepEqual(quotaRefresh, []string{accountID + ":" + firstModel, accountID + ":" + secondModel}) {
				t.Fatalf("dispatched models=%v; quota targets=%v", models, quotaRefresh)
			}
			if len(attempts) != 2 || attempts[0].Status != accounts.AttemptStatusError || attempts[0].ErrorKind != accounts.KindRateLimit || attempts[1].Status != accounts.AttemptStatusOK {
				t.Fatalf("want one terminal record per dispatched attempt; got %+v", attempts)
			}
		})
	}
}

func TestWorkerStreamRateLimitUsesPoolAccountNotDisplayLabel(t *testing.T) {
	const poolID, displayID, actualModel = "worker-pool", "worker-display", "actual-model"
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Qoder-Account", displayID)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"+
			"event: error\ndata: {\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"slow down\"}}\n\n")
	}))
	defer worker.Close()
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: poolID, URL: worker.URL, Provider: "qoder", Region: "global", Runtime: "child_process",
		Models: []string{actualModel}, ModelAliases: map[string]string{"alias": actualModel}, MaxInFlight: 1})
	pool.Upsert(executor.Item{ID: displayID, URL: worker.URL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{actualModel}})
	ex := executor.NewChatExecutor(pool, "")
	ex.HTTPClient = worker.Client()
	var quotaRefresh []string
	var attempts []accounts.RequestAttempt
	ex.OnAttempt = func(a accounts.RequestAttempt) { attempts = append(attempts, a) }
	h := &Handler{Executor: ex, Pool: pool, RequestedAccount: func(*http.Request) string { return poolID },
		AfterAccountUse: func(id, model string, aggregateFEFO bool) { quotaRefresh = append(quotaRefresh, id+":"+model) }}
	id := auth.Identity{Kind: auth.KindKey, KeyID: "limited"}
	response := callGateway(h.HandleResponses, "/v1/responses", `{"model":"qoder/alias","stream":true,"input":"hello"}`, id)
	if response.Code != http.StatusOK || response.Header().Get("X-CLI2API-Account") != displayID || strings.Count(response.Body.String(), "event: error\n") != 1 {
		t.Fatalf("public stream label or error changed: %d %v %s", response.Code, response.Header(), response.Body.String())
	}
	actual, _ := pool.ByID(poolID)
	display, _ := pool.ByID(displayID)
	if !actual.ModelDownUntil[actualModel].After(time.Now()) || !actual.DownUntil.IsZero() || actual.InFlight != 0 || len(display.ModelDownUntil) != 0 || !display.DownUntil.IsZero() {
		t.Fatalf("wrong feedback: actual=%+v display=%+v", actual, display)
	}
	if !reflect.DeepEqual(quotaRefresh, []string{poolID + ":" + actualModel}) {
		t.Fatalf("quota invalidation targeted %v", quotaRefresh)
	}
	if len(attempts) != 1 || attempts[0].AccountID != poolID || attempts[0].ErrorKind != accounts.KindRateLimit || attempts[0].Status != accounts.AttemptStatusError {
		t.Fatalf("unexpected attempt records: %+v", attempts)
	}
}

type disconnectedStreamWriter struct {
	*httptest.ResponseRecorder
}

func (w *disconnectedStreamWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestAnthropicStreamClientDisconnectDoesNotCoolAccount(t *testing.T) {
	const poolID, model = "worker-pool", "routed-model"
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"hi"}}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer worker.Close()
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: poolID, URL: worker.URL, Provider: "qoder", Region: "global", Runtime: "child_process",
		Models: []string{model}, MaxInFlight: 1})
	ex := executor.NewChatExecutor(pool, "")
	ex.HTTPClient = worker.Client()
	var attempts []accounts.RequestAttempt
	ex.OnAttempt = func(a accounts.RequestAttempt) { attempts = append(attempts, a) }
	h := &Handler{Executor: ex, Pool: pool, KeyLimits: &KeyInFlight{}}
	id := auth.Identity{Kind: auth.KindKey, KeyID: "limited", MaxInFlight: 1}
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"qoder/routed-model","stream":true,"messages":[{"role":"user","content":"hello"}],"max_tokens":16}`))
	h.HandleAnthropicMessages(&disconnectedStreamWriter{httptest.NewRecorder()}, r.WithContext(auth.WithIdentity(r.Context(), id)))
	if len(attempts) != 1 || attempts[0].AccountID != poolID || attempts[0].ErrorKind != accounts.KindCanceled {
		t.Fatalf("downstream disconnect should record cancellation once: %+v", attempts)
	}
	item, _ := pool.ByID(poolID)
	if item.InFlight != 0 || !item.DownUntil.IsZero() || item.LastKind != "" || len(item.ModelDownUntil) != 0 {
		t.Fatalf("downstream disconnect affected account health or leaked the account slot: %+v", item)
	}
	if !h.KeyLimits.acquire(id) {
		t.Fatal("Key slot leaked on downstream disconnect")
	}
	h.KeyLimits.release(id)
}

// cancellationStreamTail can finish the request independently of the read
// result an adapter exposes. No network scheduling is needed to exercise that ordering.
type cancellationStreamTail struct {
	reader     io.Reader
	terminal   error
	beforeRead func()
}

func (r cancellationStreamTail) Read(p []byte) (int, error) {
	if r.beforeRead != nil {
		r.beforeRead()
	}
	if r.reader != nil {
		return r.reader.Read(p)
	}
	return 0, r.terminal
}

func TestDispatchCancellationKeepsAccountFeedbackAccurate(t *testing.T) {
	nl := string(rune(10))
	frame := func(event, data string) string { return "event: " + event + nl + "data: " + data + nl + nl }
	nativeStart := frame("response.created", `{"type":"response.created"}`)
	nativeDone := frame("response.completed", `{"type":"response.completed","response":{"status":"completed","output":[]}}`)
	rateLimit := frame("error", `{"type":"error","error":{"status":429,"code":"rate_limit_exceeded","message":"slow down","retry_after":79,"failover":false}}`)
	unavailable := frame("error", `{"type":"error","error":{"status":503,"code":"temporarily_unavailable","message":"try again later","failover":false}}`)

	for _, mode := range []struct {
		name, path, request, provider, successMarker string
		handler                                      func(*Handler, http.ResponseWriter, *http.Request)
	}{
		{"chat", "/v1/chat/completions", `{"model":"qoder/model","stream":true,"messages":[{"role":"user","content":"hello"}]}`, "qoder", "data: [DONE]", (*Handler).HandleChatCompletions},
		{"messages", "/v1/messages", `{"model":"qoder/model","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`, "qoder", "event: message_stop", (*Handler).HandleAnthropicMessages},
		{"compat-responses", "/v1/responses", `{"model":"qoder/model","stream":true,"input":"hello"}`, "qoder", "event: response.completed", (*Handler).HandleResponses},
		{"native-responses", "/v1/responses", `{"model":"codex/model","stream":true,"input":"hello"}`, "codex", "event: response.completed", (*Handler).HandleResponses},
		{"native-collect", "/v1/responses", `{"model":"codex/model","stream":false,"input":"hello"}`, "codex", `"status":"completed"`, (*Handler).HandleResponses},
	} {
		start, terminal := chatStreamText, chatStreamDone
		if mode.provider == "codex" {
			start, terminal = nativeStart, nativeDone
		}
		for _, tc := range []struct {
			name, first, tail string
			err               error
			cancel            bool
			wantKind          string
		}{
			{name: "cancel-before-first-frame", err: io.EOF, cancel: true, wantKind: accounts.KindCanceled},
			{name: "cancel-at-eof", first: start, err: io.EOF, cancel: true, wantKind: accounts.KindCanceled},
			{name: "cancel-at-read-error", first: start, err: io.ErrUnexpectedEOF, cancel: true, wantKind: accounts.KindCanceled},
			{name: "cancel-with-sentinel", first: start, err: context.Canceled, cancel: true, wantKind: accounts.KindCanceled},
			{name: "eof-while-live", first: start, err: io.EOF, wantKind: accounts.KindUnavailable},
			{name: "read-error-while-live", first: start, err: io.ErrUnexpectedEOF, wantKind: accounts.KindUnavailable},
			{name: "complete-as-client-leaves", first: start, tail: terminal, cancel: true},
			{name: "provider-rate-limit-as-client-leaves", first: start, tail: rateLimit, cancel: true, wantKind: accounts.KindRateLimit},
			{name: "provider-rate-limit-before-first-frame", tail: rateLimit, cancel: true, wantKind: accounts.KindRateLimit},
			{name: "provider-unavailable-as-client-leaves", first: start, tail: unavailable, cancel: true, wantKind: accounts.KindUnavailable},
			{name: "provider-unavailable-before-first-frame", tail: unavailable, cancel: true, wantKind: accounts.KindUnavailable},
		} {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				const accountID, backupID, model = "synthetic-pool", "synthetic-backup", "model"
				pool := executor.NewPool(nil, nil)
				pool.Upsert(executor.Item{ID: accountID, Provider: mode.provider, Region: "global", Runtime: "in_process", Models: []string{model}, MaxInFlight: 1})
				// Canceled cases must not dispatch a second attempt even when a backup is ready.
				// Live transport failures exercise account feedback without retrying this fixture body.
				if tc.cancel {
					pool.Upsert(executor.Item{ID: backupID, Provider: mode.provider, Region: "global", Runtime: "in_process", Models: []string{model}, MaxInFlight: 1})
				}
				identity := auth.Identity{Kind: auth.KindKey, KeyID: "synthetic-cancel", MaxInFlight: 1}
				ctx, cancel := context.WithCancel(auth.WithIdentity(t.Context(), identity))
				defer cancel()

				tail := cancellationStreamTail{terminal: tc.err}
				if tc.tail != "" {
					tail.reader = strings.NewReader(tc.tail)
				}
				if tc.cancel {
					tail.beforeRead = cancel
				}
				body := &observedStreamBody{Reader: io.MultiReader(strings.NewReader(tc.first), tail)}
				response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: body}
				registry := providers.NewRegistry()
				if mode.provider == "codex" {
					registry.Register(providers.Adapter{ID: mode.provider, NativeResponses: nativeRouteAdapter(func(string, *translate.NativeResponsesRequest, providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
						return response, providers.ResolvedChat{}, nil
					})})
				} else {
					registry.Register(providers.Adapter{ID: mode.provider, Chat: streamRouteTestAdapter(func(context.Context, string, translate.ChatRequest) (*http.Response, error) { return response, nil })})
				}
				var attempts []accounts.RequestAttempt
				ex := executor.NewChatExecutor(pool, "")
				ex.Providers = registry
				ex.OnAttempt = func(a accounts.RequestAttempt) { attempts = append(attempts, a) }
				handler := &Handler{Executor: ex, Pool: pool, KeyLimits: &KeyInFlight{}, RequestedAccount: func(*http.Request) string { return accountID }}
				r := httptest.NewRequestWithContext(ctx, http.MethodPost, mode.path, strings.NewReader(mode.request))
				w := httptest.NewRecorder()
				func() {
					defer func() {
						if caught := recover(); caught != nil && caught != http.ErrAbortHandler {
							panic(caught)
						}
					}()
					mode.handler(handler, w, r)
				}()

				item, ok := pool.ByID(accountID)
				if !ok || item.InFlight != 0 || !body.closed || (ctx.Err() != nil) != tc.cancel {
					t.Fatalf("unexpected release or cancellation: item=%+v bodyClosed=%t ctxErr=%v", item, body.closed, ctx.Err())
				}
				if !handler.KeyLimits.acquire(identity) {
					t.Fatal("Key slot not released")
				}
				handler.KeyLimits.release(identity)
				wantStatus := accounts.AttemptStatusError
				if tc.wantKind == "" {
					wantStatus = accounts.AttemptStatusOK
					if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), mode.successMarker) {
						t.Errorf("confirmed terminal success not relayed: %d %s", w.Code, w.Body.String())
					}
				}
				if len(attempts) != 1 || attempts[0].AccountID != accountID || attempts[0].Status != wantStatus || attempts[0].ErrorKind != tc.wantKind {
					t.Errorf("expected one %s/%s attempt, got %+v", wantStatus, tc.wantKind, attempts)
				}
				switch tc.wantKind {
				case accounts.KindUnavailable:
					if item.LastKind != accounts.KindUnavailable || !item.DownUntil.After(time.Now()) {
						t.Errorf("actual truncation did not cool the account: %+v", item)
					}
				case accounts.KindRateLimit:
					if !item.ModelDownUntil[model].After(time.Now().Add(time.Minute)) || !item.DownUntil.IsZero() {
						t.Errorf("confirmed limit or retry hint lost: %+v", item)
					}
				default:
					if item.LastKind != "" || !item.DownUntil.IsZero() || len(item.ModelDownUntil) != 0 {
						t.Errorf("success/cancellation affected account health: %+v", item)
					}
				}
				if tc.first == "" || mode.name == "native-collect" {
					switch tc.wantKind {
					case accounts.KindCanceled:
						if w.Code != 499 || (mode.name != "messages" && !strings.Contains(w.Body.String(), "request_canceled")) {
							t.Errorf("canceled dispatch returned %d: %s", w.Code, w.Body.String())
						}
					case accounts.KindRateLimit:
						if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "79" {
							t.Errorf("rate-limited dispatch returned %d %v: %s", w.Code, w.Header(), w.Body.String())
						}
					case accounts.KindUnavailable:
						if tc.tail == unavailable && w.Code != http.StatusServiceUnavailable {
							t.Errorf("confirmed 503 returned %d: %s", w.Code, w.Body.String())
						}
					}
				}
			})
		}
	}
}

func TestNamedAggregationResponsesUsesSelectedMemberProtocol(t *testing.T) {
	for _, tc := range []struct {
		name        string
		stream      bool
		nativeFirst bool
	}{
		{name: "chat-selected-stream", stream: true},
		{name: "chat-selected-nonstream"},
		{name: "native-selected-stream", stream: true, nativeFirst: true},
		{name: "native-selected-nonstream", nativeFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const logicalModel = "logical-model"
			pool := executor.NewPool(nil, nil)
			pool.Upsert(executor.Item{ID: "chat-account", Provider: "workbuddy", Region: "global", Runtime: "in_process", Models: []string{"chat-model"}, MaxInFlight: 1})
			pool.Upsert(executor.Item{ID: "native-account", Provider: "codex", Region: "global", Runtime: "in_process", Models: []string{"native-model"}, MaxInFlight: 1})

			chat := &namedAggregationResponsesChat{}
			var nativeAccounts, nativeInputs, nativeMetadata, nativeModels []string
			registry := providers.NewRegistry()
			registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
			registry.Register(providers.Adapter{ID: "codex", NativeResponses: nativeRouteAdapter(func(accountID string, req *translate.NativeResponsesRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
				nativeAccounts = append(nativeAccounts, accountID)
				nativeInputs = append(nativeInputs, string(req.Fields()["input"]))
				nativeMetadata = append(nativeMetadata, string(req.Fields()["metadata"]))
				nativeModels = append(nativeModels, options.Model)
				data := fmt.Sprintf(`{"type":"response.completed","response":{"id":"native-response","status":"completed","model":%q,"output":[{"type":"message","content":[{"type":"output_text","text":"native-answer"}]}]}}`, options.Model)
				body := strings.Join([]string{"event: response.completed", "data: " + data, "", ""}, string(rune(10)))
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, providers.ResolvedChat{}, nil
			})})

			chatPriority, nativePriority := 0, 1
			if tc.nativeFirst {
				chatPriority, nativePriority = 1, 0
			}
			aggregation := accounts.Aggregation{ID: logicalModel, Enabled: true, Strategy: accounts.AggregationPriority, MaxAttempts: 1, Members: []accounts.AggregationMember{
				{Provider: "workbuddy", Region: "global", Model: "chat-model", Priority: chatPriority},
				{Provider: "codex", Region: "global", Model: "native-model", Priority: nativePriority},
			}}
			ex := executor.NewChatExecutor(pool, "")
			ex.Providers = registry
			h := &Handler{Executor: ex, Pool: pool, Aggregations: testAggregationResolver(func(_ context.Context, id string, _ map[string]bool) (accounts.Aggregation, error) {
				if id != logicalModel {
					t.Fatalf("aggregation id = %q", id)
				}
				return aggregation, nil
			})}
			identity := auth.Identity{Kind: auth.KindKey, KeyID: "native-order", ModelAggregation: true, AllowedProviders: []string{accounts.AggregationProvider}}
			input := fmt.Sprintf(`{"model":%q,"stream":%t,"input":"hello","metadata":{"fixture":"keep-me"}}`, logicalModel, tc.stream)
			response := callGateway(h.HandleResponses, "/v1/responses", input, identity)
			if response.Code != http.StatusOK {
				t.Fatalf("Responses status=%d body=%s", response.Code, response.Body.String())
			}
			if tc.nativeFirst {
				if !reflect.DeepEqual(nativeAccounts, []string{"native-account"}) || !reflect.DeepEqual(nativeModels, []string{"native-model"}) || !strings.Contains(nativeInputs[0], "hello") || !strings.Contains(nativeMetadata[0], "keep-me") {
					t.Fatalf("selected native route lost target or raw fields: accounts=%v models=%v inputs=%v metadata=%v", nativeAccounts, nativeModels, nativeInputs, nativeMetadata)
				}
				if len(chat.streamCalls)+len(chat.nonStreamCalls) != 0 || !strings.Contains(response.Body.String(), "native-answer") {
					t.Fatalf("native-selected response used compat path: chat=%+v body=%s", chat, response.Body.String())
				}
			} else {
				gotCalls := len(chat.streamCalls)
				if !tc.stream {
					gotCalls = len(chat.nonStreamCalls)
				}
				if len(nativeAccounts) != 0 || gotCalls != 1 || !strings.Contains(response.Body.String(), "compat-answer") {
					t.Fatalf("selected Chat member was bypassed: native=%v chat=%+v body=%s", nativeAccounts, chat, response.Body.String())
				}
			}
			for _, id := range []string{"chat-account", "native-account"} {
				item, ok := pool.ByID(id)
				if !ok || item.InFlight != 0 {
					t.Fatalf("account slot not released for %s: %+v", id, item)
				}
			}
		})
	}
}

type namedAggregationResponsesChat struct {
	streamCalls    []string
	nonStreamCalls []string
	nonStreamErr   error
}

func (c *namedAggregationResponsesChat) ChatNonStream(_ context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	c.nonStreamCalls = append(c.nonStreamCalls, accountID+":"+req.Model)
	if c.nonStreamErr != nil {
		return providers.ChatOutcome{}, c.nonStreamErr
	}
	return providers.ChatOutcome{Model: req.Model, Content: "compat-answer", FinishReason: "stop", PromptTokens: 1, CompletionTokens: 1}, nil
}

func (c *namedAggregationResponsesChat) ChatStream(_ context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	c.streamCalls = append(c.streamCalls, accountID+":"+req.Model)
	body := strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"compat-answer"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		"data: [DONE]",
	}, string(rune(10))+string(rune(10)))
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, providers.ResolvedChat{}, nil
}

func TestNamedAggregationNativeToolFailureDoesNotFallback(t *testing.T) {
	const logicalModel = "logical-model"
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "chat-account", Provider: "workbuddy", Region: "global", Runtime: "in_process", Models: []string{"chat-model"}, MaxInFlight: 1})
	pool.Upsert(executor.Item{ID: "native-account", Provider: "codex", Region: "global", Runtime: "in_process", Models: []string{"native-model"}, MaxInFlight: 1})

	chat := &namedAggregationResponsesChat{}
	var nativeAccounts []string
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
	registry.Register(providers.Adapter{ID: "codex", NativeResponses: nativeRouteAdapter(func(accountID string, req *translate.NativeResponsesRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
		nativeAccounts = append(nativeAccounts, accountID)
		frames := []string{
			`event: response.output_item.done`,
			`data: {"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"read_file","arguments":"{\"path\":"}}`,
			``,
			`event: response.completed`,
			`data: {"type":"response.completed","response":{"id":"native-response","status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"README.md\"}"}]}}`,
			``,
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(strings.Join(frames, "\n"))),
		}, providers.ResolvedChat{}, nil
	})})

	aggregation := accounts.Aggregation{ID: logicalModel, Enabled: true, Strategy: accounts.AggregationPriority, MaxAttempts: 2, Members: []accounts.AggregationMember{
		{Provider: "codex", Region: "global", Model: "native-model", Priority: 0},
		{Provider: "workbuddy", Region: "global", Model: "chat-model", Priority: 1},
	}}
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	h := &Handler{Executor: ex, Pool: pool, Aggregations: testAggregationResolver(func(_ context.Context, id string, _ map[string]bool) (accounts.Aggregation, error) {
		return aggregation, nil
	})}
	identity := auth.Identity{Kind: auth.KindKey, KeyID: "native-tool-failure", ModelAggregation: true, AllowedProviders: []string{accounts.AggregationProvider}}
	input := fmt.Sprintf(`{"model":%q,"stream":true,"input":"hello","tools":[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}]}`, logicalModel)
	response := callGateway(h.HandleResponses, "/v1/responses", input, identity)
	if response.Code != http.StatusOK {
		t.Fatalf("Responses status=%d body=%s", response.Code, response.Body.String())
	}
	if !reflect.DeepEqual(nativeAccounts, []string{"native-account"}) {
		t.Fatalf("native member calls=%v", nativeAccounts)
	}
	if len(chat.streamCalls)+len(chat.nonStreamCalls) != 0 {
		t.Fatalf("tool validation failure fell back to another member: chat=%+v", chat)
	}
	body := response.Body.String()
	if !strings.Contains(body, "event: error") || strings.Contains(body, "response.completed") {
		t.Fatalf("native failure was not a single sanitized terminal: %s", body)
	}
	for _, id := range []string{"chat-account", "native-account"} {
		item, ok := pool.ByID(id)
		if !ok || item.InFlight != 0 {
			t.Fatalf("account slot not released for %s: %+v", id, item)
		}
	}
}

func TestNamedAggregationResponsesCompatMemberValidatesTools(t *testing.T) {
	const logicalModel = "logical-model"
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "chat-account", Provider: "workbuddy", Region: "global", Runtime: "in_process", Models: []string{"chat-model"}, MaxInFlight: 1})
	chat := &toolResponsesChat{}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
	aggregation := accounts.Aggregation{ID: logicalModel, Enabled: true, Strategy: accounts.AggregationPriority, MaxAttempts: 1, Members: []accounts.AggregationMember{
		{Provider: "workbuddy", Region: "global", Model: "chat-model", Priority: 0},
	}}
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	h := &Handler{Executor: ex, Pool: pool, Aggregations: testAggregationResolver(func(_ context.Context, id string, _ map[string]bool) (accounts.Aggregation, error) {
		if id != logicalModel {
			t.Fatalf("aggregation id = %q", id)
		}
		return aggregation, nil
	})}
	identity := auth.Identity{Kind: auth.KindKey, KeyID: "compat-tools", ModelAggregation: true, AllowedProviders: []string{accounts.AggregationProvider}}
	input := `{"model":"logical-model","input":"hello","tools":[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],"tool_choice":"required"}`
	response := callGateway(h.HandleResponses, "/v1/responses", input, identity)
	if response.Code != http.StatusOK {
		t.Fatalf("compat Responses tool status=%d body=%s", response.Code, response.Body.String())
	}
	if len(chat.nonStreamCalls) != 1 {
		t.Fatalf("compat member calls=%+v", chat)
	}
	body := response.Body.String()
	if !strings.Contains(body, `"type":"function_call"`) || !strings.Contains(body, `"name":"read_file"`) || !strings.Contains(body, `"call_id":"call_1"`) {
		t.Fatalf("compat Responses tool output missing: %s", body)
	}
	if !strings.Contains(body, `"arguments":"{\"path\":\"README.md\"}"`) {
		t.Fatalf("compat Responses tool arguments missing: %s", body)
	}
}

type toolResponsesChat struct {
	nonStreamCalls []string
}

func (c *toolResponsesChat) ChatNonStream(_ context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	c.nonStreamCalls = append(c.nonStreamCalls, accountID+":"+req.Model)
	if len(req.Tools) == 0 || string(req.ToolChoice) != `"required"` {
		return providers.ChatOutcome{}, fmt.Errorf("tool contract was lost before the Chat member: tools=%s choice=%s", req.Tools, req.ToolChoice)
	}
	return providers.ChatOutcome{
		Model: req.Model, FinishReason: "tool_calls",
		ToolCalls: json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"README.md\"}"}}]`),
	}, nil
}

func (c *toolResponsesChat) ChatStream(_ context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	return nil, providers.ResolvedChat{}, fmt.Errorf("unexpected stream for non-stream request")
}

func TestNamedAggregationIncompatibleResponsesKeepsNativeHardFilterAndBudget(t *testing.T) {
	const logicalModel = "logical-model"
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "chat-account", Provider: "workbuddy", Region: "global", Runtime: "in_process", Models: []string{"chat-model"}, MaxInFlight: 1})
	pool.Upsert(executor.Item{ID: "native-a", Provider: "codex", Region: "global", Runtime: "in_process", Models: []string{"native-a-model"}, MaxInFlight: 1})
	pool.Upsert(executor.Item{ID: "native-b", Provider: "codex", Region: "global", Runtime: "in_process", Models: []string{"native-b-model"}, MaxInFlight: 1})
	chat := &namedAggregationResponsesChat{}
	var nativeAccounts, nativeModels, nativeInputs []string
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
	registry.Register(providers.Adapter{ID: "codex", NativeResponses: nativeRouteAdapter(func(accountID string, req *translate.NativeResponsesRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
		nativeAccounts = append(nativeAccounts, accountID)
		nativeModels = append(nativeModels, options.Model)
		nativeInputs = append(nativeInputs, string(req.Fields()["input"]))
		var body string
		if accountID == "native-a" {
			body = strings.Join([]string{
				"event: response.failed",
				`data: {"type":"response.failed","response":{"status":"failed","error":{"status_code":429,"code":"rate_limit_exceeded","message":"limited"}}}`,
				"",
				"",
			}, string(rune(10)))
		} else {
			body = strings.Join([]string{
				"event: response.completed",
				`data: {"type":"response.completed","response":{"id":"native-ok","status":"completed","model":"native-b-model","output":[]}}`,
				"",
				"",
			}, string(rune(10)))
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, providers.ResolvedChat{}, nil
	})})
	aggregation := accounts.Aggregation{ID: logicalModel, Enabled: true, Strategy: accounts.AggregationPriority, AllowFallbacks: true, MaxAttempts: 2, Members: []accounts.AggregationMember{
		{Provider: "workbuddy", Region: "global", Model: "chat-model", Priority: 0},
		{Provider: "codex", Region: "global", Model: "native-a-model", Priority: 1},
		{Provider: "codex", Region: "global", Model: "native-b-model", Priority: 2},
	}}
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	var attempts []accounts.RequestAttempt
	ex.OnAttempt = func(attempt accounts.RequestAttempt) { attempts = append(attempts, attempt) }
	h := &Handler{Executor: ex, Pool: pool, Aggregations: testAggregationResolver(func(_ context.Context, id string, _ map[string]bool) (accounts.Aggregation, error) {
		if id != logicalModel {
			t.Fatalf("aggregation id = %q", id)
		}
		return aggregation, nil
	})}
	identity := auth.Identity{Kind: auth.KindKey, KeyID: "native-only", ModelAggregation: true, AllowedProviders: []string{accounts.AggregationProvider}}
	response := callGateway(h.HandleResponses, "/v1/responses", `{"model":"logical-model","input":[{"type":"input_file","file_id":"fixture"}]}`, identity)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "native-ok") {
		t.Fatalf("incompatible response=%d %s", response.Code, response.Body.String())
	}
	if !reflect.DeepEqual(nativeAccounts, []string{"native-a", "native-b"}) || !reflect.DeepEqual(nativeModels, []string{"native-a-model", "native-b-model"}) {
		t.Fatalf("native failover targets=%v models=%v", nativeAccounts, nativeModels)
	}
	if !strings.Contains(nativeInputs[0], "input_file") || len(chat.streamCalls)+len(chat.nonStreamCalls) != 0 {
		t.Fatalf("incompatible request lost raw fields or downgraded: inputs=%v chat=%+v", nativeInputs, chat)
	}
	if len(attempts) != 2 || attempts[0].AccountID != "native-a" || attempts[0].ErrorKind != accounts.KindRateLimit || attempts[1].AccountID != "native-b" || attempts[1].Status != accounts.AttemptStatusOK {
		t.Fatalf("native failover did not preserve one shared attempt budget: %+v", attempts)
	}
	first, _ := pool.ByID("native-a")
	if first.InFlight != 0 || !first.ModelDownUntil["native-a-model"].After(time.Now()) {
		t.Fatalf("native rate-limit feedback or slot state incorrect: %+v", first)
	}
	for _, id := range []string{"chat-account", "native-b"} {
		item, ok := pool.ByID(id)
		if !ok || item.InFlight != 0 || !item.DownUntil.IsZero() {
			t.Fatalf("slot/health unexpectedly changed for %s: %+v", id, item)
		}
	}
}

func TestNamedAggregationCompatibleResponsesSharesAttemptBudget(t *testing.T) {
	const logicalModel = "logical-model"
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "chat-account", Provider: "workbuddy", Region: "global", Runtime: "in_process", Models: []string{"chat-model"}, MaxInFlight: 1})
	pool.Upsert(executor.Item{ID: "native-account", Provider: "codex", Region: "global", Runtime: "in_process", Models: []string{"native-model"}, MaxInFlight: 1})
	chat := &namedAggregationResponsesChat{nonStreamErr: &providers.Error{Kind: accounts.KindRateLimit, Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded", Message: "busy"}}
	var nativeAccounts []string
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: chat})
	registry.Register(providers.Adapter{ID: "codex", NativeResponses: nativeRouteAdapter(func(accountID string, req *translate.NativeResponsesRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
		nativeAccounts = append(nativeAccounts, accountID)
		if !strings.Contains(string(req.Fields()["input"]), "hello") || options.Model != "native-model" {
			t.Errorf("native failover lost request or target: input=%s model=%s", req.Fields()["input"], options.Model)
		}
		body := strings.Join([]string{
			"event: response.completed",
			`data: {"type":"response.completed","response":{"id":"native-after-chat","status":"completed","model":"native-model","output":[]}}`,
			"",
			"",
		}, string(rune(10)))
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, providers.ResolvedChat{}, nil
	})})
	aggregation := accounts.Aggregation{ID: logicalModel, Enabled: true, Strategy: accounts.AggregationPriority, AllowFallbacks: true, MaxAttempts: 2, Members: []accounts.AggregationMember{
		{Provider: "workbuddy", Region: "global", Model: "chat-model", Priority: 0},
		{Provider: "codex", Region: "global", Model: "native-model", Priority: 1},
	}}
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	var attempts []accounts.RequestAttempt
	ex.OnAttempt = func(attempt accounts.RequestAttempt) { attempts = append(attempts, attempt) }
	h := &Handler{Executor: ex, Pool: pool, Aggregations: testAggregationResolver(func(_ context.Context, id string, _ map[string]bool) (accounts.Aggregation, error) {
		if id != logicalModel {
			t.Fatalf("aggregation id = %q", id)
		}
		return aggregation, nil
	})}
	identity := auth.Identity{Kind: auth.KindKey, KeyID: "compatible-failover", ModelAggregation: true, AllowedProviders: []string{accounts.AggregationProvider}}
	response := callGateway(h.HandleResponses, "/v1/responses", `{"model":"logical-model","input":"hello"}`, identity)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "native-after-chat") {
		t.Fatalf("compatible failover response=%d %s", response.Code, response.Body.String())
	}
	if !reflect.DeepEqual(chat.nonStreamCalls, []string{"chat-account:chat-model"}) || len(chat.streamCalls) != 0 || !reflect.DeepEqual(nativeAccounts, []string{"native-account"}) {
		t.Fatalf("selected Chat failure did not share group failover: chat=%+v native=%v", chat, nativeAccounts)
	}
	if len(attempts) != 2 || attempts[0].AttemptIndex != 0 || attempts[0].AccountID != "chat-account" || attempts[0].Status != accounts.AttemptStatusFailover || attempts[0].ErrorKind != accounts.KindRateLimit || attempts[1].AttemptIndex != 1 || attempts[1].AccountID != "native-account" || attempts[1].Status != accounts.AttemptStatusOK {
		t.Fatalf("attempt budget/target sequence = %+v", attempts)
	}
	for _, id := range []string{"chat-account", "native-account"} {
		item, ok := pool.ByID(id)
		if !ok || item.InFlight != 0 {
			t.Fatalf("slot not released for %s: %+v", id, item)
		}
	}
}

func TestNativeResponsesTwoRoundToolTurn(t *testing.T) {
	const accountID, model = "codex-two-round", "model"
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: accountID, Provider: "codex", Region: "global", Runtime: "in_process", Models: []string{model}, MaxInFlight: 1})
	var inputs []string
	fake := nativeRouteAdapter(func(_ string, req *translate.NativeResponsesRequest, _ providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
		input := string(req.Fields()["input"])
		inputs = append(inputs, input)
		if strings.Contains(input, `"function_call_output"`) {
			body := "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_2\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"done\"}]}]}}\n\n"
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, providers.ResolvedChat{}, nil
		}
		body := strings.Join([]string{
			`event: response.output_item.done`,
			`data: {"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"README.md\"}"}}`,
			``,
			`event: response.completed`,
			`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"README.md\"}"}]}}`,
			``,
		}, "\n")
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, providers.ResolvedChat{}, nil
	})
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "codex", NativeResponses: fake})
	var attempts []accounts.RequestAttempt
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.OnAttempt = func(a accounts.RequestAttempt) { attempts = append(attempts, a) }
	h := &Handler{Executor: ex, Pool: pool}
	identity := auth.Identity{Kind: auth.KindKey, KeyID: "two-round", AllowedProviders: []string{"codex"}}
	tools := `,"tools":[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}]`
	firstBody := `{"model":"codex/model","stream":true,"input":"hi"` + tools + `}`
	first := callGateway(h.HandleResponses, "/v1/responses", firstBody, identity)
	if first.Code != http.StatusOK {
		t.Fatalf("first status=%d body=%s", first.Code, first.Body.String())
	}
	var callID string
	for _, frame := range parseClientSSE(first.Body.String()) {
		var event struct {
			Item struct {
				CallID string `json:"call_id"`
			} `json:"item"`
		}
		if json.Unmarshal([]byte(frame.Data), &event) == nil && event.Item.CallID != "" {
			callID = event.Item.CallID
		}
	}
	if callID == "" {
		t.Fatalf("first round delivered no call id: %s", first.Body.String())
	}
	secondInput := fmt.Sprintf(`[{"role":"user","content":"hi"},{"type":"function_call_output","call_id":%q,"output":"ok"}]`, callID)
	secondBody := `{"model":"codex/model","stream":true,"input":` + secondInput + tools + `}`
	second := callGateway(h.HandleResponses, "/v1/responses", secondBody, identity)
	if second.Code != http.StatusOK {
		t.Fatalf("second status=%d body=%s", second.Code, second.Body.String())
	}
	if !strings.Contains(second.Body.String(), "response.completed") || !strings.Contains(second.Body.String(), "done") {
		t.Fatalf("second round did not complete: %s", second.Body.String())
	}
	if len(inputs) != 2 || !strings.Contains(inputs[0], "hi") || !strings.Contains(inputs[1], callID) || !strings.Contains(inputs[1], "function_call_output") {
		t.Fatalf("adapter inputs=%q", inputs)
	}
	if len(attempts) != 2 || attempts[0].Status != accounts.AttemptStatusOK || attempts[1].Status != accounts.AttemptStatusOK {
		t.Fatalf("attempts=%+v", attempts)
	}
	item, _ := pool.ByID(accountID)
	if item.InFlight != 0 {
		t.Fatalf("slot leaked after two rounds: %+v", item)
	}
}
