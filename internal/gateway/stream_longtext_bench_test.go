package gateway

import (
	"fmt"
	"strings"
	"testing"
)

// anthropicLongStream builds an OpenAI SSE stream whose completion text is
// large enough that retaining it is visible in B/op.
func anthropicLongStream(chunks, chunkBytes int) string {
	var input strings.Builder
	input.WriteString(openAIChunk(map[string]any{"role": "assistant"}))
	text := strings.Repeat("x", chunkBytes)
	for i := 0; i < chunks; i++ {
		input.WriteString(openAIChunk(map[string]any{"content": fmt.Sprintf("%s-%d", text, i)}))
	}
	input.WriteString("data: [DONE]\n\n")
	return input.String()
}

// BenchmarkAnthropicStreamConversionLongText covers the case that matters for
// memory: a long generation converted to Anthropic events. The converter emits
// each delta as it arrives and never needs the accumulated text, so B/op must
// not grow with the completion length.
func BenchmarkAnthropicStreamConversionLongText(b *testing.B) {
	payload := anthropicLongStream(400, 512)
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var out strings.Builder
		if _, err := RelayAnthropicStream(&out, strings.NewReader(payload), "bench-long", "m"); err != nil {
			b.Fatal(err)
		}
	}
}
