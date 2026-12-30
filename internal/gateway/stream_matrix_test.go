package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func openAIChunk(delta map[string]any) string {
	payload, _ := json.Marshal(map[string]any{
		"id": "chatcmpl_test", "object": "chat.completion.chunk", "model": "m",
		"choices": []any{map[string]any{"index": 0, "delta": delta}},
	})
	return "data: " + string(payload) + "\n\n"
}

func openAIUsageChunk() string {
	payload, _ := json.Marshal(map[string]any{
		"id": "chatcmpl_test", "object": "chat.completion.chunk", "model": "m",
		"choices": []any{},
		"usage":   map[string]any{"prompt_tokens": 3, "completion_tokens": 5, "total_tokens": 8},
	})
	return "data: " + string(payload) + "\n\n"
}

func openAIFinishChunk(reason string) string {
	payload, _ := json.Marshal(map[string]any{
		"id": "chatcmpl_test", "object": "chat.completion.chunk", "model": "m",
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": reason}},
	})
	return "data: " + string(payload) + "\n\n"
}

func TestAnthropicStreamMatrix(t *testing.T) {
	cases := []struct {
		name  string
		input string
	}{
		{"text", openAIChunk(map[string]any{"role": "assistant"}) + openAIChunk(map[string]any{"content": "hello"}) + openAIChunk(map[string]any{"content": " world"}) + "data: [DONE]\n\n"},
		{"empty text", openAIChunk(map[string]any{"role": "assistant"}) + "data: [DONE]\n\n"},
		{"thinking then text", openAIChunk(map[string]any{"reasoning_content": "plan"}) + openAIChunk(map[string]any{"content": "answer"}) + "data: [DONE]\n\n"},
		{"text then late thinking", openAIChunk(map[string]any{"content": "answer"}) + openAIChunk(map[string]any{"reasoning_content": "late"}) + openAIChunk(map[string]any{"content": "more"}) + "data: [DONE]\n\n"},
		{"fragmented tool", openAIChunk(map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "call_1", "function": map[string]any{"name": "inspect", "arguments": `{"pa`}}}}) + openAIChunk(map[string]any{"tool_calls": []any{map[string]any{"index": 0, "function": map[string]any{"arguments": `th":"x"}`}}}}) + "data: [DONE]\n\n"},
		{"parallel tools", openAIChunk(map[string]any{"tool_calls": []any{
			map[string]any{"index": 0, "id": "call_1", "function": map[string]any{"name": "first", "arguments": `{}`}},
			map[string]any{"index": 1, "id": "call_2", "function": map[string]any{"name": "second", "arguments": `{}`}},
		}}) + "data: [DONE]\n\n"},
		{"tool then text", openAIChunk(map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "call_1", "function": map[string]any{"name": "inspect", "arguments": `{}`}}}}) + openAIChunk(map[string]any{"content": "after tool"}) + "data: [DONE]\n\n"},
		{"finish length usage", openAIChunk(map[string]any{"content": "partial"}) + openAIFinishChunk("length") + openAIUsageChunk() + "data: [DONE]\n\n"},
		{"finish without done", openAIChunk(map[string]any{"content": "ok"}) + openAIFinishChunk("stop")},
		{"unknown chunk", openAIChunk(map[string]any{"role": "assistant"}) + "data: {\"choices\":[{\"delta\":{\"unexpected\":true}}]}\n\n" + openAIChunk(map[string]any{"content": "ok"}) + "data: [DONE]\n\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			stats, err := RelayAnthropicStream(&out, strings.NewReader(tc.input), "req_matrix", "m")
			if err != nil {
				t.Fatalf("relay: %v (stats=%+v)", err, stats)
			}
			events := parseAnthropicEvents(t, out.String())
			validateAnthropicEventOrder(t, events)
			if tc.name == "empty text" && len(events) > 1 {
				// message_start + message_delta + message_stop are still valid.
				if events[0]["type"] != "message_start" {
					t.Fatalf("missing message_start: %s", out.String())
				}
			}
		})
	}
}

func TestCompatibilityRelaysPreserveOpenAIStreamedRefusals(t *testing.T) {
	const refusal = "I cannot help with that request."
	input := openAIChunk(map[string]any{"refusal": "I cannot help "}) +
		openAIChunk(map[string]any{"refusal": "with that request."}) +
		openAIFinishChunk("content_filter") +
		"data: [DONE]\n\n"

	chat := httptest.NewRecorder()
	chatStats, err := RelayOpenAIStream(chat, strings.NewReader(input))
	if err != nil || !chatStats.SawDone || !strings.Contains(chat.Body.String(), "I cannot help ") || !strings.Contains(chat.Body.String(), "with that request.") {
		t.Fatalf("Chat refusal was lost: stats=%+v err=%v body=%s", chatStats, err, chat.Body.String())
	}

	var messages strings.Builder
	if _, err := RelayAnthropicStream(&messages, strings.NewReader(input), "req_refusal", "m"); err != nil {
		t.Fatalf("Messages relay: %v", err)
	}
	messageEvents := parseAnthropicEvents(t, messages.String())
	var messageText strings.Builder
	var messageStop string
	for _, event := range messageEvents {
		switch event["type"] {
		case "content_block_delta":
			delta, _ := event["delta"].(map[string]any)
			if delta["type"] == "text_delta" {
				messageText.WriteString(delta["text"].(string))
			}
		case "message_delta":
			delta, _ := event["delta"].(map[string]any)
			messageStop, _ = delta["stop_reason"].(string)
		}
	}
	if messageText.String() != refusal || messageStop != "refusal" {
		t.Fatalf("Messages refusal=%q stop_reason=%q body=%s", messageText.String(), messageStop, messages.String())
	}
	if strings.Count(messages.String(), `"type":"text_delta"`) != 2 {
		t.Fatalf("Messages merged separate refusal deltas: %s", messages.String())
	}

	var responses strings.Builder
	stats, err := RelayResponsesStream(&responses, strings.NewReader(input), "req_refusal", "m", nil)
	if err != nil {
		t.Fatalf("Responses relay: %v", err)
	}
	if stats.FinishReason != "content_filter" || !strings.Contains(responses.String(), "event: response.refusal.delta") ||
		!strings.Contains(responses.String(), "event: response.refusal.done") || !strings.Contains(responses.String(), "event: response.incomplete") ||
		!strings.Contains(responses.String(), `"type":"refusal"`) || !strings.Contains(responses.String(), refusal) {
		t.Fatalf("Responses refusal was lost or misclassified: stats=%+v body=%s", stats, responses.String())
	}
}

func TestCompatStreamIncompleteWhenToolArgsUnfinishedWithoutDone(t *testing.T) {
	// Shared consumeOpenAIStream salvage path used by Anthropic + Responses hops.
	input := openAIChunk(map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_1", "type": "function",
		"function": map[string]any{"name": "run_command", "arguments": `{"cmd":"rm -rf /tmp/fo`},
	}}}) + openAIFinishChunk("tool_calls")

	var anth strings.Builder
	if _, err := RelayAnthropicStream(&anth, strings.NewReader(input), "req_inc", "m"); err == nil {
		t.Fatal("Anthropic hop: expected StreamIncompleteError for unfinished tool args without [DONE]")
	}
	var resp strings.Builder
	if _, err := RelayResponsesStream(&resp, strings.NewReader(input), "req_inc", "m", nil); err == nil {
		t.Fatal("Responses hop: expected StreamIncompleteError for unfinished tool args without [DONE]")
	}
}

func TestCompatStreamSalvagesCompleteToolCallsWithoutDone(t *testing.T) {
	input := openAIChunk(map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_1", "type": "function",
		"function": map[string]any{"name": "read_file", "arguments": `{"path":"a.go"}`},
	}}}) + openAIFinishChunk("tool_calls")

	var anth strings.Builder
	if _, err := RelayAnthropicStream(&anth, strings.NewReader(input), "req_ok", "m"); err != nil {
		t.Fatalf("Anthropic hop salvage: %v", err)
	}
	var resp strings.Builder
	if _, err := RelayResponsesStream(&resp, strings.NewReader(input), "req_ok", "m", nil); err != nil {
		t.Fatalf("Responses hop salvage: %v", err)
	}
}

func TestRelayAnthropicStreamIncompleteWhenToolArgsUnfinishedWithoutDone(t *testing.T) {
	input := openAIChunk(map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_1", "type": "function",
		"function": map[string]any{"name": "run_command", "arguments": `{"cmd":"rm -rf /tmp/fo`},
	}}}) + openAIFinishChunk("tool_calls")
	var out strings.Builder
	_, err := RelayAnthropicStream(&out, strings.NewReader(input), "req_incomplete", "m")
	if err == nil {
		t.Fatal("expected StreamIncompleteError for unfinished tool args without [DONE]")
	}
}

func TestRelayResponsesStreamIncompleteWhenToolArgsUnfinishedWithoutDone(t *testing.T) {
	input := openAIChunk(map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_1", "type": "function",
		"function": map[string]any{"name": "run_command", "arguments": `{"cmd":"rm -rf /tmp/fo`},
	}}}) + openAIFinishChunk("tool_calls")
	var out strings.Builder
	_, err := RelayResponsesStream(&out, strings.NewReader(input), "req_incomplete", "m", nil)
	if err == nil {
		t.Fatal("expected StreamIncompleteError for unfinished tool args without [DONE]")
	}
}

func parseAnthropicEvents(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var events []map[string]any
	for _, block := range strings.Split(raw, "\n\n") {
		var data string
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "data:") {
				data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			}
		}
		if data == "" || data == "[DONE]" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			t.Fatalf("invalid anthropic event %q: %v", data, err)
		}
		events = append(events, event)
	}
	if len(events) == 0 {
		t.Fatalf("no anthropic events: %s", raw)
	}
	return events
}

func validateAnthropicEventOrder(t *testing.T, events []map[string]any) {
	t.Helper()
	if events[0]["type"] != "message_start" {
		t.Fatalf("first event is %v, want message_start", events[0]["type"])
	}
	if events[len(events)-1]["type"] != "message_stop" {
		t.Fatalf("last event is %v, want message_stop", events[len(events)-1]["type"])
	}
	open := map[int]bool{}
	started := map[int]bool{}
	for _, event := range events {
		index, hasIndex := event["index"].(float64)
		switch event["type"] {
		case "content_block_start":
			if !hasIndex {
				t.Fatalf("content_block_start without index")
			}
			if started[int(index)] {
				t.Fatalf("content_block_start repeated index %d", int(index))
			}
			started[int(index)] = true
			open[int(index)] = true
		case "content_block_delta":
			if !hasIndex {
				t.Fatalf("content_block_delta without index")
			}
			if !open[int(index)] {
				t.Fatalf("delta for index %d before content_block_start", int(index))
			}
		case "content_block_stop":
			if !hasIndex {
				t.Fatalf("content_block_stop without index")
			}
			if !open[int(index)] {
				t.Fatalf("stop for index %d without open block", int(index))
			}
			delete(open, int(index))
		}
	}
	if len(open) != 0 {
		t.Fatalf("blocks left open: %v", open)
	}
}

func TestOpenAIStreamMatrix(t *testing.T) {
	cases := []struct {
		name     string
		protocol translate.UpstreamProtocol
		input    string
	}{
		{"anthropic", translate.UpstreamAnthropic, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"usage\":{\"input_tokens\":1}}}\n\nevent: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\nevent: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"},
		{"responses", translate.UpstreamResponses, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\nevent: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\"}}\n\n"},
		{"openai passthrough", translate.UpstreamOpenAI, "data: {\"id\":\"cmpl\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			err := translate.RelayUpstreamStream(&out, strings.NewReader(tc.input), tc.protocol, "m")
			if err != nil {
				t.Fatalf("relay: %v", err)
			}
			if !strings.Contains(out.String(), "data:") {
				t.Fatalf("no SSE output: %s", out.String())
			}
		})
	}
}

func BenchmarkAnthropicStreamConversion(b *testing.B) {
	var input strings.Builder
	input.WriteString(openAIChunk(map[string]any{"role": "assistant"}))
	for i := 0; i < 200; i++ {
		input.WriteString(openAIChunk(map[string]any{"content": fmt.Sprintf("chunk-%d ", i)}))
	}
	input.WriteString("data: [DONE]\n\n")
	payload := input.String()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var out strings.Builder
		if _, err := RelayAnthropicStream(&out, strings.NewReader(payload), "bench", "m"); err != nil {
			b.Fatal(err)
		}
	}
}

func FuzzRelayAnthropicStream(f *testing.F) {
	f.Add("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
	f.Add("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"t\",\"function\":{\"name\":\"x\",\"arguments\":\"{}\"}}]}}]}\n\ndata: [DONE]\n\n")
	f.Fuzz(func(t *testing.T, raw string) {
		var out strings.Builder
		_, _ = RelayAnthropicStream(&out, strings.NewReader(raw), "fuzz", "m")
		if out.Len() > 0 && !strings.Contains(out.String(), "message_start") {
			t.Fatalf("output without message_start: %s", out.String())
		}
	})
}

func FuzzNativeAnthropicRelay(f *testing.F) {
	f.Add("data\ndata")
	f.Add("event: error\ndata: {\"type\":\"error\",\"error\":{\"message\":\"upstream unavailable\"}}\n\n")
	f.Add("event: message_start\ndata: {\"type\":\"message_start\"}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	f.Add("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t\",\"name\":\"foo.bar\"}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	f.Add("event: message_start\ndata: {\"type\":\"message_start\"}\n\n")
	f.Fuzz(func(t *testing.T, raw string) {
		var out strings.Builder
		stats, err := relayNativeAnthropicStream(&out, strings.NewReader(raw), map[string]string{"foo_bar": "foo.bar"})
		if err == nil {
			if !stats.SawDone {
				t.Fatal("successful relay without a terminal event")
			}
		} else {
			var execErr *executor.ExecutionError
			if !errors.As(err, &execErr) {
				t.Fatalf("unexpected relay error: %v", err)
			}
			if execErr.Classified.Code == "upstream_stream_incomplete" && stats.SawDone {
				t.Fatalf("incomplete error after terminal message_stop: %v", err)
			}
		}
		hasDataField := false
		for line := range strings.SplitSeq(out.String(), "\n") {
			if line == "data" || strings.HasPrefix(line, "data:") {
				hasDataField = true
				break
			}
		}
		if stats.SSEEventCount > 0 && !hasDataField {
			t.Fatalf("events counted but no data line written: %d", stats.SSEEventCount)
		}
	})
}
