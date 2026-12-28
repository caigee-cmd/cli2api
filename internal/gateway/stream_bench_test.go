package gateway

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// benchResponseWriter is a discard http.ResponseWriter with Flush for stream
// relay benchmarks: it isolates relay CPU/allocations from network and httptest.
type benchResponseWriter struct {
	header http.Header
	n      int
}

func (w *benchResponseWriter) Header() http.Header         { return w.header }
func (w *benchResponseWriter) Write(p []byte) (int, error) { w.n += len(p); return len(p), nil }
func (w *benchResponseWriter) WriteHeader(int)             {}
func (w *benchResponseWriter) Flush()                      {}

func benchOpenAIStreamPayload(chunks int) string {
	var b strings.Builder
	b.Grow(chunks * 160)
	b.WriteString(openAIChunk(map[string]any{"role": "assistant"}))
	for i := 0; i < chunks; i++ {
		b.WriteString(openAIChunk(map[string]any{"content": fmt.Sprintf("chunk-%d ", i)}))
	}
	b.WriteString(openAIUsageChunk())
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

func BenchmarkRelayOpenAIStream(b *testing.B) {
	payload := benchOpenAIStreamPayload(200)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := &benchResponseWriter{header: http.Header{}}
		if _, err := RelayOpenAIStream(w, strings.NewReader(payload)); err != nil {
			b.Fatal(err)
		}
	}
}
