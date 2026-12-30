package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	applogs "github.com/caigee-cmd/cli2api/internal/logs"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

type endpointEmbeddingsTestProvider struct {
	mu       sync.Mutex
	calls    int
	captured providers.EmbeddingsRequest
	response providers.EmbeddingsResponse
	err      error
}

func (p *endpointEmbeddingsTestProvider) Embed(_ context.Context, _ string, req providers.EmbeddingsRequest, _ providers.RequestOptions) (providers.EmbeddingsResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	p.captured = req
	return p.response, p.err
}

func (p *endpointEmbeddingsTestProvider) snapshot() (int, providers.EmbeddingsRequest) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls, p.captured
}

type endpointGeminiTestProvider struct {
	mu              sync.Mutex
	nonStreamCalls  int
	streamCalls     int
	captured        providers.GeminiRequest
	response        providers.GeminiResponse
	streamResponses []providers.GeminiResponse
	err             error
}

func (p *endpointGeminiTestProvider) GenerateContent(_ context.Context, _ string, req providers.GeminiRequest, _ providers.RequestOptions) (providers.GeminiResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.nonStreamCalls++
	p.captured = req
	return p.response, p.err
}

func (p *endpointGeminiTestProvider) StreamGenerateContent(_ context.Context, _ string, req providers.GeminiRequest, _ providers.RequestOptions) (providers.GeminiStream, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.streamCalls++
	p.captured = req
	if p.err != nil {
		return nil, p.err
	}
	return &endpointGeminiTestStream{responses: append([]providers.GeminiResponse(nil), p.streamResponses...)}, nil
}

func (p *endpointGeminiTestProvider) calls() (nonStream, stream int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.nonStreamCalls, p.streamCalls
}

func (p *endpointGeminiTestProvider) lastRequest() providers.GeminiRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.captured
}

type endpointGeminiTestStream struct {
	responses []providers.GeminiResponse
	index     int
	closed    bool
}

func (s *endpointGeminiTestStream) Next(context.Context) (providers.GeminiResponse, error) {
	if s.index >= len(s.responses) {
		return providers.GeminiResponse{}, io.EOF
	}
	response := s.responses[s.index]
	s.index++
	return response, nil
}

func (s *endpointGeminiTestStream) Close() error {
	s.closed = true
	return nil
}

func newEndpointCapabilityHandler(t *testing.T, providerID, model string, adapter providers.Adapter) *Handler {
	t.Helper()
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{
		ID:       "acct-1",
		Provider: providerID,
		Region:   "global",
		Runtime:  string(providers.RuntimeInProcess),
		Models:   []string{model},
	})
	registry := providers.NewRegistry()
	registry.Register(adapter)
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.NonStreamTimeout = 2 * time.Second
	ex.StreamFirstByte = 2 * time.Second
	ex.StreamIdle = 2 * time.Second
	crossPool := new(atomic.Bool)
	crossPool.Store(true)
	return &Handler{Executor: ex, Pool: pool, CrossProviderPool: crossPool}
}

func TestHandleEmbeddingsRoutesToEmbeddingsProvider(t *testing.T) {
	provider := &endpointEmbeddingsTestProvider{response: providers.EmbeddingsResponse{
		Model: "text-embedding-3-small",
		Data: []providers.EmbeddingData{
			{Index: 0, Vector: []float64{1.5, -2}},
			{Index: 1, Vector: []float64{3, 4}},
		},
		Usage: providers.EmbeddingsUsage{PromptTokens: 7, TotalTokens: 7},
	}}
	h := newEndpointCapabilityHandler(t, "testembed", "text-embedding-3-small", providers.Adapter{ID: "testembed", Embeddings: provider})
	body := `{"model":"text-embedding-3-small","input":["one","two"],"encoding_format":"float","dimensions":2,"user":"u"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.HandleEmbeddings(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload EmbeddingsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Object != "list" || len(payload.Data) != 2 || payload.Usage.PromptTokens != 7 || payload.Usage.TotalTokens != 7 {
		t.Fatalf("payload=%+v", payload)
	}
	first, _ := payload.Data[0].Embedding.([]any)
	if len(first) != 2 || first[0] != float64(1.5) {
		t.Fatalf("first embedding=%v", payload.Data[0].Embedding)
	}
	calls, captured := provider.snapshot()
	if calls != 1 || captured.Model != "text-embedding-3-small" || len(captured.Inputs) != 2 || captured.Inputs[0].Text != "one" || captured.EncodingFormat != "float" || captured.Dimensions == nil || *captured.Dimensions != 2 || captured.User != "u" || len(captured.Raw) == 0 {
		t.Fatalf("calls=%d captured=%+v", calls, captured)
	}
}

func TestHandleEmbeddingsBase64AndFailClosed(t *testing.T) {
	provider := &endpointEmbeddingsTestProvider{response: providers.EmbeddingsResponse{
		Data: []providers.EmbeddingData{{Index: 0, Vector: []float64{1, 2}}},
	}}
	h := newEndpointCapabilityHandler(t, "testembed", "m", providers.Adapter{ID: "testembed", Embeddings: provider})
	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"m","input":"hello","encoding_format":"base64"}`))
	rec := httptest.NewRecorder()
	h.HandleEmbeddings(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("base64 status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload EmbeddingsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if _, ok := payload.Data[0].Embedding.(string); !ok {
		t.Fatalf("base64 embedding type=%T", payload.Data[0].Embedding)
	}

	// No adapter declares embeddings: standard unsupported_capability, not chat fallback.
	noCapability := newEndpointCapabilityHandler(t, "testchat", "m", providers.Adapter{ID: "testchat"})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"m","input":"hello"}`))
	noCapability.HandleEmbeddings(rec, req)
	if rec.Code != http.StatusNotImplemented || !strings.Contains(rec.Body.String(), `"code":"unsupported_capability"`) {
		t.Fatalf("unsupported status=%d body=%s", rec.Code, rec.Body.String())
	}

	bad := &endpointEmbeddingsTestProvider{response: providers.EmbeddingsResponse{Data: []providers.EmbeddingData{{Index: 0, Vector: []float64{1}}}}}
	h = newEndpointCapabilityHandler(t, "testembed", "m", providers.Adapter{ID: "testembed", Embeddings: bad})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"m","input":["one","two"]}`))
	h.HandleEmbeddings(rec, req)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"code":"invalid_upstream_response"`) {
		t.Fatalf("invalid upstream status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestHandleGeminiGenerateContentUsesIndependentProviderIR(t *testing.T) {
	provider := &endpointGeminiTestProvider{response: providers.GeminiResponse{
		ModelVersion: "gemini-test",
		Candidates: []providers.GeminiCandidate{{
			Index:        0,
			Content:      providers.GeminiContent{Role: "model", Parts: []providers.GeminiPart{{Text: "gemini reply"}}},
			FinishReason: "STOP",
		}},
		UsageMetadata: providers.GeminiUsageMetadata{PromptTokenCount: 4, CandidatesTokenCount: 3, TotalTokenCount: 7},
	}}
	h := newEndpointCapabilityHandler(t, "testgemini", "gemini-test", providers.Adapter{ID: "testgemini", Gemini: provider})
	body := `{
		"systemInstruction":{"parts":[{"text":"be brief"}]},
		"contents":[
			{"role":"user","parts":[{"text":"hello"}]},
			{"role":"model","parts":[{"text":"prior"}]},
			{"role":"user","parts":[{"text":"next"}]}
		],
		"generationConfig":{"temperature":0.2,"maxOutputTokens":32,"stopSequences":["END"]}
	}`
	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-test:generateContent", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.Identity{Kind: auth.KindKey, KeyID: "key-1", MaxInFlight: 1}))
	rec := httptest.NewRecorder()
	h.HandleGeminiGenerateContent(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if nonStream, stream := provider.calls(); nonStream != 1 || stream != 0 {
		t.Fatalf("provider calls nonStream=%d stream=%d", nonStream, stream)
	}
	captured := provider.lastRequest()
	if captured.Model != "gemini-test" || len(captured.Contents) != 3 || captured.SystemInstruction == nil || len(captured.Raw) == 0 {
		t.Fatalf("captured=%+v", captured)
	}
	if captured.GenerationConfig == nil || captured.GenerationConfig.Temperature == nil || *captured.GenerationConfig.Temperature != 0.2 || captured.GenerationConfig.MaxOutputTokens == nil || *captured.GenerationConfig.MaxOutputTokens != 32 {
		t.Fatalf("generation config=%+v", captured.GenerationConfig)
	}
	var payload struct {
		ModelVersion string `json:"modelVersion"`
		Candidates   []struct {
			Content struct {
				Role  string       `json:"role"`
				Parts []GeminiPart `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount     int `json:"promptTokenCount"`
			CandidatesTokenCount int `json:"candidatesTokenCount"`
			TotalTokenCount      int `json:"totalTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.ModelVersion != "gemini-test" || len(payload.Candidates) != 1 || payload.Candidates[0].Content.Parts[0].Text != "gemini reply" || payload.Candidates[0].FinishReason != "STOP" {
		t.Fatalf("payload=%s", rec.Body.String())
	}
	if payload.UsageMetadata.TotalTokenCount != 7 {
		t.Fatalf("usage=%+v", payload.UsageMetadata)
	}
}

func TestHandleGeminiGenerateContentStreamUsesGeminiStream(t *testing.T) {
	provider := &endpointGeminiTestProvider{streamResponses: []providers.GeminiResponse{
		{ModelVersion: "gemini-test", Candidates: []providers.GeminiCandidate{{Index: 0, Content: providers.GeminiContent{Role: "model", Parts: []providers.GeminiPart{{Text: "hel"}}}}}},
		{ModelVersion: "gemini-test", Candidates: []providers.GeminiCandidate{{Index: 0, Content: providers.GeminiContent{Role: "model", Parts: []providers.GeminiPart{{Text: "lo"}}}, FinishReason: "STOP"}}, UsageMetadata: providers.GeminiUsageMetadata{PromptTokenCount: 2, CandidatesTokenCount: 3, TotalTokenCount: 5}},
	}}
	h := newEndpointCapabilityHandler(t, "testgemini", "gemini-test", providers.Adapter{ID: "testgemini", Gemini: provider})
	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-test:streamGenerateContent?alt=sse", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	rec := httptest.NewRecorder()
	h.HandleGeminiGenerateContent(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if nonStream, stream := provider.calls(); nonStream != 0 || stream != 1 {
		t.Fatalf("provider calls nonStream=%d stream=%d", nonStream, stream)
	}
	for _, want := range []string{"data: ", `"text":"hel"`, `"text":"lo"`, `"finishReason":"STOP"`, `"totalTokenCount":5`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("stream missing %q: %s", want, rec.Body.String())
		}
	}
	// Without alt=sse the REST shape is a JSON array.
	provider2 := &endpointGeminiTestProvider{streamResponses: provider.streamResponses}
	h2 := newEndpointCapabilityHandler(t, "testgemini", "gemini-test", providers.Adapter{ID: "testgemini", Gemini: provider2})
	req2 := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-test:streamGenerateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	rec2 := httptest.NewRecorder()
	h2.HandleGeminiGenerateContent(rec2, req2)
	arrayBody := strings.TrimSpace(rec2.Body.String())
	if rec2.Code != http.StatusOK || !strings.HasPrefix(arrayBody, "[") || !strings.HasSuffix(arrayBody, "]") || !strings.Contains(arrayBody, `"text":"hel"`) {
		t.Fatalf("array status=%d body=%s", rec2.Code, rec2.Body.String())
	}
}

func TestGeminiLogsOutputLimitAsIncomplete(t *testing.T) {
	limited := providers.GeminiResponse{Candidates: []providers.GeminiCandidate{{FinishReason: "MAX_TOKENS"}}}
	stopped := providers.GeminiCandidate{Index: 1, FinishReason: "STOP"}
	for _, action := range []string{"generateContent", "streamGenerateContent?alt=sse"} {
		t.Run(action, func(t *testing.T) {
			provider := &endpointGeminiTestProvider{
				response: providers.GeminiResponse{
					Candidates: []providers.GeminiCandidate{limited.Candidates[0], stopped},
				},
				streamResponses: []providers.GeminiResponse{limited, {Candidates: []providers.GeminiCandidate{stopped}}},
			}
			h := newEndpointCapabilityHandler(t, "testgemini", "gemini-test", providers.Adapter{ID: "testgemini", Gemini: provider})
			store := &recordingRequestStore{}
			h.Recorder = applogs.NewRequestRecorder(store)
			defer h.Recorder.Close()
			req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-test:"+action, strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
			rec := httptest.NewRecorder()
			h.HandleGeminiGenerateContent(rec, req)
			h.Recorder.Close()
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "MAX_TOKENS") {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if entry := latestCacheUsageLog(t, store); entry.Status != accounts.RequestStatusIncomplete {
				t.Fatalf("log status=%s, want incomplete", entry.Status)
			}
		})
	}
}

func TestHandleGeminiGenerateContentRejectsMediaAndUnsupportedCapability(t *testing.T) {
	provider := &endpointGeminiTestProvider{}
	h := newEndpointCapabilityHandler(t, "testgemini", "gemini-test", providers.Adapter{ID: "testgemini", Gemini: provider})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-test:generateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"audio/mpeg","data":"AAAA"}}]}]}`))
	h.HandleGeminiGenerateContent(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"reason":"unsupported_capability"`) || !strings.Contains(rec.Body.String(), "contents[0].parts[0].inlineData.mimeType") {
		t.Fatalf("audio status=%d body=%s", rec.Code, rec.Body.String())
	}
	if nonStream, stream := provider.calls(); nonStream != 0 || stream != 0 {
		t.Fatalf("audio reached provider nonStream=%d stream=%d", nonStream, stream)
	}
	// A provider registry without a Gemini slot fails closed.
	h = newEndpointCapabilityHandler(t, "testchat", "gemini-test", providers.Adapter{ID: "testchat"})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1beta/models/testchat/gemini-test:generateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	h.HandleGeminiGenerateContent(rec, req)
	if rec.Code != http.StatusNotImplemented || !strings.Contains(rec.Body.String(), `"reason":"unsupported_capability"`) {
		t.Fatalf("unsupported status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestHandleGeminiModelsMapsCatalogAndHandlesMissingCatalog(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1beta/models", nil)
	(&Handler{}).HandleGeminiModels(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty catalog status=%d body=%s", rec.Code, rec.Body.String())
	}
	var empty struct {
		Models []GeminiModel `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &empty); err != nil {
		t.Fatal(err)
	}
	if len(empty.Models) != 0 {
		t.Fatalf("missing catalog models=%+v, want empty", empty.Models)
	}
	h := &Handler{Models: func(bool, string) ([]map[string]any, error) {
		return []map[string]any{
			{"id": "testgemini/gemini-test", "provider": "testgemini", "supports_gemini": true, "display_name": "Gemini Test", "description": "test model"},
			{"id": "qoder/legacy-flag-only", "supports_gemini": true, "display_name": "Stale Flag"},
			{"id": "qoder/gemini-test", "display_name": "duplicate"},
			{"id": ""},
		}, nil
	}}
	h.Executor = newEndpointCapabilityHandler(t, "testgemini", "gemini-test", providers.Adapter{ID: "testgemini", Gemini: &endpointGeminiTestProvider{}}).Executor
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/v1beta/models", nil)
	h.HandleGeminiModels(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Models []GeminiModel `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Models) != 1 || payload.Models[0].Name != "models/testgemini/gemini-test" || payload.Models[0].DisplayName != "Gemini Test" {
		t.Fatalf("models=%+v", payload.Models)
	}
	if !containsString(payload.Models[0].SupportedGenerationMethods, "generateContent") {
		t.Fatalf("methods=%v", payload.Models[0].SupportedGenerationMethods)
	}
}

func TestHandleGeminiModelsFailsClosedWithoutProviderRegistry(t *testing.T) {
	h := &Handler{Models: func(bool, string) ([]map[string]any, error) {
		return []map[string]any{{"id": "qoder/gemini-test", "supports_gemini": true}}, nil
	}}
	rec := httptest.NewRecorder()
	h.HandleGeminiModels(rec, httptest.NewRequest(http.MethodGet, "/v1beta/models", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "gemini-test") {
		t.Fatalf("models listed without provider Gemini capability: %s", rec.Body.String())
	}
}

func TestCapabilityProjectionIsRequestLocal(t *testing.T) {
	h := &Handler{}
	r := providers.NewRegistry()
	h.Executor.Providers = r
	entry := map[string]any{"id": "testgemini/m", "provider": "testgemini", "supports_gemini": true}
	r.Register(providers.Adapter{ID: "testgemini", Gemini: &endpointGeminiTestProvider{}})
	first := h.catalogCapabilities()
	r.Register(providers.Adapter{ID: "testgemini"})
	second := h.catalogCapabilities()
	if !first.allowed(entry).Gemini || second.allowed(entry).Gemini {
		t.Fatal("a request must see only its own capability snapshot")
	}
}

func TestCatalogProjectionSeparatesIdentities(t *testing.T) {
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "testgemini", Gemini: &endpointGeminiTestProvider{}})
	h := &Handler{Models: func(bool, string) ([]map[string]any, error) {
		return []map[string]any{
			{"id": "testgemini/only-a", "provider": "testgemini", "supports_gemini": true},
			{"id": "testgemini/only-b", "provider": "testgemini", "supports_gemini": true},
		}, nil
	}}
	h.Executor.Providers = registry
	h.FilterModels = func(r *http.Request, rows []map[string]any) []map[string]any {
		identity, _ := auth.IdentityFrom(r.Context())
		if identity.KeyID == "a" {
			return rows[:1]
		}
		return rows[1:]
	}
	for _, id := range []string{"a", "b", "a"} {
		for path, serve := range map[string]http.HandlerFunc{"/v1/models": h.HandleModels, "/v1beta/models": h.HandleGeminiModels} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req = req.WithContext(auth.WithIdentity(req.Context(), auth.Identity{Kind: auth.KindKey, KeyID: id}))
			w := httptest.NewRecorder()
			serve(w, req)
			other := map[string]string{"a": "b", "b": "a"}[id]
			if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), "only-"+id) || strings.Contains(w.Body.String(), "only-"+other) {
				t.Fatalf("%s key %s got %s", path, id, w.Body.String())
			}
		}
	}
}

func BenchmarkCatalogProjection(b *testing.B) {
	for _, n := range []int{100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			r := providers.NewRegistry()
			r.Register(providers.Adapter{ID: "testgemini", Gemini: &endpointGeminiTestProvider{}})
			rows := make([]map[string]any, n)
			for i := range rows {
				rows[i] = map[string]any{"id": fmt.Sprintf("testgemini/m-%d", i), "provider": "testgemini", "supports_gemini": true}
			}
			h := &Handler{Models: func(bool, string) ([]map[string]any, error) { return rows, nil }}
			h.Executor.Providers = r
			req := httptest.NewRequest(http.MethodGet, "/v1beta/models", nil)
			b.ReportAllocs()
			for b.Loop() {
				w := httptest.NewRecorder()
				h.HandleGeminiModels(w, req)
				if w.Code != 200 || !strings.Contains(w.Body.String(), "testgemini/m-0") {
					b.Fatal("missing model")
				}
			}
		})
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
