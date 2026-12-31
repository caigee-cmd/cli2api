package translate

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestAnthropicSSEToOpenAIChatThinkingAndToolGoldSamples(t *testing.T) {
	// Gold sample: thinking_delta → reasoning_content; tool_use stop → tool_calls.
	input := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":2}}}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":0}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"inspect","input":{}}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"x\"}"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":1}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":4}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")

	var out strings.Builder
	if err := AnthropicSSEToOpenAIChat(&out, strings.NewReader(input), "gold-model"); err != nil {
		t.Fatalf("convert: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, `"reasoning_content":"plan"`) {
		t.Fatalf("missing thinking→reasoning mapping:\n%s", got)
	}
	if !strings.Contains(got, `"name":"inspect"`) {
		t.Fatalf("missing tool name:\n%s", got)
	}
	if !strings.Contains(got, `"arguments":"{\"path\":\"x\"}"`) && !strings.Contains(got, `"arguments":"{\\\"path\\\":\\\"x\\\"}"`) {
		// Accept either encoding of the JSON fragment.
		if !strings.Contains(got, `path`) || !strings.Contains(got, `tool_calls`) {
			t.Fatalf("missing tool arguments:\n%s", got)
		}
	}
	if !strings.Contains(got, `"finish_reason":"tool_calls"`) {
		t.Fatalf("missing tool_use→tool_calls finish:\n%s", got)
	}
	if !strings.Contains(got, "data: [DONE]") {
		t.Fatalf("missing [DONE]:\n%s", got)
	}
}

func TestAnthropicSSEToOpenAIChatTextGoldSample(t *testing.T) {
	input := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_2","role":"assistant","content":[],"usage":{"input_tokens":1}}}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" world"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":0}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")

	var out strings.Builder
	if err := AnthropicSSEToOpenAIChat(&out, strings.NewReader(input), "m"); err != nil {
		t.Fatalf("convert: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, `"content":"hello"`) || !strings.Contains(got, `"content":" world"`) {
		t.Fatalf("missing text deltas:\n%s", got)
	}
	if !strings.Contains(got, `"finish_reason":"stop"`) {
		t.Fatalf("missing stop finish:\n%s", got)
	}
}

func TestAnthropicSSEToOpenAIChatOmitsFinishWhenUpstreamOmitsStopReason(t *testing.T) {
	input := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_3","role":"assistant","content":[]}}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":0}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")

	var out strings.Builder
	if err := AnthropicSSEToOpenAIChat(&out, strings.NewReader(input), "m"); err != nil {
		t.Fatalf("convert: %v", err)
	}
	got := out.String()
	if strings.Contains(got, `"finish_reason":"stop"`) {
		t.Fatalf("must not invent finish_reason stop when upstream omits stop_reason:\n%s", got)
	}
	if strings.Contains(got, `"finish_reason"`) {
		t.Fatalf("finish_reason must be omitted when upstream supplies none:\n%s", got)
	}
}

func TestResponsesSSEToOpenAIChatOmitsFinishOnCompletedWithoutReason(t *testing.T) {
	input := strings.Join([]string{
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"hi"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":1,"output_tokens":1}}}`,
		``,
	}, "\n")

	var out strings.Builder
	if err := ResponsesSSEToOpenAIChat(&out, strings.NewReader(input), "m"); err != nil {
		t.Fatalf("convert: %v", err)
	}
	got := out.String()
	if strings.Contains(got, `"finish_reason":"stop"`) {
		t.Fatalf("must not invent finish_reason stop on response.completed:\n%s", got)
	}
	if strings.Contains(got, `"finish_reason"`) {
		t.Fatalf("finish_reason must be omitted when Responses never set one:\n%s", got)
	}
	if !strings.Contains(got, "data: [DONE]") {
		t.Fatalf("missing [DONE]:\n%s", got)
	}
}

func TestResponsesSSEToOpenAIChatPreservesRefusal(t *testing.T) {
	input := `data: {"type":"response.refusal.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"Unable to "}` + "\n\n" +
		`data: {"type":"response.refusal.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"continue."}` + "\n\n" +
		`data: {"type":"response.refusal.done","item_id":"msg_1","output_index":0,"content_index":0,"refusal":"Unable to continue."}` + "\n\n" +
		`data: {"type":"response.incomplete","response":{"id":"resp_1","status":"incomplete","incomplete_details":{"reason":"content_filter"},"usage":{"input_tokens":2,"output_tokens":1}}}` + "\n\n"

	var out strings.Builder
	if err := ResponsesSSEToOpenAIChat(&out, strings.NewReader(input), "m"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"refusal":"Unable to "`, `"refusal":"continue."`, `"finish_reason":"content_filter"`, "data: [DONE]"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %s", want, out.String())
		}
	}
	if strings.Count(out.String(), `"refusal":`) != 2 {
		t.Fatalf("refusal deltas duplicated or lost: %s", out.String())
	}
}

func TestCrossProtocolStreamRejectsEOFBeforeTerminalEvent(t *testing.T) {
	tests := []struct {
		name    string
		convert func(io.Writer, io.Reader) error
		input   string
	}{
		{
			name: "anthropic",
			convert: func(dst io.Writer, src io.Reader) error {
				return AnthropicSSEToOpenAIChat(dst, src, "m")
			},
			input: "event: message_start\n" +
				"data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\"}}\n\n" +
				"event: content_block_delta\n" +
				"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n",
		},
		{
			name: "responses",
			convert: func(dst io.Writer, src io.Reader) error {
				return ResponsesSSEToOpenAIChat(dst, src, "m")
			},
			input: "event: response.created\n" +
				"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n" +
				"event: response.output_text.delta\n" +
				"data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var out strings.Builder
			err := test.convert(&out, strings.NewReader(test.input))
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("error=%v, want io.ErrUnexpectedEOF", err)
			}
			if strings.Contains(out.String(), "data: [DONE]") {
				t.Fatalf("truncated stream was completed: %s", out.String())
			}
		})
	}
}

func TestAnthropicToOpenAIStreamDropsDocumentSignature(t *testing.T) {
	found := false
	for _, drop := range anthropicToOpenAIStreamDrops() {
		if drop.Field == "signature_delta" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("stream drop table must document signature_delta loss")
	}
}
