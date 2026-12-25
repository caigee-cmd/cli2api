package gateway

import (
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestRelayAnthropicClientStreamOpenAIToAnthropicSingleHop(t *testing.T) {
	// Gold sample: OpenAI reasoning + content → Anthropic thinking then text.
	input := openAIChunk(map[string]any{"reasoning_content": "plan"}) +
		openAIChunk(map[string]any{"content": "answer"}) +
		openAIFinishChunk("stop") +
		"data: [DONE]\n\n"

	var out strings.Builder
	stats, err := relayAnthropicClientStream(&out, strings.NewReader(input), "req_hop", "m", nil, false, "", "")
	if err != nil {
		t.Fatalf("relay: %v stats=%+v", err, stats)
	}
	got := out.String()
	if !strings.Contains(got, `"type":"thinking_delta"`) && !strings.Contains(got, `"thinking":"plan"`) {
		t.Fatalf("missing thinking mapping:\n%s", got)
	}
	if !strings.Contains(got, `"type":"text_delta"`) && !strings.Contains(got, `"text":"answer"`) {
		t.Fatalf("missing text mapping:\n%s", got)
	}
	if !strings.Contains(got, `"stop_reason":"end_turn"`) {
		t.Fatalf("missing stop_reason:\n%s", got)
	}
	if translate.SelectStreamHop(translate.ClientProtocolAnthropic, translate.UpstreamOpenAI) != translate.StreamHopOpenAIToAnthropic {
		t.Fatal("matrix must prefer openai_to_anthropic")
	}
}

func TestRelayAnthropicClientStreamPassthroughUsesNative(t *testing.T) {
	input := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"role\":\"assistant\",\"content\":[]}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

	var out strings.Builder
	stats, err := relayAnthropicClientStream(&out, strings.NewReader(input), "req", "m", nil, false, translate.StreamFormatAnthropic, "")
	if err != nil {
		t.Fatalf("relay: %v", err)
	}
	if !stats.SawDone {
		t.Fatal("expected message_stop to mark done")
	}
	if !strings.Contains(out.String(), `"text":"hi"`) {
		t.Fatalf("passthrough lost text:\n%s", out.String())
	}
	// Must not invent OpenAI chunk wrappers.
	if strings.Contains(out.String(), "chat.completion.chunk") {
		t.Fatalf("passthrough went through OpenAI hop:\n%s", out.String())
	}
}
