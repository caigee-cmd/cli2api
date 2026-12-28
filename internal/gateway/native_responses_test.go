package gateway

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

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
	// Pass-through: response.completed is terminal but must not invent finish_reason "stop".
	if stats.FinishReason != "" {
		t.Fatalf("must not invent finish_reason: %q", stats.FinishReason)
	}
	if stats.PromptTokens == nil || *stats.PromptTokens != 12 || stats.CompletionTokens == nil || *stats.CompletionTokens != 3 {
		t.Fatalf("usage %+v", stats)
	}
	if stats.FirstTokenAt == nil {
		t.Fatal("expected first-token timing")
	}
	if stats.BytesRead != int64(len(upstream)) || stats.SSEEventCount != 3 || stats.LastEvent != "response.completed" ||
		!stats.SawOutput || !stats.SawUpstreamDone || !stats.SawDone || stats.GatewaySynthesizedDone {
		t.Fatalf("stream diagnostics %+v", stats)
	}
}

func TestRelayNativeResponsesStreamIncomplete(t *testing.T) {
	upstream := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n: keepalive\n\n"
	stats, err := RelayNativeResponsesStream(io.Discard, strings.NewReader(upstream), nil)
	if err == nil || ClassifyAPIError(err).Code != "upstream_stream_incomplete" {
		t.Fatalf("expected incomplete error, got %v", err)
	}
	if stats.BytesRead != int64(len(upstream)) || stats.SSEEventCount != 2 || stats.LastEvent != "response.output_text.delta" ||
		!stats.SawOutput || stats.SawUpstreamDone || stats.SawDone {
		t.Fatalf("stream diagnostics %+v", stats)
	}
}

func TestRelayNativeResponsesStreamDetectsOutput(t *testing.T) {
	for _, tc := range []struct {
		name     string
		payload  string
		want     bool
		terminal bool
	}{
		{name: "envelope", payload: `{"type":"response.created","response":{"id":"resp_1","output":[]}}`},
		{name: "empty delta", payload: `{"type":"response.output_text.delta","delta":""}`},
		{name: "reasoning", payload: `{"type":"response.reasoning_summary_text.delta","delta":"thinking"}`, want: true},
		{name: "function call", payload: `{"type":"response.output_item.added","item":{"type":"function_call","name":"lookup"}}`, want: true},
		{name: "tool arguments", payload: `{"type":"response.function_call_arguments.delta","delta":"{}"}`, want: true},
		{
			name: "output in terminal frame", want: true, terminal: true,
			payload: `{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"hello"}]}]}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := "data: " + tc.payload + "\n\n"
			if !tc.terminal {
				upstream += "data: {\"type\":\"response.completed\",\"response\":{\"output\":[]}}\n\n"
			}
			stats, err := RelayNativeResponsesStream(io.Discard, strings.NewReader(upstream), nil)
			if err != nil || !stats.SawDone || !stats.SawUpstreamDone || stats.SawOutput != tc.want {
				t.Fatalf("stream diagnostics %+v, error %v", stats, err)
			}
		})
	}
}

func TestRelayNativeResponsesStreamFailedIsTerminalError(t *testing.T) {
	upstream := strings.Join([]string{
		`event: response.failed`,
		`data: {"type":"response.failed","response":{"status":"failed","error":{"code":"rate_limit_exceeded","message":"slow down"}}}`,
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
	if !stats.SawUpstreamDone || stats.SawDone || stats.SawOutput || stats.LastEvent != "response.failed" {
		t.Fatalf("stream diagnostics %+v", stats)
	}
	if !strings.Contains(out.String(), "response.failed") {
		t.Fatalf("failure event was not relayed: %s", out.String())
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
	if !stats.SawUpstreamDone || !stats.SawDone || stats.SawOutput || stats.LastEvent != "response.incomplete" {
		t.Fatalf("stream diagnostics %+v", stats)
	}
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
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","name":"mcp__fastctx__glob","call_id":"call_1","arguments":"{}"}]}}`,
		``,
	}, "\n")
	names := map[string]translate.ResponseToolName{"mcp__fastctx__glob": {Namespace: "mcp__fastctx", Name: "glob"}}
	var out bytes.Buffer
	if _, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), names); err != nil {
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
	frame := `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"function_call","name":"mcp__fastctx__glob"}]}}`
	var out bytes.Buffer
	if _, err := RelayNativeResponsesStream(&out, strings.NewReader("event: response.completed\n"+frame+"\n\n"), nil); err != nil {
		t.Fatal(err)
	}
	if out.String() != "event: response.completed\n"+frame+"\n\n" {
		t.Fatalf("frame not verbatim:\n%q", out.String())
	}
}

func TestRelayNativeResponsesStreamSkipsRemarsalWhenNameOnlyInArguments(t *testing.T) {
	// Flat name appears only inside tool arguments (user content). Restore must
	// report no-op and leave that frame's bytes untouched.
	delta := `data: {"type":"response.function_call_arguments.delta","delta":"{\"pattern\":\"mcp__fastctx__glob\"}"}`
	done := `data: {"type":"response.completed","response":{"status":"completed"}}`
	names := map[string]translate.ResponseToolName{"mcp__fastctx__glob": {Namespace: "mcp__fastctx", Name: "glob"}}
	upstream := "event: response.function_call_arguments.delta\n" + delta + "\n\n" +
		"event: response.completed\n" + done + "\n\n"
	var out bytes.Buffer
	if _, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), names); err != nil {
		t.Fatal(err)
	}
	wantPrefix := "event: response.function_call_arguments.delta\n" + delta + "\n\n"
	if !strings.HasPrefix(out.String(), wantPrefix) {
		t.Fatalf("arguments-only mention must stay verbatim:\n%q", out.String())
	}
}
