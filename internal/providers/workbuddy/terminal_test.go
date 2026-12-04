package workbuddy

import (
	"bytes"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// A 200 response whose only terminal signal is an error frame must never be
// aggregated into a successful completion, even when a [DONE] follows it.
func TestAggregateFailsOnErrorFrameBeforeDone(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"partial"}}]}`,
		`data: {"error":{"type":"invalid_request_error","message":"bad input"}}`,
		`data: [DONE]`,
	}, "\n\n") + "\n\n"
	_, err := Aggregate(strings.NewReader(stream))
	if err == nil {
		t.Fatal("error frame was aggregated as success")
	}
	var providerErr *providers.Error
	if !errors.As(err, &providerErr) || !strings.Contains(providerErr.Message, "bad input") {
		t.Fatalf("err=%v", err)
	}
}

func TestAggregateFailsOnBareCodeMessageFrame(t *testing.T) {
	stream := `data: {"code":11148,"msg":"tool calls do not match"}` + "\n\n" + `data: [DONE]` + "\n\n"
	_, err := Aggregate(strings.NewReader(stream))
	if err == nil || !strings.Contains(err.Error(), "tool calls do not match") {
		t.Fatalf("bare code/message frame was not terminal: %v", err)
	}
}

// The sanitizer must pass the failure frame through instead of dropping it and
// forwarding the later [DONE] as the only terminal signal.
func TestCopySanitizedSSEPreservesErrorFrame(t *testing.T) {
	input := strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"partial"}}]}`,
		`data: {"error":{"type":"rate_limit_error","message":"slow down"}}`,
		`data: [DONE]`,
	}, "\n\n") + "\n\n"
	var out bytes.Buffer
	err := copySanitizedSSE(strings.NewReader(input), &out)
	if err == nil {
		t.Fatal("copySanitizedSSE must fail on an error frame")
	}
	if !strings.Contains(out.String(), "slow down") {
		t.Fatalf("failure frame was dropped: %q", out.String())
	}
	if strings.Contains(out.String(), "[DONE]") {
		t.Fatalf("success terminator was forwarded after a failure: %q", out.String())
	}
}

func TestCopySanitizedSSEKeepsOrdinaryChunks(t *testing.T) {
	input := `data: {"choices":[{"delta":{"content":"ok"}}]}` + "\n\n" + `data: [DONE]` + "\n\n"
	var out bytes.Buffer
	if err := copySanitizedSSE(strings.NewReader(input), &out); err != nil {
		t.Fatalf("ordinary stream failed: %v", err)
	}
	if !strings.Contains(out.String(), `"ok"`) || strings.Count(out.String(), "[DONE]") != 1 {
		t.Fatalf("ordinary stream was changed: %q", out.String())
	}
}

func TestClassifiedErrorPreservesRetryAfterHeader(t *testing.T) {
	headers := make(http.Header)
	headers.Set("Retry-After", "7")
	err := classifiedError(http.StatusTooManyRequests, []byte(`{"message":"slow down"}`), headers)
	var providerErr *providers.Error
	if !errors.As(err, &providerErr) {
		t.Fatalf("err type = %T", err)
	}
	if providerErr.RetryAfter != 7*time.Second {
		t.Fatalf("retry after = %v", providerErr.RetryAfter)
	}
}

// A legal SSE frame can split its JSON across multiple data: lines. Splitting
// the lines apart used to lose the error entirely and let a later [DONE] win.
func TestMultiLineErrorFrameStaysTerminal(t *testing.T) {
	input := "data: {\"error\":{\"type\":\"invalid_request_error\",\n" +
		"data: \"message\":\"bad input\"}}\n\n" +
		"data: [DONE]\n\n"
	if _, err := Aggregate(strings.NewReader(input)); err == nil || !strings.Contains(err.Error(), "bad input") {
		t.Fatalf("aggregate lost a multi-line error frame: %v", err)
	}
	var out bytes.Buffer
	if err := copySanitizedSSE(strings.NewReader(input), &out); err == nil {
		t.Fatalf("sanitizer accepted a multi-line error frame: %q", out.String())
	}
	if !strings.Contains(out.String(), "bad input") {
		t.Fatalf("sanitizer dropped the multi-line error frame: %q", out.String())
	}
	if strings.Contains(out.String(), "[DONE]") {
		t.Fatalf("success terminator followed the multi-line error: %q", out.String())
	}
}

func TestAggregateKeepsToolCallsByStableIDWhenIndexReused(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"first","arguments":"{\"a\":"}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"arguments":"1}"}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_2","type":"function","function":{"name":"second","arguments":"{}"}}]}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`data: [DONE]`,
	}, "\n\n") + "\n\n"
	aggregate, err := Aggregate(strings.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	calls, _ := aggregate["choices"].([]map[string]any)[0]["message"].(map[string]any)["tool_calls"].([]any)
	if len(calls) != 2 {
		t.Fatalf("index reuse collapsed calls: %#v", calls)
	}
	first, _ := calls[0].(map[string]any)
	second, _ := calls[1].(map[string]any)
	if first["id"] != "call_1" || second["id"] != "call_2" {
		t.Fatalf("call ids = %#v", calls)
	}
}

func TestAggregateAdoptsLateToolCallID(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"type":"function","function":{"name":"lookup","arguments":"{}"}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_late"}]}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`data: [DONE]`,
	}, "\n\n") + "\n\n"
	aggregate, err := Aggregate(strings.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	calls, _ := aggregate["choices"].([]map[string]any)[0]["message"].(map[string]any)["tool_calls"].([]any)
	if len(calls) != 1 {
		t.Fatalf("late id duplicated call: %#v", calls)
	}
	call, _ := calls[0].(map[string]any)
	if call["id"] != "call_late" {
		t.Fatalf("late id not adopted: %#v", call)
	}
}
