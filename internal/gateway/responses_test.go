package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
)

func TestRelayOpenAIStreamDoneSurvivesUsageReplacement(t *testing.T) {
	body := strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"hi"}}]}`,
		"",
		`data: {"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		`data: [DONE]`,
		"",
	}, "\n")
	recorder := httptest.NewRecorder()
	stats, err := RelayOpenAIStream(recorder, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if !stats.SawDone || !strings.Contains(recorder.Body.String(), "[DONE]") {
		t.Fatalf("stats=%+v body=%s", stats, recorder.Body.String())
	}
}

func TestStreamLogStatusKeepsCompletedDisconnectSuccessful(t *testing.T) {
	disconnect := newStreamWriteError(errors.New("client closed"))
	if got := streamLogStatus(disconnect, true, true); got != accounts.RequestStatusOK {
		t.Fatalf("completed disconnect status=%s", got)
	}
	if got := streamLogStatus(context.Canceled, true, false); got != accounts.RequestStatusOK {
		t.Fatalf("completed context cancel status=%s", got)
	}
	if got := streamLogStatus(context.Canceled, false, true); got != accounts.RequestStatusCanceled {
		t.Fatalf("mid-stream cancel status=%s", got)
	}
	if got := streamLogStatus(errors.New("upstream reset"), true, false); got != accounts.RequestStatusError {
		t.Fatalf("upstream failure status=%s", got)
	}
	if got := streamLogStatus(nil, false, false); got != accounts.RequestStatusOK {
		t.Fatalf("clean stream status=%s", got)
	}
}

func TestResponsesResponseMapsLengthToIncomplete(t *testing.T) {
	response := responsesResponse("req", "model", 0, responsesTerminalForFinishReason("length"), nil, nil)
	if response["status"] != "incomplete" {
		t.Fatalf("status=%v", response["status"])
	}
	details := response["incomplete_details"].(map[string]any)
	if details["reason"] != "max_output_tokens" {
		t.Fatalf("details=%#v", details)
	}
	if responsesRequestStatus("length") != "incomplete" || responsesRequestStatus("stop") != "ok" {
		t.Fatal("request status mapping changed")
	}
}

func TestRelayResponsesStreamEmitsIncomplete(t *testing.T) {
	upstream := "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"thinking\"}}]}\n\n" +
		"data: {\"choices\":[{\"finish_reason\":\"length\"}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":32}}\n\n" +
		"data: [DONE]\n\n"
	var output strings.Builder
	stats, err := RelayResponsesStream(&output, strings.NewReader(upstream), "req", "model", nil)
	if err != nil {
		t.Fatal(err)
	}
	if stats.FinishReason != "length" {
		t.Fatalf("finish reason=%q", stats.FinishReason)
	}
	if stats.BytesRead != int64(len(upstream)) || stats.SSEEventCount != 3 || stats.LastEvent != "message" ||
		!stats.SawOutput || !stats.SawUpstreamDone || !stats.SawDone || !stats.GatewaySynthesizedDone {
		t.Fatalf("stream diagnostics %+v", stats)
	}
	body := output.String()
	if !strings.Contains(body, "event: response.incomplete") || strings.Contains(body, "event: response.completed") {
		t.Fatalf("wrong terminal event:\n%s", body)
	}
	var terminal map[string]any
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var event map[string]any
		if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event) == nil && event["type"] == "response.incomplete" {
			terminal = event
		}
	}
	if terminal == nil {
		t.Fatal("missing response.incomplete payload")
	}
	response := terminal["response"].(map[string]any)
	if response["status"] != "incomplete" || response["incomplete_details"].(map[string]any)["reason"] != "max_output_tokens" {
		t.Fatalf("response=%#v", response)
	}
}

func TestRelayResponsesStreamReportsMissingUpstreamDone(t *testing.T) {
	upstream := "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n"
	stats, err := RelayResponsesStream(io.Discard, strings.NewReader(upstream), "req", "model", nil)
	if err == nil || ClassifyAPIError(err).Code != "upstream_stream_incomplete" {
		t.Fatalf("expected incomplete error, got %v", err)
	}
	if stats.BytesRead != int64(len(upstream)) || stats.SSEEventCount != 1 || !stats.SawOutput ||
		stats.SawUpstreamDone || stats.SawDone || stats.GatewaySynthesizedDone {
		t.Fatalf("stream diagnostics %+v", stats)
	}

	upstream += "data: {\"choices\":[{\"finish_reason\":\"stop\"}]}\n\n"
	stats, err = RelayResponsesStream(io.Discard, strings.NewReader(upstream), "req", "model", nil)
	if err != nil || !stats.SawDone || stats.SawUpstreamDone || !stats.GatewaySynthesizedDone {
		t.Fatalf("expected synthesized terminal, got %+v, error %v", stats, err)
	}
}

func TestResponsesStreamTerminalMatchesEmittedItems(t *testing.T) {
	for _, test := range []struct {
		name      string
		input     string
		finish    string
		terminal  string
		itemTypes []string
		partTypes []string
	}{
		{
			name: "reasoning resumes after text",
			input: openAIChunk(map[string]any{"reasoning_content": "first"}) +
				openAIChunk(map[string]any{"content": "answer"}) +
				openAIChunk(map[string]any{"reasoning_content": "second"}) +
				openAIChunk(map[string]any{"content": " continued"}),
			finish: "stop", terminal: "response.completed",
			itemTypes: []string{"reasoning", "message", "reasoning"}, partTypes: []string{"output_text"},
		},
		{
			name: "refusal then text and a tool without an ID",
			input: openAIChunk(map[string]any{"refusal": "refusal"}) +
				openAIChunk(map[string]any{"content": "explanation"}) +
				openAIChunk(map[string]any{"tool_calls": []any{map[string]any{
					"index": 2, "function": map[string]any{"name": "inspect", "arguments": `{}`},
				}}}),
			finish: "content_filter", terminal: "response.incomplete",
			itemTypes: []string{"message", "function_call"}, partTypes: []string{"refusal", "output_text"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var relay strings.Builder
			upstream := test.input + openAIFinishChunk(test.finish) + "data: [DONE]\n\n"
			if _, err := RelayResponsesStream(&relay, strings.NewReader(upstream), "req", "model", nil); err != nil {
				t.Fatal(err)
			}
			added := make(map[int]map[string]any)
			done := make(map[int]map[string]any)
			ids := make(map[string]bool)
			parts := make(map[int]map[string]any)
			var created float64
			var final []any
			for _, event := range parseStreamEvents(t, relay.String()) {
				switch event["type"] {
				case "response.created":
					created = event["response"].(map[string]any)["created_at"].(float64)
				case "response.output_item.added":
					index := int(event["output_index"].(float64))
					item := event["item"].(map[string]any)
					id := item["id"].(string)
					if index != len(added) || id == "" || ids[id] {
						t.Fatalf("duplicate or out-of-order output item %d: %v", index, item)
					}
					added[index] = item
					ids[id] = true
				case "response.content_part.done":
					parts[int(event["content_index"].(float64))] = event["part"].(map[string]any)
				case "response.output_text.delta", "response.output_text.done":
					if logprobs, ok := event["logprobs"].([]any); !ok || len(logprobs) > 0 {
						t.Fatalf("expected empty logprobs on %s, got %v", event["type"], event["logprobs"])
					}
				case "response.output_item.done":
					index := int(event["output_index"].(float64))
					item := event["item"].(map[string]any)
					if done[index] != nil || added[index]["id"] != item["id"] {
						t.Fatalf("invalid completed item %d: %v", index, item)
					}
					done[index] = item
				case test.terminal:
					response := event["response"].(map[string]any)
					if created <= 0 || response["created_at"] != created {
						t.Fatalf("created_at changed from %v to %v", created, response["created_at"])
					}
					final, _ = response["output"].([]any)
				}
			}
			if len(final) != len(test.itemTypes) || len(done) != len(final) || len(added) != len(final) {
				t.Fatalf("output count added=%d done=%d final=%v", len(added), len(done), final)
			}
			for index, kind := range test.itemTypes {
				item := done[index]
				if item["type"] != kind || !reflect.DeepEqual(final[index], item) {
					t.Fatalf("output %d final=%v, done=%v, want %s", index, final[index], item, kind)
				}
				if kind == "message" {
					content := item["content"].([]any)
					if len(content) != len(test.partTypes) || len(parts) != len(content) {
						t.Fatalf("message content = %v, part events = %v", content, parts)
					}
					for partIndex, part := range content {
						if parts[partIndex]["type"] != test.partTypes[partIndex] || !reflect.DeepEqual(part, parts[partIndex]) {
							t.Fatalf("content %d final=%v, done=%v", partIndex, part, parts[partIndex])
						}
					}
				}
			}
			if test.finish == "stop" {
				for index, expected := range map[int]string{0: "first", 2: "second"} {
					summary := done[index]["summary"].([]any)[0].(map[string]any)
					if summary["text"] != expected {
						t.Fatalf("reasoning %d = %v, want %q", index, summary, expected)
					}
				}
			} else if callID, _ := done[1]["call_id"].(string); callID == "" || callID != added[1]["call_id"] {
				t.Fatalf("tool call ID changed from %v to %q", added[1]["call_id"], callID)
			}
		})
	}
}

func TestResponsesUsagePreservesCachedInputTokens(t *testing.T) {
	zero := 0
	read := 64
	cached := 48

	withoutCache := responsesUsage(100, 20, nil, nil, nil, nil)
	if _, ok := withoutCache["input_tokens_details"]; ok {
		t.Fatalf("missing cache usage must not be fabricated: %#v", withoutCache)
	}

	withZero := responsesUsage(100, 20, &zero, nil, nil, nil)
	zeroDetails := withZero["input_tokens_details"].(map[string]any)
	if zeroDetails["cached_tokens"] != 0 {
		t.Fatalf("explicit zero cache usage was lost: %#v", withZero)
	}

	withFallback := responsesUsage(100, 20, nil, nil, &cached, nil)
	fallbackDetails := withFallback["input_tokens_details"].(map[string]any)
	if fallbackDetails["cached_tokens"] != 48 {
		t.Fatalf("cached token fallback mismatch: %#v", withFallback)
	}

	withTopLevel := responsesUsage(100, 20, &read, nil, &cached, nil)
	topLevelDetails := withTopLevel["input_tokens_details"].(map[string]any)
	if topLevelDetails["cached_tokens"] != 64 {
		t.Fatalf("cache_read_tokens must win: %#v", withTopLevel)
	}
	if withTopLevel["total_tokens"] != 120 {
		t.Fatalf("cached input must not be added twice: %#v", withTopLevel)
	}

	write := 12
	reasoning := 7
	withWrite := responsesUsage(100, 20, &read, &write, nil, &reasoning)
	writeDetails := withWrite["input_tokens_details"].(map[string]any)
	if writeDetails["cache_write_tokens"] != 12 || writeDetails["cached_tokens"] != 64 {
		t.Fatalf("cache write details mismatch: %#v", writeDetails)
	}
	outputDetails := withWrite["output_tokens_details"].(map[string]any)
	if outputDetails["reasoning_tokens"] != 7 {
		t.Fatalf("reasoning tokens mismatch: %#v", outputDetails)
	}
}

func TestResponsesTerminalReasons(t *testing.T) {
	for reason, wantDetail := range map[string]string{
		"max_tokens":                    "max_output_tokens",
		"max_output_tokens":             "max_output_tokens",
		"refusal":                       "content_filter",
		"content_filter":                "content_filter",
		"model_context_window_exceeded": "model_context_window_exceeded",
		"context_window_exceeded":       "model_context_window_exceeded",
	} {
		terminal := responsesTerminalForFinishReason(reason)
		if terminal.status != "incomplete" {
			t.Fatalf("%s status=%s", reason, terminal.status)
		}
		if terminal.incompleteDetails["reason"] != wantDetail {
			t.Fatalf("%s detail=%v want %s", reason, terminal.incompleteDetails, wantDetail)
		}
	}
}

func TestStreamTerminalWriteResultSeparatesRelayErrorsFromClientWrites(t *testing.T) {
	if got := streamTerminalWriteResult(nil); got != "completed" {
		t.Fatalf("clean terminal result = %q", got)
	}
	if got := streamTerminalWriteResult(executor.StreamIncompleteError()); got != "error_frame_written" {
		t.Fatalf("semantic relay result = %q", got)
	}
	if got := streamTerminalWriteResult(newStreamWriteError(errors.New("broken pipe"))); got != "client_write_failed" {
		t.Fatalf("client write result = %q", got)
	}
	if got := streamTerminalWriteResult(errors.Join(executor.StreamIncompleteError(), newStreamWriteError(errors.New("broken pipe")))); got != "client_write_failed" {
		t.Fatalf("error frame write result = %q", got)
	}
}

func TestRelayOpenAIStreamSalvagesFinishReasonWithoutDone(t *testing.T) {
	stream := "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"
	rec := httptest.NewRecorder()
	stats, err := RelayOpenAIStream(rec, strings.NewReader(stream))
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !stats.SawDone || stats.SawUpstreamDone || !stats.GatewaySynthesizedDone {
		t.Fatalf("terminal origin was not distinguished: %+v", stats)
	}
	if !strings.Contains(rec.Body.String(), "data: [DONE]") {
		t.Fatalf("expected data: [DONE] in output: %s", rec.Body.String())
	}
}

// A final chunk that carries both finish_reason and usage is legal for an
// OpenAI-compatible upstream. Parsing usage used to clear the finish reason
// that the same chunk had just reported, so a turn without a trailing [DONE]
// was reported to the client as an incomplete stream (502) instead of a clean
// completion.
func TestRelayOpenAIStreamKeepsFinishReasonWhenUsageSharesTheChunk(t *testing.T) {
	stream := "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":2}}\n\n"
	rec := httptest.NewRecorder()
	stats, err := RelayOpenAIStream(rec, strings.NewReader(stream))
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if stats.FinishReason != "stop" {
		t.Fatalf("finish reason = %q, want stop", stats.FinishReason)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("expected salvaged data: [DONE] in output: %s", body)
	}
	if strings.Contains(body, "upstream_stream_incomplete") {
		t.Fatalf("complete turn reported as incomplete: %s", body)
	}
	if stats.PromptTokens == nil || *stats.PromptTokens != 11 {
		t.Fatalf("usage not merged: %+v", stats)
	}
}

func TestParseStreamUsageLineCacheReadFallback(t *testing.T) {
	for _, test := range []struct {
		name  string
		usage string
		want  *int
	}{
		{name: "detail only", usage: `"prompt_tokens_details":{"cached_tokens":2176}`, want: ptrInt(2176)},
		{name: "explicit zero", usage: `"prompt_tokens_details":{"cached_tokens":0}`, want: ptrInt(0)},
		{name: "top-level wins", usage: `"cache_read_tokens":12,"prompt_tokens_details":{"cached_tokens":2176}`, want: ptrInt(12)},
		{name: "prompt cache hit tokens", usage: `"prompt_cache_hit_tokens":80`, want: ptrInt(80)},
		{name: "cache read input tokens", usage: `"cache_read_input_tokens":64`, want: ptrInt(64)},
		{name: "input tokens details", usage: `"input_tokens_details":{"cached_tokens":32}`, want: ptrInt(32)},
		{name: "cached content token count", usage: `"cached_content_token_count":16`, want: ptrInt(16)},
		{name: "unknown stays absent", usage: `"prompt_tokens":16`, want: nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			stats, ok := ParseStreamUsageLine(`data: {"usage":{` + test.usage + `}}`)
			if !ok {
				t.Fatal("usage not parsed")
			}
			if test.want == nil {
				if stats.CacheReadTokens != nil {
					t.Fatalf("fabricated cache read: %v", *stats.CacheReadTokens)
				}
				return
			}
			if stats.CacheReadTokens == nil || *stats.CacheReadTokens != *test.want {
				t.Fatalf("cache read = %v, want %d", stats.CacheReadTokens, *test.want)
			}
		})
	}
}

func TestDecodeOpenAIToolCallsNormalizesInvalidArguments(t *testing.T) {
	calls := decodeOpenAIToolCalls(json.RawMessage(`[
		{"id":"call_bad","function":{"name":"mcp__fastctx__read","arguments":"{\"path\":\"x\",\"error_retry:: 240}"}},
		{"id":"call_good","function":{"name":"mcp__fastctx__grep","arguments":"{\"pattern\":\"x\"}"}}
	]`))
	if len(calls) != 2 {
		t.Fatalf("calls=%#v", calls)
	}
	if calls[0].ID != "call_bad" || calls[0].Arguments != `{"path":"x"}` {
		t.Fatalf("bad call was not normalized: %#v", calls[0])
	}
	if calls[1].Arguments != `{"pattern":"x"}` {
		t.Fatalf("good call changed: %#v", calls[1])
	}
}

func TestRelayResponsesStreamNormalizesInvalidToolArguments(t *testing.T) {
	upstream := strings.NewReader(
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_bad","function":{"name":"mcp__fastctx__read","arguments":"{\"path\":\"x\",\"error_retry:: 240}"}}]}}]}` + "\n\n" +
			`data: {"choices":[{"finish_reason":"tool_calls"}]}` + "\n\n" +
			"data: [DONE]\n\n",
	)
	var output strings.Builder
	stats, err := RelayResponsesStream(&output, upstream, "req", "model", nil)
	if err != nil {
		t.Fatalf("error=%v", err)
	}
	body := output.String()
	for _, event := range []string{
		"event: response.function_call_arguments.done",
		"event: response.output_item.done",
		"event: response.completed",
	} {
		if !strings.Contains(body, event) {
			t.Fatalf("missing %q in:\n%s", event, body)
		}
	}
	if strings.Contains(body, "error_retry") {
		t.Fatalf("garbage arguments leaked into the stream:\n%s", body)
	}
	if stats.FinishReason != "tool_calls" {
		t.Fatalf("finish reason=%q", stats.FinishReason)
	}
}
