package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

func feedChunks(t *testing.T, chunks ...string) *streamedChatOutput {
	t.Helper()
	output := &streamedChatOutput{}
	for _, chunk := range chunks {
		var frame openAIDeltaFrame
		if err := json.Unmarshal([]byte(chunk), &frame); err != nil {
			t.Fatalf("decode chunk: %v", err)
		}
		output.apply(&frame)
	}
	return output
}

func TestRelayOpenAIStreamRequiresOrderedOutputFinishAndDone(t *testing.T) {
	valid := `data: {"choices":[{"delta":{"content":"answer"}}]}\n\n` + `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}\n\n` + "data: [DONE]\n\n"
	cases := []struct {
		name    string
		body    string
		wantErr bool
	}{
		{"valid", valid, false},
		{"missing finish reason with output", `data: {"choices":[{"delta":{"content":"answer"}}]}\n\n` + "data: [DONE]\n\n", false},
		{"done before finish reason", `data: {"choices":[{"delta":{"content":"answer"}}]}\n\n` + "data: [DONE]\n\n" + `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}\n\n`, true},
		{"done before output", "data: [DONE]\n\n" + `data: {"choices":[{"delta":{"content":"answer"}}]}\n\n`, true},
		{"empty done", "data: [DONE]\n\n", true},
		{"finish without output", `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}\n\n` + "data: [DONE]\n\n", true},
		{"usage then done", `data: {"choices":[{"delta":{"content":"answer"}}]}\n\n` + `data: {"choices":[],"usage":{"prompt_tokens":2,"completion_tokens":1}}\n\n` + "data: [DONE]\n\n", false},
		{"tool call and finish in one chunk", `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_time","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}\n\n` + "data: [DONE]\n\n", false},
		{"tool call and finish in one chunk without done", `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_time","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}\n\n`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			stats, err := RelayOpenAIStream(w, strings.NewReader(strings.ReplaceAll(tc.body, `\n`, "\n")))
			if (err != nil) != tc.wantErr {
				t.Fatalf("relay err=%v wantErr=%v stats=%+v body=%s", err, tc.wantErr, stats, w.Body.String())
			}
			if tc.wantErr && (!stats.SawUpstreamDone || stats.SawDone || strings.Contains(w.Body.String(), "data: [DONE]")) {
				t.Fatalf("invalid upstream terminal reached the client: stats=%+v body=%s", stats, w.Body.String())
			}
		})
	}
}

func TestRelaysRejectUnfinishedToolArgumentsEvenWithUpstreamDone(t *testing.T) {
	input := `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read_file","arguments":"{\"path\":\"partial"}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n" + "data: [DONE]\n\n"
	relays := map[string]func(*httptest.ResponseRecorder) (StreamRelayStats, error){
		"chat": func(w *httptest.ResponseRecorder) (StreamRelayStats, error) {
			return RelayOpenAIStream(w, strings.NewReader(input))
		},
		"messages": func(w *httptest.ResponseRecorder) (StreamRelayStats, error) {
			return RelayAnthropicStream(w, strings.NewReader(input), "req", "model")
		},
		"responses": func(w *httptest.ResponseRecorder) (StreamRelayStats, error) {
			return RelayResponsesStream(w, strings.NewReader(input), "req", "model", nil)
		},
	}
	for protocol, relay := range relays {
		t.Run(protocol, func(t *testing.T) {
			w := httptest.NewRecorder()
			stats, err := relay(w)
			if err == nil || ClassifyAPIError(err).Code != "upstream_stream_incomplete" || stats.SawDone {
				t.Fatalf("got %+v, %v, body=%s", stats, err, w.Body.String())
			}
			if strings.Contains(w.Body.String(), `"arguments":"{}"`) || strings.Contains(w.Body.String(), "data: [DONE]") {
				t.Fatalf("unfinished tool was sent as complete: %s", w.Body.String())
			}
		})
	}
}

func TestRelayOpenAIStreamToolCallWithFinishInSameChunk(t *testing.T) {
	body := `data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_time","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	recorder := httptest.NewRecorder()
	stats, err := RelayOpenAIStream(recorder, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if !stats.SawDone || !stats.SawOutput || stats.FinishReason != "tool_calls" {
		t.Fatalf("stats=%+v", stats)
	}
	if !strings.Contains(recorder.Body.String(), `"name":"get_time"`) {
		t.Fatalf("tool call was lost:\n%s", recorder.Body.String())
	}
}

func TestRelayOpenAIStreamCompletesBeforeUpstreamConnectionCloses(t *testing.T) {
	input := "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" + "data: [DONE]\n\n"
	body := io.MultiReader(strings.NewReader(input), streamReadFailure{})
	w := httptest.NewRecorder()
	stats, err := RelayOpenAIStream(w, body)
	if err != nil || !stats.SawDone || !stats.SawUpstreamDone || stats.GatewaySynthesizedDone || strings.Count(w.Body.String(), "data: [DONE]") != 1 {
		t.Fatalf("got %+v, %v, body=%s", stats, err, w.Body.String())
	}
}

type streamReadFailure struct{}

func (streamReadFailure) Read([]byte) (int, error) {
	return 0, errors.New("read after terminal event")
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
	if calls[0].Arguments != `{"path":"a.go","body":"x"}` {
		t.Fatalf("arguments = %q", calls[0].Arguments)
	}
	if normalizeProxyToolCallArguments(calls) {
		t.Fatal("valid arguments should not be reported as changed")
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

func TestStreamJoinsSplitToolNameFragments(t *testing.T) {
	output := feedChunks(t,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"get_","arguments":"{\"city\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"weather","arguments":"\"Paris\"}"}}]},"finish_reason":"tool_calls"}]}`,
	)
	calls := output.calls()
	if len(calls) != 1 || calls[0].Name != "get_weather" || calls[0].Arguments != `{"city":"Paris"}` {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestStreamAssemblesMixedIncrementalAndCumulativeNameDeltas(t *testing.T) {
	output := feedChunks(t,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"g"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"get_"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"weather"}}]},"finish_reason":"tool_calls"}]}`,
	)
	calls := output.calls()
	if len(calls) != 1 || calls[0].Name != "get_weather" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestStreamWithoutIndexKeepsDistinctNamedCallsSeparate(t *testing.T) {
	output := feedChunks(t,
		`{"choices":[{"delta":{"tool_calls":[{"function":{"name":"first","arguments":"{\"n\":1}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"function":{"name":"second","arguments":"{\"n\":2}"}}]},"finish_reason":"tool_calls"}]}`,
	)
	calls := output.calls()
	if len(calls) != 2 || calls[0].Name != "first" || calls[1].Name != "second" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestStreamJoinsRepeatedNamePieces(t *testing.T) {
	output := feedChunks(t,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"f","arguments":"{}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"o"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"o"}}]},"finish_reason":"tool_calls"}]}`,
	)
	calls := output.calls()
	if len(calls) != 1 || calls[0].Name != "foo" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestStreamUsesCumulativeToolNameWhenUpstreamRepeatsPrefixes(t *testing.T) {
	output := feedChunks(t,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"f","arguments":"{}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"fo"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"foo"}}]},"finish_reason":"tool_calls"}]}`,
	)
	calls := output.calls()
	if len(calls) != 1 || calls[0].Name != "foo" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestStreamAcceptsAccumulatedNameAfterSplitFragments(t *testing.T) {
	output := feedChunks(t,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"get_","arguments":"{}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"weather"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"get_weather"}}]},"finish_reason":"tool_calls"}]}`,
	)
	calls := output.calls()
	if len(calls) != 1 || calls[0].Name != "get_weather" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestStreamCollapsesRepeatedCompleteToolName(t *testing.T) {
	output := feedChunks(t,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"get_weather","arguments":"{}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"get_weather"}}]},"finish_reason":"tool_calls"}]}`,
	)
	calls := output.calls()
	if len(calls) != 1 || calls[0].Name != "get_weather" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestRelayOpenAIStreamJoinsSplitToolNameFragments(t *testing.T) {
	input := `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"get_","arguments":"{\"city\":"}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"weather","arguments":"\"Paris\"}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	output := httptest.NewRecorder()
	stats, err := RelayOpenAIStream(output, strings.NewReader(input))
	if err != nil || !stats.SawDone {
		t.Fatalf("stats=%+v err=%v body=%s", stats, err, output.Body.String())
	}
	if !strings.Contains(output.Body.String(), `"name":"get_weather"`) {
		t.Fatalf("split tool name was lost: %s", output.Body.String())
	}
}

func TestRelayOpenAIStreamWithoutIndexKeepsDistinctNamedCallsSeparate(t *testing.T) {
	input := `data: {"choices":[{"delta":{"tool_calls":[{"function":{"name":"first","arguments":"{\"n\":1}"}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"function":{"name":"second","arguments":"{\"n\":2}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	output := httptest.NewRecorder()
	if _, err := RelayOpenAIStream(output, strings.NewReader(input)); err != nil {
		t.Fatalf("relay error = %v body=%s", err, output.Body.String())
	}
	body := output.Body.String()
	if !strings.Contains(body, `"name":"first"`) || !strings.Contains(body, `"name":"second"`) {
		t.Fatalf("distinct tools were merged: %s", body)
	}
}

func TestCompatibilityRelaysWithoutIndexKeepDistinctToolsSeparate(t *testing.T) {
	input := `data: {"choices":[{"delta":{"tool_calls":[{"function":{"name":"first","arguments":"{\"n\":1}"}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"function":{"name":"second","arguments":"{\"n\":2}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	relays := map[string]func(io.Writer) error{
		"messages": func(dst io.Writer) error {
			_, err := RelayAnthropicStream(dst, strings.NewReader(input), "req", "model")
			return err
		},
		"responses": func(dst io.Writer) error {
			_, err := RelayResponsesStream(dst, strings.NewReader(input), "req", "model", nil)
			return err
		},
	}
	for protocol, relay := range relays {
		t.Run(protocol, func(t *testing.T) {
			var output strings.Builder
			if err := relay(&output); err != nil {
				t.Fatalf("relay error = %v", err)
			}
			if !strings.Contains(output.String(), `"name":"first"`) || !strings.Contains(output.String(), `"name":"second"`) {
				t.Fatalf("distinct tools were merged: %s", output.String())
			}
		})
	}
}

func TestCompatibilityRelaysPreserveSplitToolNameFragments(t *testing.T) {
	input := `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"get_","arguments":"{\"city\":"}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"weather","arguments":"\"Paris\"}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	relays := map[string]func(io.Writer) error{
		"messages": func(dst io.Writer) error {
			_, err := RelayAnthropicStream(dst, strings.NewReader(input), "req", "model")
			return err
		},
		"responses": func(dst io.Writer) error {
			_, err := RelayResponsesStream(dst, strings.NewReader(input), "req", "model", nil)
			return err
		},
	}
	for protocol, relay := range relays {
		t.Run(protocol, func(t *testing.T) {
			var output strings.Builder
			if err := relay(&output); err != nil {
				t.Fatalf("relay error = %v", err)
			}
			if !strings.Contains(output.String(), `"name":"get_weather"`) || strings.Contains(output.String(), `"name":"get_"`) {
				t.Fatalf("split tool name was lost or sent incomplete: %s", output.String())
			}
		})
	}
}

func TestAnthropicStreamDoesNotStartToolBlockForArgumentsOnlyDelta(t *testing.T) {
	input := `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"get_","arguments":""}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"arguments":"{}"}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"weather"}}]},"finish_reason":"tool_calls"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	var output strings.Builder
	if _, err := RelayAnthropicStream(&output, strings.NewReader(input), "req", "model"); err != nil {
		t.Fatalf("relay error = %v", err)
	}
	body := output.String()
	if !strings.Contains(body, `"name":"get_weather"`) || strings.Contains(body, `"name":"get_"`) {
		t.Fatalf("Anthropic stream exposed an incomplete tool name: %s", body)
	}
}

// Two calls that both report index 0 must stay separate calls.
func TestStreamZeroIndexPerCallStaysSeparate(t *testing.T) {
	output := feedChunks(t,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"a","arguments":"{\"x\":1}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_2","function":{"name":"b","arguments":"{\"y\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_2","function":{"arguments":"2}"}}]},"finish_reason":"tool_calls"}]}`,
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

func TestFrameMentionsOpenAIToolArgs(t *testing.T) {
	cases := []struct {
		name string
		data string
		want bool
	}{
		{"content only", `{"choices":[{"delta":{"content":"hi"},"finish_reason":null}]}`, false},
		{"reasoning only", `{"choices":[{"delta":{"reasoning_content":"think"},"finish_reason":null}]}`, false},
		{"tool_calls", `{"choices":[{"delta":{"tool_calls":[{"index":0}]}}]}`, true},
		{"arguments fragment", `{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"{"}}]}}]}`, true},
		{"finish stop", `{"choices":[{"delta":{},"finish_reason":"stop"}]}`, true},
		{"finish spaced", `{"choices":[{"delta":{},"finish_reason": "tool_calls"}]}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := frameMentionsOpenAIToolArgs(tc.data); got != tc.want {
				t.Fatalf("frameMentionsOpenAIToolArgs(%q)=%v want %v", tc.data, got, tc.want)
			}
		})
	}
}

func TestRelayOpenAIStreamKeepsContentFramesVerbatim(t *testing.T) {
	// Content deltas must stay byte-for-byte even when a tool-name map is
	// present: decode/remarsal only runs for tool_calls / arguments / finish.
	content := `data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":null}]}`
	body := content + "\n\n" +
		`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	recorder := httptest.NewRecorder()
	stats, err := RelayOpenAIStreamWithToolNames(recorder, strings.NewReader(body), map[string]string{"safe_name": "raw.name"})
	if err != nil {
		t.Fatal(err)
	}
	if stats.FirstTokenAt == nil || !stats.SawDone {
		t.Fatalf("stats=%+v", stats)
	}
	if !strings.Contains(recorder.Body.String(), content) {
		t.Fatalf("content frame must stay verbatim:\n%s", recorder.Body.String())
	}
}

func TestRelayOpenAIStreamNormalizesFragmentedToolArguments(t *testing.T) {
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
	stats, err := RelayOpenAIStream(recorder, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if !stats.SawDone {
		t.Fatalf("stats=%+v", stats)
	}
	var arguments []string
	for _, line := range strings.Split(recorder.Body.String(), "\n") {
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						Function struct {
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(payload), &chunk) != nil {
			continue
		}
		for _, choice := range chunk.Choices {
			for _, call := range choice.Delta.ToolCalls {
				arguments = append(arguments, call.Function.Arguments)
			}
		}
	}
	if len(arguments) != 1 {
		t.Fatalf("expected exactly one arguments frame, got %d: %#v", len(arguments), arguments)
	}
	// The body field was cut mid-string, so it is dropped rather than padded
	// into a plausible-looking value; everything the model finished survives.
	if arguments[0] != `{"path":"a.go"}` {
		t.Fatalf("arguments = %q", arguments[0])
	}
	if !json.Valid([]byte(arguments[0])) {
		t.Fatalf("arguments not valid JSON: %q", arguments[0])
	}
}

func TestNormalizeRepairsFormattingDamage(t *testing.T) {
	calls := []proxyToolCall{{ID: "call_1", Name: "write_file", Arguments: `{"path":"a.go",`}}
	if !normalizeProxyToolCallArguments(calls) {
		t.Fatal("expected repair to be reported")
	}
	if !json.Valid([]byte(calls[0].Arguments)) {
		t.Fatalf("arguments not valid after normalize: %q", calls[0].Arguments)
	}
}

func TestNormalizeTruncatedArgumentsNeverFails(t *testing.T) {
	calls := []proxyToolCall{{ID: "call_1", Name: "run_command", Arguments: `{"cmd":"rm -rf /tmp/fo`}}
	if !normalizeProxyToolCallArguments(calls) {
		t.Fatal("expected normalize to change truncated arguments")
	}
	if !json.Valid([]byte(calls[0].Arguments)) {
		t.Fatalf("arguments still invalid: %q", calls[0].Arguments)
	}
	// The unfinished command must not survive as a runnable string.
	if strings.Contains(calls[0].Arguments, "rm -rf") {
		t.Fatalf("truncated command leaked into arguments: %q", calls[0].Arguments)
	}
}

func TestRelayOpenAIStreamIncompleteWhenToolArgsUnfinishedWithoutDone(t *testing.T) {
	// finish_reason without [DONE] and arguments that would only normalize by
	// inventing "{}": must stay incomplete, not synthesize a fake terminal.
	body := strings.Join([]string{
		`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"run_command","arguments":"{\"cmd\":\"rm -rf /tmp/fo"}}]}}]}`,
		"",
		`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		"",
	}, "\n")
	recorder := httptest.NewRecorder()
	stats, err := RelayOpenAIStream(recorder, strings.NewReader(body))
	if err == nil {
		t.Fatal("expected StreamIncompleteError")
	}
	if stats.SawDone {
		t.Fatalf("must not synthesize SawDone for unfinished tools: %+v", stats)
	}
	if strings.Contains(recorder.Body.String(), "data: [DONE]") {
		t.Fatalf("must not invent [DONE]:\n%s", recorder.Body.String())
	}
}

func TestRelayOpenAIStreamSalvagesToolCallsWhenArgsCompleteWithoutDone(t *testing.T) {
	body := strings.Join([]string{
		`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.go\"}"}}]}}]}`,
		"",
		`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		"",
	}, "\n")
	recorder := httptest.NewRecorder()
	stats, err := RelayOpenAIStream(recorder, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if !stats.SawDone {
		t.Fatalf("expected salvage SawDone for complete tool_calls: %+v", stats)
	}
	if !strings.Contains(recorder.Body.String(), "data: [DONE]") {
		t.Fatalf("expected synthesized [DONE]:\n%s", recorder.Body.String())
	}
}
