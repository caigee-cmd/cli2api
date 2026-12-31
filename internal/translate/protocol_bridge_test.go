package translate

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func decodeJSONMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return out
}

func TestAnthropicMessagesToResponsesRequestDirect(t *testing.T) {
	raw := []byte(`{
		"model":"m","max_tokens":64,"system":"sys",
		"messages":[
			{"role":"user","content":[{"type":"text","text":"hi"}]},
			{"role":"assistant","content":[{"type":"text","text":"calling"},{"type":"tool_use","id":"toolu_1","name":"lookup","input":{"q":"x"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"ok"}]}
		],
		"tools":[{"name":"lookup","description":"d","input_schema":{"type":"object"}}],
		"tool_choice":{"type":"auto","disable_parallel_tool_use":true}
	}`)
	converted, err := AnthropicMessagesToResponsesRequest(raw, "m")
	if err != nil {
		t.Fatal(err)
	}
	out := decodeJSONMap(t, converted)
	if out["model"] != "m" || out["instructions"] != "sys" || out["max_output_tokens"] != float64(64) {
		t.Fatalf("converted header: %v", out)
	}
	if out["parallel_tool_calls"] != false {
		t.Fatalf("parallel_tool_calls = %v", out["parallel_tool_calls"])
	}
	items, _ := out["input"].([]any)
	if len(items) != 4 {
		t.Fatalf("input items = %#v", items)
	}
	types := make([]string, 0, len(items))
	for _, item := range items {
		types = append(types, item.(map[string]any)["type"].(string))
	}
	if strings.Join(types, ",") != "message,message,function_call,function_call_output" {
		t.Fatalf("item types = %v", types)
	}
	call := items[2].(map[string]any)
	if call["call_id"] != "toolu_1" || call["name"] != "lookup" || call["arguments"] != `{"q":"x"}` {
		t.Fatalf("function_call = %#v", call)
	}
	tools, _ := out["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["type"] != "function" || tools[0].(map[string]any)["name"] != "lookup" {
		t.Fatalf("tools = %#v", tools)
	}
}

func TestAnthropicToResponsesRejectsLossyFields(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		field string
	}{
		{"thinking", `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":16}}`, "thinking"},
		{"top_k", `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":"hi"}],"top_k":5}`, "top_k"},
		{"cache control", `{"model":"m","max_tokens":8,"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`, "messages[0].content[0].cache_control"},
		{"signed thinking block", `{"model":"m","max_tokens":8,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"x","signature":"s"}]}]}`, "messages[0].content[0].type"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := AnthropicMessagesToResponsesRequest([]byte(tc.body), "m")
			var capabilityErr *ProtocolCapabilityError
			if !errors.As(err, &capabilityErr) {
				t.Fatalf("err = %v, want ProtocolCapabilityError", err)
			}
			if capabilityErr.Field != tc.field {
				t.Fatalf("field = %q, want %q", capabilityErr.Field, tc.field)
			}
		})
	}
}

func TestResponsesToAnthropicMessagesRequestDirect(t *testing.T) {
	raw := []byte(`{
		"model":"m","instructions":"sys","max_output_tokens":32,
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},
			{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"x\"}"},
			{"type":"function_call_output","call_id":"call_1","output":"ok"}
		],
		"tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}],
		"tool_choice":"auto","parallel_tool_calls":false
	}`)
	converted, err := ResponsesToAnthropicMessagesRequest(raw, "m")
	if err != nil {
		t.Fatal(err)
	}
	out := decodeJSONMap(t, converted)
	if out["model"] != "m" || out["max_tokens"] != float64(32) {
		t.Fatalf("converted header: %v", out)
	}
	messages, _ := out["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("messages = %#v", messages)
	}
	if messages[1].(map[string]any)["role"] != "assistant" || messages[2].(map[string]any)["role"] != "user" {
		t.Fatalf("roles = %#v", messages)
	}
	toolUse := messages[1].(map[string]any)["content"].([]any)[0].(map[string]any)
	if toolUse["type"] != "tool_use" || toolUse["id"] != "call_1" || toolUse["name"] != "lookup" {
		t.Fatalf("tool_use = %#v", toolUse)
	}
	toolResult := messages[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	if toolResult["type"] != "tool_result" || toolResult["tool_use_id"] != "call_1" {
		t.Fatalf("tool_result = %#v", toolResult)
	}
	choice := out["tool_choice"].(map[string]any)
	if choice["type"] != "auto" || choice["disable_parallel_tool_use"] != true {
		t.Fatalf("tool_choice = %#v", choice)
	}
}

func TestResponsesToAnthropicRejectsLossyFields(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		field string
	}{
		{"reasoning", `{"model":"m","max_output_tokens":8,"input":"hi","reasoning":{"effort":"high"}}`, "reasoning"},
		{"builtin tool", `{"model":"m","max_output_tokens":8,"input":"hi","tools":[{"type":"web_search"}]}`, "tools[0].type"},
		{"reasoning item", `{"model":"m","max_output_tokens":8,"input":[{"type":"reasoning","summary":[]}]}`, "input[0].type"},
		{"missing max tokens", `{"model":"m","input":"hi"}`, "max_output_tokens"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ResponsesToAnthropicMessagesRequest([]byte(tc.body), "m")
			var capabilityErr *ProtocolCapabilityError
			if !errors.As(err, &capabilityErr) {
				t.Fatalf("err = %v, want ProtocolCapabilityError", err)
			}
			if capabilityErr.Field != tc.field {
				t.Fatalf("field = %q, want %q", capabilityErr.Field, tc.field)
			}
		})
	}
}

func TestResponsesAndAnthropicNonStreamResponses(t *testing.T) {
	responsesRaw := []byte(`{"id":"resp_1","object":"response","status":"completed","model":"m","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]},{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":1}"}],"usage":{"input_tokens":3,"output_tokens":4,"input_tokens_details":{"cached_tokens":2}}}`)
	anthropicRaw, err := ResponsesResponseToAnthropicMessage(responsesRaw, "m", "req")
	if err != nil {
		t.Fatal(err)
	}
	message := decodeJSONMap(t, anthropicRaw)
	if message["stop_reason"] != "tool_use" || message["id"] != "msg_1" {
		t.Fatalf("anthropic message: %v", message)
	}
	usage := message["usage"].(map[string]any)
	if usage["input_tokens"] != float64(3) || usage["output_tokens"] != float64(4) || usage["cache_read_input_tokens"] != float64(2) {
		t.Fatalf("usage = %v", usage)
	}
	backRaw, err := AnthropicMessageToResponsesResponse(anthropicRaw, "m", "req")
	if err != nil {
		t.Fatal(err)
	}
	back := decodeJSONMap(t, backRaw)
	if back["object"] != "response" || back["status"] != "completed" {
		t.Fatalf("responses response: %v", back)
	}
	if _, err := ResponsesResponseToAnthropicMessage([]byte(`{"status":"completed","output":[{"type":"reasoning","summary":[]}]}`), "m", "req"); err == nil {
		t.Fatal("reasoning output was silently dropped")
	}
}

func TestResponsesToAnthropicPreservesRefusal(t *testing.T) {
	for _, status := range []string{"completed", "incomplete"} {
		t.Run(status, func(t *testing.T) {
			response := `{"id":"resp_1","status":"` + status + `","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"refusal","refusal":"Unable to continue."}]}],"usage":{"input_tokens":2,"output_tokens":1}`
			if status == "incomplete" {
				response += `,"incomplete_details":{"reason":"content_filter"}`
			}
			response += "}"
			result, err := ResponsesResponseToAnthropicMessage([]byte(response), "m", "req")
			if err != nil {
				t.Errorf("response conversion: %v", err)
			} else {
				message := decodeJSONMap(t, result)
				blocks, _ := message["content"].([]any)
				if len(blocks) != 1 || blocks[0].(map[string]any)["type"] != "text" ||
					blocks[0].(map[string]any)["text"] != "Unable to continue." || message["stop_reason"] != "refusal" {
					t.Errorf("unexpected Anthropic response: %s", result)
				}
			}

			stream := `data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_1","content":[]}}` + "\n\n" +
				`data: {"type":"response.refusal.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"Unable to "}` + "\n\n" +
				`data: {"type":"response.refusal.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"continue."}` + "\n\n" +
				`data: {"type":"response.refusal.done","item_id":"msg_1","output_index":0,"content_index":0,"refusal":"Unable to continue."}` + "\n\n" +
				`data: {"type":"response.` + status + `","response":` + response + "}\n\n"
			var out strings.Builder
			if err := ResponsesSSEToAnthropicSSE(&out, strings.NewReader(stream), "m", "req"); err != nil {
				t.Fatalf("stream conversion: %v", err)
			}
			for _, want := range []string{`"text":"Unable to "`, `"text":"continue."`, `"stop_reason":"refusal"`, "event: message_stop"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing %q in %s", want, out.String())
				}
			}
			if strings.Count(out.String(), "Unable to ") != 1 {
				t.Fatalf("refusal duplicated or lost: %s", out.String())
			}
		})
	}
}

func TestProtocolBridgeStreamConversions(t *testing.T) {
	anthropicSSE := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"role\":\"assistant\",\"model\":\"m\",\"content\":[],\"usage\":{\"input_tokens\":2}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	var responsesOut strings.Builder
	if err := AnthropicSSEToResponsesSSE(&responsesOut, strings.NewReader(anthropicSSE), "m", "req"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"event: response.created", "event: response.output_text.delta", "event: response.completed"} {
		if !strings.Contains(responsesOut.String(), want) {
			t.Fatalf("responses stream missing %q:\n%s", want, responsesOut.String())
		}
	}
	var anthropicOut strings.Builder
	if err := ResponsesSSEToAnthropicSSE(&anthropicOut, strings.NewReader(responsesOut.String()), "m", "req"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"event: message_start", "event: content_block_delta", "event: message_stop"} {
		if !strings.Contains(anthropicOut.String(), want) {
			t.Fatalf("anthropic stream missing %q:\n%s", want, anthropicOut.String())
		}
	}
	collected, err := CollectAnthropicMessages(strings.NewReader(anthropicSSE))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(collected), `"text":"hi"`) {
		t.Fatalf("collected message = %s", collected)
	}
}

var _ io.Reader = strings.NewReader("")
