package codex

import (
	"io"
	"strings"
	"testing"
)

func TestResponsesTextDeltaPayloadGate(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		text    bool
		reason  bool
	}{
		{"text tight", `{"type":"response.output_text.delta","delta":"hi"}`, true, false},
		{"text spaced", `{"type": "response.output_text.delta","delta":"hi"}`, true, false},
		{"reasoning summary", `{"type":"response.reasoning_summary_text.delta","delta":"think"}`, false, true},
		{"reasoning text", `{"type":"response.reasoning_text.delta","delta":"think"}`, false, true},
		{"completed", `{"type":"response.completed","response":{}}`, false, false},
		{"tool args", `{"type":"response.function_call_arguments.delta","delta":"{"}`, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := responsesTextDeltaPayload(tc.payload); got != tc.text {
				t.Fatalf("responsesTextDeltaPayload=%v want %v", got, tc.text)
			}
			if got := responsesReasoningDeltaPayload(tc.payload); got != tc.reason {
				t.Fatalf("responsesReasoningDeltaPayload=%v want %v", got, tc.reason)
			}
		})
	}
	if d, ok := responsesPlainDelta(`{"type":"response.output_text.delta","delta":"hi"}`); !ok || d != "hi" {
		t.Fatalf("responsesPlainDelta=%q ok=%v", d, ok)
	}
}

func TestAggregateOmitsInventedFinishReason(t *testing.T) {
	sse := strings.Join([]string{
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"hi"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":1,"output_tokens":1},"output":[]}}`,
		``,
	}, "\n")
	outcome, err := aggregate(strings.NewReader(sse), "gpt-5.5")
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Content != "hi" {
		t.Fatalf("content=%q", outcome.Content)
	}
	// Pass-through: Responses completed must not invent finish_reason "stop".
	if outcome.FinishReason != "" {
		t.Fatalf("must not invent finish_reason: %q", outcome.FinishReason)
	}
	if outcome.UsageSource != "upstream" || outcome.PromptTokens != 1 || outcome.CompletionTokens != 1 {
		t.Fatalf("present usage must pass through: source=%q tokens=%d/%d", outcome.UsageSource, outcome.PromptTokens, outcome.CompletionTokens)
	}
}

func TestAggregateOmitsInventedUsageSource(t *testing.T) {
	sse := strings.Join([]string{
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"hi"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[]}}`,
		``,
	}, "\n")
	outcome, err := aggregate(strings.NewReader(sse), "gpt-5.5")
	if err != nil {
		t.Fatal(err)
	}
	// Pass-through: omit invented usage.source when Responses sent no usage.
	if outcome.UsageSource != "" || outcome.PromptTokens != 0 || outcome.CompletionTokens != 0 {
		t.Fatalf("must not invent usage: source=%q tokens=%d/%d", outcome.UsageSource, outcome.PromptTokens, outcome.CompletionTokens)
	}
}

func TestRewriteStreamOmitsInventedFinishReason(t *testing.T) {
	sse := strings.Join([]string{
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"hi"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":1,"output_tokens":1},"output":[]}}`,
		``,
	}, "\n")
	stream, err := rewriteStream(strings.NewReader(sse), "gpt-5.5")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(stream.Reader)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.Contains(text, `"content":"hi"`) {
		t.Fatalf("missing content: %s", text)
	}
	// Pass-through: Responses completed must not invent finish_reason "stop".
	if strings.Contains(text, `"finish_reason":"stop"`) {
		t.Fatalf("must not invent finish_reason stop: %s", text)
	}
}

// A Codex stream announces the tool name on response.output_item.added and then
// sends the arguments in separate events that carry only the item id. The relay
// must announce the tool call with that name: a client cannot dispatch a call
// whose name is empty, and replaying the empty name in history makes the
// upstream reject the request with "Invalid 'input[n].name': empty string".
func TestRewriteStreamKeepsToolNameFromOutputItem(t *testing.T) {
	sse := `event: response.output_item.added
data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":""}}

event: response.function_call_arguments.delta
data: {"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_1","delta":"{\"city\":\"Tokyo\"}"}

event: response.function_call_arguments.done
data: {"type":"response.function_call_arguments.done","output_index":0,"item_id":"fc_1","arguments":"{\"city\":\"Tokyo\"}"}

event: response.completed
data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":10,"output_tokens":5}}}

`

	stream, err := rewriteStream(strings.NewReader(sse), "gpt-6.1-sol")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(stream.Reader)
	if err != nil {
		t.Fatal(err)
	}
	out := string(body)

	if !strings.Contains(out, `"name":"get_weather"`) {
		t.Fatalf("tool call lost its name: %s", out)
	}
	if !strings.Contains(out, `"id":"call_1"`) {
		t.Fatalf("tool call lost its call id: %s", out)
	}
	if !strings.Contains(out, `"arguments":"{\"city\":\"Tokyo\"}"`) {
		t.Fatalf("tool call lost its arguments: %s", out)
	}
	if !strings.Contains(out, `"finish_reason":"tool_calls"`) {
		t.Fatalf("expected tool_calls finish_reason: %s", out)
	}
	if strings.Contains(out, `"finish_reason":"stop"`) {
		t.Fatalf("must not invent finish_reason stop with tools: %s", out)
	}
}

// An item that is not a tool call must not consume a tool-call index or emit a
// chunk, otherwise a reasoning item would shift every later call.
func TestRewriteStreamIgnoresNonToolOutputItems(t *testing.T) {
	sse := `event: response.output_item.added
data: {"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[]}}

event: response.output_item.added
data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_2","call_id":"call_2","name":"read_file","arguments":""}}

event: response.function_call_arguments.done
data: {"type":"response.function_call_arguments.done","output_index":1,"item_id":"fc_2","arguments":"{\"path\":\"a.txt\"}"}

event: response.completed
data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":1,"output_tokens":1}}}

`

	stream, err := rewriteStream(strings.NewReader(sse), "gpt-6.1-sol")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(stream.Reader)
	if err != nil {
		t.Fatal(err)
	}
	out := string(body)

	if strings.Contains(out, `"name":"rs_1"`) || strings.Contains(out, `"name":""`) {
		t.Fatalf("non-tool item leaked into tool_calls: %s", out)
	}
	if !strings.Contains(out, `"name":"read_file"`) {
		t.Fatalf("tool call lost its name: %s", out)
	}
	if !strings.Contains(out, `"index":0`) {
		t.Fatalf("tool call index should start at 0: %s", out)
	}
}
