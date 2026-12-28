package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/endpoint"
	"github.com/caigee-cmd/cli2api/internal/executor"
	apigateway "github.com/caigee-cmd/cli2api/internal/gateway"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// End-to-end gateway baseline. Requests travel through the assembled HTTP
// handler (auth, middleware, route table, parse, route pick, prepare,
// translate, relay) against an in-process upstream that answers from memory.
// Because the upstream never waits, the measured latency is the gateway's own
// cost; the reported percentiles are the baseline every later optimization is
// compared against. Run with:
//
//	go test ./internal/server -run '^$' -bench BenchmarkGatewayEndToEnd -benchmem

const (
	benchConsoleKey = "console-secret"
	benchGatewayKey = "gateway-key"
	benchModel      = "m"
)

type benchKeyLookup struct{}

func (benchKeyLookup) LookupAPIKey(_ context.Context, secret string) (accounts.APIKey, bool, error) {
	if secret == benchGatewayKey {
		return accounts.APIKey{ID: "bench-key", Name: "bench", Enabled: true}, true, nil
	}
	return accounts.APIKey{}, false, nil
}

type benchUpstream struct {
	outcome providers.ChatOutcome
	sse     string
}

func (p *benchUpstream) ChatNonStream(context.Context, string, translate.ChatRequest) (providers.ChatOutcome, error) {
	return p.outcome, nil
}

func (p *benchUpstream) ChatStream(context.Context, string, translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(p.sse)),
	}, providers.ResolvedChat{}, nil
}

func benchOpenAISSE(chunks int) string {
	var builder strings.Builder
	for i := 0; i < chunks; i++ {
		fmt.Fprintf(&builder, "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"chunk-%d\"}}]}\n\n", i)
	}
	builder.WriteString("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
	builder.WriteString("data: {\"id\":\"c1\",\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":4,\"total_tokens\":7}}\n\n")
	builder.WriteString("data: [DONE]\n\n")
	return builder.String()
}

func newBenchServer(accountCount int, upstream *benchUpstream) *Server {
	pool := executor.NewPool(nil, nil)
	for i := 0; i < accountCount; i++ {
		pool.Upsert(executor.Item{
			ID:       fmt.Sprintf("acc-%02d", i),
			Provider: "workbuddy",
			Region:   "cn",
			Runtime:  string(providers.RuntimeInProcess),
			Models:   []string{benchModel},
		})
	}
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "workbuddy", Chat: upstream})
	ex := executor.NewChatExecutor(pool, "")
	ex.Providers = registry
	ex.StreamFirstByte = 10 * time.Second
	ex.StreamIdle = 10 * time.Second
	ex.NonStreamTimeout = 10 * time.Second
	crossPool := new(atomic.Bool)
	crossPool.Store(true)
	return New(Server{
		Auth:    auth.NewVerifier(benchConsoleKey, benchKeyLookup{}),
		Gateway: &apigateway.Handler{Executor: ex, Pool: pool, CrossProviderPool: crossPool},
	})
}

// benchRecorder records when the first byte reached the client, which is the
// only latency a streaming caller can observe.
type benchRecorder struct {
	*httptest.ResponseRecorder
	firstWrite time.Time
}

func (r *benchRecorder) Write(payload []byte) (int, error) {
	if r.firstWrite.IsZero() {
		r.firstWrite = time.Now()
	}
	return r.ResponseRecorder.Write(payload)
}

func benchPercentile(sorted []time.Duration, percentile int) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	rank := (percentile*len(sorted) + 99) / 100
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}

func benchReportPercentiles(b *testing.B, name string, samples []time.Duration) {
	if len(samples) == 0 {
		return
	}
	sorted := append([]time.Duration(nil), samples...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	for _, percentile := range []int{50, 95, 99} {
		b.ReportMetric(float64(benchPercentile(sorted, percentile).Nanoseconds()), fmt.Sprintf("%s-p%d-ns", name, percentile))
	}
}

// benchClockMinDelta reports the smallest non-zero difference between two
// consecutive time.Now() readings. Hosts whose clock ticks slower than a single
// request (Windows without a high-resolution timer, some VMs) quantize every
// per-request duration to zero or one tick, which would make the percentiles
// meaningless; benchServe then samples batches instead.
func benchClockMinDelta() time.Duration {
	const budget = 5 * time.Millisecond
	var min time.Duration
	previous := time.Now()
	for deadline := previous.Add(budget); ; {
		now := time.Now()
		if delta := now.Sub(previous); delta > 0 && (min == 0 || delta < min) {
			min = delta
		}
		previous = now
		if now.After(deadline) {
			return min
		}
	}
}

// benchFineClockThreshold is the coarsest clock that still resolves one
// gateway request. Requests here take tens of microseconds, so a clock that
// ticks slower than this cannot time a single request.
const benchFineClockThreshold = 20 * time.Microsecond

// benchCoarseClockBatch is how many requests share one latency sample when the
// host clock is too coarse to time a single request. The reported percentiles
// are then per-request means over a batch, not individual request latencies.
const benchCoarseClockBatch = 64

// benchServe drives b.N requests through handler with a fixed number of
// concurrent workers and reports throughput plus total / first-byte latency
// percentiles. The lat-batch metric records how many requests each latency
// sample covers (1 on a fine clock).
func benchServe(b *testing.B, handler http.Handler, target, body string, concurrency int) {
	clockMin := benchClockMinDelta()
	fineClock := clockMin > 0 && clockMin <= benchFineClockThreshold
	batchSize := 1
	if !fineClock {
		batchSize = benchCoarseClockBatch
	}
	batches := (b.N + batchSize - 1) / batchSize
	totals := make([]time.Duration, batches)
	firstBytes := make([]time.Duration, batches)
	var next atomic.Int64
	var failures atomic.Int64
	workers := concurrency
	if workers > batches {
		workers = batches
	}
	if workers < 1 {
		workers = 1
	}

	b.ReportAllocs()
	b.ResetTimer()
	var group sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for {
				batch := next.Add(1) - 1
				if batch >= int64(batches) {
					return
				}
				var totalSum, firstByteSum time.Duration
				served := 0
				for offset := 0; offset < batchSize; offset++ {
					index := int(batch)*batchSize + offset
					if index >= b.N {
						break
					}
					recorder := &benchRecorder{ResponseRecorder: httptest.NewRecorder()}
					req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("Authorization", "Bearer "+benchGatewayKey)
					started := time.Now()
					handler.ServeHTTP(recorder, req)
					finished := time.Now()
					total := finished.Sub(started)
					totalSum += total
					if recorder.firstWrite.IsZero() {
						firstByteSum += total
					} else {
						firstByteSum += recorder.firstWrite.Sub(started)
					}
					served++
					if recorder.Code != http.StatusOK {
						failures.Add(1)
					}
				}
				if served > 0 {
					totals[batch] = totalSum / time.Duration(served)
					firstBytes[batch] = firstByteSum / time.Duration(served)
				}
			}
		}()
	}
	group.Wait()
	elapsed := b.Elapsed()
	b.StopTimer()

	if failed := failures.Load(); failed > 0 {
		b.Fatalf("%d of %d requests did not return 200", failed, b.N)
	}
	benchReportPercentiles(b, "total", totals)
	benchReportPercentiles(b, "first-byte", firstBytes)
	b.ReportMetric(float64(batchSize), "lat-batch")
	b.ReportMetric(float64(clockMin.Nanoseconds()), "clock-min-ns")
	if elapsed > 0 {
		b.ReportMetric(float64(b.N)/elapsed.Seconds(), "req/s")
	}
}

func BenchmarkGatewayEndToEnd(b *testing.B) {
	outcome := providers.ChatOutcome{
		Model: benchModel, Content: "answer", FinishReason: "stop",
		PromptTokens: 5, CompletionTokens: 7, UsageSource: "upstream",
	}
	workloads := []struct {
		name     string
		path     string
		body     string
		upstream *benchUpstream
	}{
		{
			name:     "chat-nonstream",
			path:     endpoint.ChatCompletionsPath,
			body:     `{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`,
			upstream: &benchUpstream{outcome: outcome},
		},
		{
			name:     "chat-stream-4",
			path:     endpoint.ChatCompletionsPath,
			body:     `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			upstream: &benchUpstream{outcome: outcome, sse: benchOpenAISSE(4)},
		},
		{
			name:     "chat-stream-200",
			path:     endpoint.ChatCompletionsPath,
			body:     `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			upstream: &benchUpstream{outcome: outcome, sse: benchOpenAISSE(200)},
		},
		{
			name:     "messages-stream",
			path:     endpoint.MessagesPath,
			body:     `{"model":"m","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			upstream: &benchUpstream{outcome: outcome, sse: benchOpenAISSE(4)},
		},
		{
			name:     "responses-nonstream",
			path:     endpoint.ResponsesPath,
			body:     `{"model":"m","input":"hi","stream":false}`,
			upstream: &benchUpstream{outcome: outcome},
		},
	}
	for _, accountCount := range []int{1, 4, 8} {
		for _, workload := range workloads {
			for _, concurrency := range []int{1, 4, 16} {
				name := fmt.Sprintf("accounts=%d/concurrency=%d/%s", accountCount, concurrency, workload.name)
				b.Run(name, func(b *testing.B) {
					s := newBenchServer(accountCount, workload.upstream)
					benchServe(b, s.Handler(), workload.path, workload.body, concurrency)
				})
			}
		}
	}
}
