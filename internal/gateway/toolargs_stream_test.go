package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/toolcall"
)

func feedChunks(t *testing.T, chunks ...string) *streamedChatOutput {
	t.Helper()
	output := &streamedChatOutput{canonical: toolcall.NewReducer(streamToolingRequest(t))}
	for _, chunk := range chunks {
		output.add([]byte(chunk))
	}
	if err := output.finalize("done"); err != nil {
		t.Fatal(err)
	}
	return output
}

func streamToolingRequest(t *testing.T) toolcall.Request {
	t.Helper()
	tools := json.RawMessage(`[
		{"type":"function","function":{"name":"read_file","parameters":{"type":"object","additionalProperties":true}}},
		{"type":"function","function":{"name":"write_file","parameters":{"type":"object","additionalProperties":true}}},
		{"type":"function","function":{"name":"grep","parameters":{"type":"object","additionalProperties":true}}},
		{"type":"function","function":{"name":"a","parameters":{"type":"object","additionalProperties":true}}},
		{"type":"function","function":{"name":"b","parameters":{"type":"object","additionalProperties":true}}}
	]`)
	request, err := toolcall.ParseRequest(toolcall.ProtocolChat, tools, nil, nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func TestStreamAccumulatesSplitArguments(t *testing.T) {
	output := feedChunks(t,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read_file","arguments":""}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a.go\"}"}}]},"finish_reason":"tool_calls"}]}`,
	)
	calls := output.calls()
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1: %+v", len(calls), calls)
	}
	if calls[0].Arguments != `{"path":"a.go"}` {
		t.Fatalf("arguments = %q", calls[0].Arguments)
	}
}

// Some upstreams resend the whole argument buffer on every chunk. Concatenating
// those blindly yields `{"a":1}{"a":1}`, which clients reject as invalid JSON.
func TestStreamHandlesCumulativeArguments(t *testing.T) {
	output := feedChunks(t,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"write_file","arguments":"{\"path\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":\"a.go\""}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":\"a.go\",\"body\":\"x\"}"}}]},"finish_reason":"tool_calls"}]}`,
	)
	calls := output.calls()
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1: %+v", len(calls), calls)
	}
	if calls[0].Arguments != `{"body":"x","path":"a.go"}` {
		t.Fatalf("arguments = %q", calls[0].Arguments)
	}
	if !json.Valid([]byte(calls[0].Arguments)) {
		t.Fatalf("arguments not valid JSON: %q", calls[0].Arguments)
	}
}

// An upstream that omits `index` on continuation deltas must not lose the
// fragments into a phantom second call.
func TestStreamWithoutIndexKeepsOneCall(t *testing.T) {
	output := feedChunks(t,
		`{"choices":[{"delta":{"tool_calls":[{"id":"call_1","function":{"name":"grep","arguments":"{\"q\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"\"x\"}"}}]}}]}`,
	)
	calls := output.calls()
	if len(calls) != 1 || calls[0].Arguments != `{"q":"x"}` {
		t.Fatalf("calls = %+v", calls)
	}
}

// Two calls that both report index 0 must stay separate calls.
func TestStreamZeroIndexPerCallStaysSeparate(t *testing.T) {
	output := feedChunks(t,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"a","arguments":"{\"x\":1}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_2","function":{"name":"b","arguments":"{\"y\":2}"}}]},"finish_reason":"tool_calls"}]}`,
	)
	calls := output.calls()
	if len(calls) != 2 {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[0].Name != "a" || calls[0].Arguments != `{"x":1}` {
		t.Fatalf("first call = %+v", calls[0])
	}
	if calls[1].Name != "b" || calls[1].Arguments != `{"y":2}` {
		t.Fatalf("second call = %+v", calls[1])
	}
}

// Some upstreams send a JSON object where the OpenAI schema expects a
// string. Decoding strictly as string dropped the whole chunk.
func TestStreamAcceptsObjectArguments(t *testing.T) {
	output := feedChunks(t,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read_file","arguments":{"path":"a.go"}}}]}}]}`,
	)
	calls := output.calls()
	if len(calls) != 1 || calls[0].Arguments != `{"path":"a.go"}` {
		t.Fatalf("calls = %+v", calls)
	}
}

// Two calls of the same tool, each announcing index 0 with its own call id,
// must not be merged into one argument buffer.
func TestStreamSameToolTwiceStaysSeparate(t *testing.T) {
	output := feedChunks(t,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read_file","arguments":"{\"path\":\"a\"}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_2","function":{"name":"read_file","arguments":"{\"path\":\"b\"}"}}]},"finish_reason":"tool_calls"}]}`,
	)
	calls := output.calls()
	if len(calls) != 2 {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[0].Arguments != `{"path":"a"}` || calls[1].Arguments != `{"path":"b"}` {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestRelayOpenAIStreamRejectsTruncatedToolArguments(t *testing.T) {
	body := strings.Join([]string{
		`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"write_file","arguments":"{\"path\":"}}]}}]}`,
		"",
		`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a.go\","}}]}}]}`,
		"",
		`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"body\":\"par"}}]}}]}`,
		"",
		`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")
	recorder := httptest.NewRecorder()
	stats, err := RelayOpenAIStream(recorder, strings.NewReader(body), streamToolingRequest(t))
	if err == nil {
		t.Fatal("expected a truncated tool argument to fail the turn")
	}
	assertToolValidationIsRequestScoped(t, err)
	if stats.DownstreamDone {
		t.Fatalf("a failed tool turn must not report downstream success: %+v", stats)
	}
	bodyText := recorder.Body.String()
	if !strings.Contains(bodyText, `"error"`) {
		t.Fatalf("expected an in-stream error frame, got:\n%s", bodyText)
	}
	if strings.Contains(bodyText, "data: [DONE]") {
		t.Fatalf("a failed tool turn must not synthesize [DONE]:\n%s", bodyText)
	}
	if strings.Contains(bodyText, `"path"`) || strings.Contains(bodyText, `"body"`) {
		t.Fatalf("partial arguments leaked to the client:\n%s", bodyText)
	}
}
