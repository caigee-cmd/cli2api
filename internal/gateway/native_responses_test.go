package gateway

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/toolcall"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestRelayNativeResponsesStreamReplacesInvalidToolTerminal(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}]`)
	request, err := toolcall.ParseRequest(toolcall.ProtocolResponses, tools, json.RawMessage(`"required"`), nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	upstream := strings.Join([]string{
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","item":{"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{\"path\":"}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{\"path\":"}]}}`,
		``,
	}, "\n")
	var out bytes.Buffer
	stats, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil, request)
	if err == nil {
		t.Fatal("invalid native tool terminal must fail")
	}
	if stats.FinishReason != "error" || stats.DownstreamTerminal != "error" {
		t.Fatalf("stats = %+v", stats)
	}
	got := out.String()
	if strings.Contains(got, "response.completed") {
		t.Fatalf("success terminal was written for invalid tool output: %s", got)
	}
	if strings.Contains(got, "response.output_item.done") || strings.Contains(got, "function_call_arguments") {
		t.Fatalf("tool events leaked before terminal validation: %s", got)
	}
	if !strings.Contains(got, "event: error") {
		t.Fatalf("structured terminal error missing: %s", got)
	}
}

func TestRelayNativeResponsesStreamBuffersToolEventsUntilValidTerminal(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}]`)
	request, err := toolcall.ParseRequest(toolcall.ProtocolResponses, tools, nil, nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	upstream := strings.Join([]string{
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","item":{"type":"function_call","call_id":"call_1","name":"read_file","arguments":""}}`,
		``,
		`event: response.function_call_arguments.delta`,
		`data: {"type":"response.function_call_arguments.delta","call_id":"call_1","delta":"{\"path\":\"README.md\"}"}`,
		``,
		`event: response.function_call_arguments.done`,
		`data: {"type":"response.function_call_arguments.done","call_id":"call_1","arguments":"{\"path\":\"README.md\"}"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"README.md\"}"}]}}`,
		``,
	}, "\n")
	var out bytes.Buffer
	stats, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil, request)
	if err != nil {
		t.Fatal(err)
	}
	if stats.FinishReason != "stop" {
		t.Fatalf("stats = %+v", stats)
	}
	got := out.String()
	added := strings.Index(got, "response.output_item.added")
	delta := strings.Index(got, "response.function_call_arguments.delta")
	done := strings.Index(got, "response.function_call_arguments.done")
	terminal := strings.Index(got, "response.completed")
	if added < 0 || delta < 0 || done < 0 || terminal < 0 || !(added < delta && delta < done && done < terminal) {
		t.Fatalf("tool event order lost: %s", got)
	}
}

func TestRelayNativeResponsesStreamDropsToolEventsOnIncompleteTurn(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}]`)
	request, err := toolcall.ParseRequest(toolcall.ProtocolResponses, tools, json.RawMessage(`"required"`), nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	upstream := strings.Join([]string{
		`event: response.function_call_arguments.delta`,
		`data: {"type":"response.function_call_arguments.delta","call_id":"call_1","delta":"{\"path\":"}`,
		``,
		`event: response.incomplete`,
		`data: {"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{\"path\":"}]}}`,
		``,
	}, "\n")
	var out bytes.Buffer
	stats, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil, request)
	if err == nil {
		t.Fatal("incomplete tool turn must fail")
	}
	if stats.DownstreamTerminal != "error" {
		t.Fatalf("stats = %+v", stats)
	}
	if strings.Contains(out.String(), "function_call_arguments") {
		t.Fatalf("truncated tool event leaked: %s", out.String())
	}
}

func TestRelayNativeResponsesStreamRejectsInvalidEarlierFrameWithValidTerminal(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}]`)
	request, err := toolcall.ParseRequest(toolcall.ProtocolResponses, tools, json.RawMessage(`"required"`), nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	upstream := strings.Join([]string{
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"read_file","arguments":"{}"}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"README.md\"}"}]}}`,
		``,
	}, "\n")
	var out bytes.Buffer
	stats, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil, request)
	if err == nil {
		t.Fatal("an invalid buffered frame with a valid terminal must fail")
	}
	if stats.DownstreamTerminal != "error" {
		t.Fatalf("stats = %+v", stats)
	}
	if strings.Contains(out.String(), "response.output_item.done") || strings.Contains(out.String(), "response.completed") {
		t.Fatalf("frame leaked despite invalid earlier tool frame: %s", out.String())
	}
	if !strings.Contains(out.String(), "event: error") {
		t.Fatalf("structured terminal error missing: %s", out.String())
	}
}

func TestRelayNativeResponsesStreamRejectsCompleteArgumentsFromIncompleteTurn(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}]`)
	request, err := toolcall.ParseRequest(toolcall.ProtocolResponses, tools, json.RawMessage(`"required"`), nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	upstream := strings.Join([]string{
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"README.md\"}"}}`,
		``,
		`event: response.incomplete`,
		`data: {"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"README.md\"}"}]}}`,
		``,
	}, "\n")
	var out bytes.Buffer
	stats, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil, request)
	if err == nil {
		t.Fatal("incomplete turn with a complete-looking tool call must fail")
	}
	if stats.DownstreamTerminal != "error" {
		t.Fatalf("stats = %+v", stats)
	}
	if strings.Contains(out.String(), "response.output_item.done") || strings.Contains(out.String(), "response.incomplete") {
		t.Fatalf("buffered tool frame leaked from incomplete turn: %s", out.String())
	}
	if !strings.Contains(out.String(), "event: error") {
		t.Fatalf("structured terminal error missing: %s", out.String())
	}
}

func TestRelayNativeResponsesStreamRejectsInvalidArgumentsDoneRepairedByLaterFrame(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}]`)
	request, err := toolcall.ParseRequest(toolcall.ProtocolResponses, tools, json.RawMessage(`"required"`), nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	upstream := strings.Join([]string{
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"read_file","arguments":""}}`,
		``,
		`event: response.function_call_arguments.done`,
		`data: {"type":"response.function_call_arguments.done","item_id":"fc_1","call_id":"call_1","arguments":"{}"}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"README.md\"}"}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"README.md\"}"}]}}`,
		``,
	}, "\n")
	var out bytes.Buffer
	if _, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil, request); err == nil {
		t.Fatal("later frame repaired an invalid completed arguments frame")
	}
	if strings.Contains(out.String(), "response.function_call_arguments.done") || strings.Contains(out.String(), "response.output_item.done") {
		t.Fatalf("invalid completed frame leaked: %s", out.String())
	}
}

func TestRelayNativeResponsesStreamAllowsAddedFrameCompletedByTerminal(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}]`)
	request, err := toolcall.ParseRequest(toolcall.ProtocolResponses, tools, nil, nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	upstream := strings.Join([]string{
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"read_file","arguments":""}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"README.md\"}"}]}}`,
		``,
	}, "\n")
	var out bytes.Buffer
	if _, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil, request); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "response.output_item.added") || !strings.Contains(out.String(), "response.completed") {
		t.Fatalf("valid added+terminal call was dropped: %s", out.String())
	}
}

func TestRelayNativeResponsesStreamAcceptsCustomToolCall(t *testing.T) {
	request, err := toolcall.ParseRequest(toolcall.ProtocolResponses, json.RawMessage(`[{"type":"custom","name":"exec"}]`), json.RawMessage(`"required"`), nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	upstream := strings.Join([]string{
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","item":{"id":"ct_1","type":"custom_tool_call","call_id":"call_1","name":"exec","input":""}}`,
		``,
		`event: response.custom_tool_call_input.delta`,
		`data: {"type":"response.custom_tool_call_input.delta","item_id":"ct_1","delta":"pwd"}`,
		``,
		`event: response.custom_tool_call_input.done`,
		`data: {"type":"response.custom_tool_call_input.done","item_id":"ct_1","input":"pwd"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"custom_tool_call","id":"ct_1","call_id":"call_1","name":"exec","input":"pwd"}]}}`,
		``,
	}, "\n")
	var out bytes.Buffer
	if _, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil, request); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "response.custom_tool_call_input.done") || !strings.Contains(out.String(), "response.completed") {
		t.Fatalf("valid custom tool call was dropped: %s", out.String())
	}
}

func TestRelayNativeResponsesStreamPassthrough(t *testing.T) {
	upstream := strings.Join([]string{
		`event: response.created`,
		`data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","delta":"hello"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":12,"output_tokens":3,"total_tokens":15},"output":[]}}`,
		``,
	}, "\n")
	var out bytes.Buffer
	stats, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil)
	if err != nil {
		t.Fatal(err)
	}
	// Every upstream frame must be relayed byte-for-byte (normalized newlines).
	if !strings.Contains(out.String(), `response.output_text.delta`) || !strings.Contains(out.String(), `"delta":"hello"`) {
		t.Fatalf("missing delta passthrough:\n%s", out.String())
	}
	if !strings.Contains(out.String(), `response.completed`) {
		t.Fatalf("missing terminal passthrough:\n%s", out.String())
	}
	if stats.FinishReason != "stop" {
		t.Fatalf("finish %q", stats.FinishReason)
	}
	if stats.PromptTokens == nil || *stats.PromptTokens != 12 || stats.CompletionTokens == nil || *stats.CompletionTokens != 3 {
		t.Fatalf("usage %+v", stats)
	}
	if stats.FirstTokenAt == nil {
		t.Fatal("expected first-token timing")
	}
}

func TestRelayNativeResponsesStreamIncomplete(t *testing.T) {
	upstream := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n"
	stats, err := RelayNativeResponsesStream(&bytes.Buffer{}, strings.NewReader(upstream), nil)
	if err == nil {
		t.Fatal("expected incomplete error")
	}
	_ = stats
}

func TestRelayNativeResponsesStreamFailedIsTerminalError(t *testing.T) {
	upstream := strings.Join([]string{
		`event: response.failed`,
		`data: {"type":"response.failed","response":{"status":"failed","error":{"code":"rate_limit_exceeded","message":"slow down SENSITIVE_MARKER Authorization: Bearer abcdefghijklmnop"}}}`,
		``,
	}, "\n")
	var out bytes.Buffer
	stats, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil)
	if err == nil {
		t.Fatal("failed terminal must surface as an error")
	}
	if stats.FinishReason != "error" {
		t.Fatalf("finish %q", stats.FinishReason)
	}
	got := out.String()
	if !strings.Contains(got, "event: error") {
		t.Fatalf("minimal error terminal was not relayed: %s", got)
	}
	if strings.Contains(got, "SENSITIVE_MARKER") || strings.Contains(got, "Bearer") || strings.Contains(got, "response.failed") || strings.Contains(got, "\"response\"") {
		t.Fatalf("native failure frame leaked upstream body: %s", got)
	}
	if !strings.Contains(got, "upstream ") {
		t.Fatalf("native failure frame lost its public message: %s", got)
	}
}

func TestRelayNativeResponsesStreamIncompleteStatus(t *testing.T) {
	upstream := strings.Join([]string{
		`event: response.incomplete`,
		`data: {"type":"response.incomplete","response":{"status":"incomplete","usage":{"input_tokens":5,"output_tokens":100}}}`,
		``,
	}, "\n")
	stats, err := RelayNativeResponsesStream(&bytes.Buffer{}, strings.NewReader(upstream), nil)
	if err != nil {
		t.Fatal(err)
	}
	if stats.FinishReason != "length" {
		t.Fatalf("finish %q", stats.FinishReason)
	}
}

func nativeGlobToolRequest(t *testing.T) toolcall.Request {
	t.Helper()
	request, err := toolcall.ParseRequest(toolcall.ProtocolResponses, json.RawMessage(`[{"type":"function","name":"mcp__fastctx__glob","parameters":{"type":"object"}}]`), nil, nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func TestRelayNativeResponsesStreamRestoresNamespacedToolNames(t *testing.T) {
	upstream := strings.Join([]string{
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","sequence_number":3,"item":{"id":"fc_1","type":"function_call","name":"mcp__fastctx__glob","call_id":"call_1","arguments":""}}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","name":"mcp__fastctx__glob","call_id":"call_1","arguments":"{\"pattern\":\"mcp__fastctx__glob\"}"}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"id":"fc_1","type":"function_call","name":"mcp__fastctx__glob","call_id":"call_1","arguments":"{\"pattern\":\"mcp__fastctx__glob\"}"}]}}`,
		``,
	}, "\n")
	names := map[string]translate.ResponseToolName{"mcp__fastctx__glob": {Namespace: "mcp__fastctx", Name: "glob"}}
	var out bytes.Buffer
	if _, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), names, nativeGlobToolRequest(t)); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if strings.Contains(got, `"name":"mcp__fastctx__glob"`) {
		t.Fatalf("flattened tool name leaked to client:\n%s", got)
	}
	if strings.Count(got, `"namespace":"mcp__fastctx"`) != 3 || strings.Count(got, `"name":"glob"`) != 3 {
		t.Fatalf("namespace identity not restored on every item:\n%s", got)
	}
	// Tool arguments are user content and must never be rewritten.
	if !strings.Contains(got, `\"pattern\":\"mcp__fastctx__glob\"`) {
		t.Fatalf("arguments were rewritten:\n%s", got)
	}
	if !strings.Contains(got, `"sequence_number":3`) {
		t.Fatalf("numeric fields changed:\n%s", got)
	}
}

func TestRelayNativeResponsesStreamWithoutNamesIsVerbatim(t *testing.T) {
	frame := `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","name":"mcp__fastctx__glob","call_id":"call_1","arguments":"{}"}]}}`
	var out bytes.Buffer
	if _, err := RelayNativeResponsesStream(&out, strings.NewReader("event: response.completed\n"+frame+"\n\n"), nil, nativeGlobToolRequest(t)); err != nil {
		t.Fatal(err)
	}
	if out.String() != "event: response.completed\n"+frame+"\n\n" {
		t.Fatalf("frame not verbatim:\n%q", out.String())
	}
}
