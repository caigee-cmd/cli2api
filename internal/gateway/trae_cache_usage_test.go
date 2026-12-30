package gateway

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	applogs "github.com/caigee-cmd/cli2api/internal/logs"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

const traeEnrichedSSE = "data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n" +
	"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
	"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":10,\"total_tokens\":110,\"cache_read_tokens\":64,\"cache_write_tokens\":4,\"prompt_cache_hit_tokens\":64,\"prompt_tokens_details\":{\"cached_tokens\":64},\"source\":\"trae_session_usage\"}}\n\n" +
	"data: [DONE]\n\n"

func runCacheUsageGateway(t *testing.T, adapter providers.Adapter, providerID, path, body string, recorder *applogs.RequestRecorder) *httptest.ResponseRecorder {
	t.Helper()
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "p1", Provider: providerID, Region: "cn", Runtime: string(providers.RuntimeInProcess), Models: []string{"m"}})
	if adapter.ID == "" {
		adapter.ID = providerID
	}
	registry := providers.NewRegistry()
	registry.Register(adapter)
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.StreamFirstByte = 2 * time.Second
	ex.StreamIdle = 2 * time.Second
	ex.NonStreamTimeout = 2 * time.Second
	crossPool := new(atomic.Bool)
	crossPool.Store(true)
	h := &Handler{Executor: ex, Pool: pool, CrossProviderPool: crossPool, Recorder: recorder}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", h.HandleChatCompletions)
	mux.HandleFunc("/v1/messages", h.HandleAnthropicMessages)
	mux.HandleFunc("/v1/responses", h.HandleResponses)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func latestCacheUsageLog(t *testing.T, store *recordingRequestStore) accounts.RequestLog {
	t.Helper()
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.updates) == 0 {
		t.Fatal("no request log updates recorded")
	}
	return store.updates[len(store.updates)-1]
}

func TestGatewayTraeSessionUsageReachesStreamClientsAndLogs(t *testing.T) {
	adapter := providers.Adapter{ID: "trae", Chat: &matrixProvider{streamBody: traeEnrichedSSE}}
	cases := []struct {
		name     string
		path     string
		body     string
		wantBody []string
	}{
		{
			name: "openai chat", path: "/v1/chat/completions",
			body: `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			wantBody: []string{
				`"cache_read_tokens":64`, `"cache_write_tokens":4`,
				`"cached_tokens":64`, `"source":"trae_session_usage"`,
			},
		},
		{
			name: "anthropic messages", path: "/v1/messages",
			body: `{"model":"m","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			wantBody: []string{
				`"cache_read_input_tokens":64`, `"cache_creation_input_tokens":4`,
				`"input_tokens":32`, `"output_tokens":10`,
			},
		},
		{
			name: "responses", path: "/v1/responses",
			body: `{"model":"m","input":"hi","stream":true}`,
			wantBody: []string{
				`response.completed`, `"cached_tokens":64`, `"cache_write_tokens":4`,
				`"input_tokens":100`, `"output_tokens":10`,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &recordingRequestStore{}
			recorder := applogs.NewRequestRecorder(store)
			rec := runCacheUsageGateway(t, adapter, "trae", tc.path, tc.body, recorder)
			recorder.Close()
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			raw := rec.Body.String()
			for _, want := range tc.wantBody {
				if !strings.Contains(raw, want) {
					t.Fatalf("stream missing %q: %s", want, raw)
				}
			}
			log := latestCacheUsageLog(t, store)
			if log.UsageSource != "trae_session_usage" {
				t.Fatalf("log usage source = %q, want trae_session_usage", log.UsageSource)
			}
			if log.PromptTokens == nil || *log.PromptTokens != 100 || log.CompletionTokens == nil || *log.CompletionTokens != 10 {
				t.Fatalf("log tokens = %v/%v", log.PromptTokens, log.CompletionTokens)
			}
			if log.CacheReadTokens == nil || *log.CacheReadTokens != 64 || log.CacheWriteTokens == nil || *log.CacheWriteTokens != 4 {
				t.Fatalf("log cache = %v/%v", log.CacheReadTokens, log.CacheWriteTokens)
			}
		})
	}
}

func TestGatewayTraeSessionUsageReachesNonStreamClientsAndLogs(t *testing.T) {
	cacheRead, cacheWrite := 64, 4
	outcome := providers.ChatOutcome{
		Model: "m", Content: "answer", FinishReason: "stop",
		PromptTokens: 100, CompletionTokens: 10,
		CacheReadTokens: &cacheRead, CacheWriteTokens: &cacheWrite,
		UsageSource: "trae_session_usage",
	}
	adapter := providers.Adapter{ID: "trae", Chat: &matrixProvider{outcome: outcome}}
	cases := []struct {
		name     string
		path     string
		body     string
		wantBody []string
	}{
		{
			name: "openai chat", path: "/v1/chat/completions",
			body: `{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`,
			wantBody: []string{
				`"cache_read_tokens":64`, `"cache_write_tokens":4`,
				`"cached_tokens":64`, `"source":"trae_session_usage"`,
			},
		},
		{
			name: "anthropic messages", path: "/v1/messages",
			body: `{"model":"m","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`,
			wantBody: []string{
				`"cache_read_input_tokens":64`, `"cache_creation_input_tokens":4`,
				`"input_tokens":32`, `"output_tokens":10`,
			},
		},
		{
			name: "responses", path: "/v1/responses",
			body: `{"model":"m","input":"hi","stream":false}`,
			wantBody: []string{
				`"cached_tokens":64`, `"cache_write_tokens":4`,
				`"input_tokens":100`, `"output_tokens":10`,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &recordingRequestStore{}
			recorder := applogs.NewRequestRecorder(store)
			rec := runCacheUsageGateway(t, adapter, "trae", tc.path, tc.body, recorder)
			recorder.Close()
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			raw := rec.Body.String()
			for _, want := range tc.wantBody {
				if !strings.Contains(raw, want) {
					t.Fatalf("response missing %q: %s", want, raw)
				}
			}
			log := latestCacheUsageLog(t, store)
			if log.UsageSource != "trae_session_usage" {
				t.Fatalf("log usage source = %q, want trae_session_usage", log.UsageSource)
			}
			if log.CacheReadTokens == nil || *log.CacheReadTokens != 64 || log.CacheWriteTokens == nil || *log.CacheWriteTokens != 4 {
				t.Fatalf("log cache = %v/%v", log.CacheReadTokens, log.CacheWriteTokens)
			}
		})
	}
}

type networkStreamProvider struct {
	upstreamURL string
}

func (p *networkStreamProvider) ChatNonStream(context.Context, string, translate.ChatRequest) (providers.ChatOutcome, error) {
	return providers.ChatOutcome{}, providers.ErrUnsupported
}

func (p *networkStreamProvider) ChatStream(ctx context.Context, _ string, _ translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.upstreamURL+"/chat", strings.NewReader(`{}`))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	return resp, providers.ResolvedChat{}, nil
}

func TestGatewayNonTraeStreamDoesNotCallTraeBilling(t *testing.T) {
	var mu sync.Mutex
	paths := map[string]int{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths[r.URL.Path]++
		mu.Unlock()
		if r.URL.Path != "/chat" {
			t.Fatalf("unexpected upstream path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n" +
			"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2,\"cache_read_tokens\":0}}\n\n" +
			"data: [DONE]\n\n"))
	}))
	defer upstream.Close()

	adapter := providers.Adapter{ID: "workbuddy", Chat: &networkStreamProvider{upstreamURL: upstream.URL}}
	store := &recordingRequestStore{}
	recorder := applogs.NewRequestRecorder(store)
	rec := runCacheUsageGateway(t, adapter, "workbuddy", "/v1/chat/completions",
		`{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`, recorder)
	recorder.Close()
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if paths["/chat"] != 1 || len(paths) != 1 {
		t.Fatalf("upstream paths = %v, want only /chat", paths)
	}
	if paths["/api/v1/commercial/get_session_usage"] != 0 {
		t.Fatalf("non-Trae provider triggered Trae billing: %v", paths)
	}
	log := latestCacheUsageLog(t, store)
	if log.UsageSource != "upstream" {
		t.Fatalf("non-Trae usage source = %q, want upstream", log.UsageSource)
	}
	if log.CacheReadTokens == nil || *log.CacheReadTokens != 0 {
		t.Fatalf("non-Trae cache read = %v, want 0", log.CacheReadTokens)
	}
}

func TestGatewayStreamLogsOutputTokenLimit(t *testing.T) {
	var stderr bytes.Buffer
	original := log.Writer()
	log.SetOutput(&stderr)
	t.Cleanup(func() { log.SetOutput(original) })

	diagnostics := make(chan accounts.RequestStreamDiagnostic, 1)
	recorder := applogs.NewRequestRecorder(&recordingRequestStore{diagnostics: diagnostics})
	adapter := providers.Adapter{Chat: &matrixProvider{
		streamBody: strings.Replace(matrixOpenAISSE, `"finish_reason":"stop"`, `"finish_reason":"length"`, 1),
		streamResolved: providers.ResolvedChat{
			OutputTokenLimit: &providers.OutputTokenLimit{Requested: 8192, Catalog: 4096, Sent: 4096},
		},
	}}
	rec := runCacheUsageGateway(t, adapter, "workbuddy", "/v1/chat/completions",
		`{"model":"m","stream":true,"max_tokens":8192,"messages":[{"role":"user","content":"hi"}]}`, recorder)
	recorder.Close()
	log.SetOutput(original)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"finish_reason":"length"`) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	want := "requested_max_output_tokens=8192 catalog_max_output_tokens=4096 sent_max_output_tokens=4096 completion_tokens=4"
	if !strings.Contains(stderr.String(), want) {
		t.Fatalf("stream diagnostic missing %q: %s", want, stderr.String())
	}
	select {
	case diagnostic := <-diagnostics:
		if diagnostic.FinishReason != "length" ||
			derefInt(diagnostic.RequestedMaxOutputTokens) != 8192 ||
			derefInt(diagnostic.CatalogMaxOutputTokens) != 4096 ||
			derefInt(diagnostic.SentMaxOutputTokens) != 4096 {
			t.Fatalf("unexpected output limit diagnostic: %+v", diagnostic)
		}
	default:
		t.Fatal("missing stream diagnostic")
	}
}
