package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/toolcall"
)

func canonicalRequest(t *testing.T, tools, choice string) toolcall.Request {
	t.Helper()
	request, err := toolcall.ParseRequest(toolcall.ProtocolChat, json.RawMessage(tools), json.RawMessage(choice), nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func TestRelayOpenAIStreamCanonicalKeepsSameIndexCallsSeparate(t *testing.T) {
	request := canonicalRequest(t, `[{"type":"function","function":{"name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}]`, "")
	body := strings.Join([]string{
		`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a\"}"}}]}}]}`,
		"",
		`data: {"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_2","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"b\"}"}}]},"finish_reason":"tool_calls"}]}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")
	recorder := httptest.NewRecorder()
	stats, err := RelayOpenAIStream(recorder, strings.NewReader(body), request)
	if err != nil {
		t.Fatal(err)
	}
	if !stats.DownstreamDone || stats.FinishReason != "tool_calls" {
		t.Fatalf("stats = %+v body=%s", stats, recorder.Body.String())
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
	if len(arguments) != 2 || arguments[0] != `{"path":"a"}` || arguments[1] != `{"path":"b"}` {
		t.Fatalf("arguments = %#v", arguments)
	}
}

func TestRelayOpenAIStreamCanonicalRequiredWithoutCallFailsWithoutDone(t *testing.T) {
	request := canonicalRequest(t, `[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}]`, `"required"`)
	body := "data: {\"choices\":[{\"delta\":{\"content\":\"no tool\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	recorder := httptest.NewRecorder()
	stats, err := RelayOpenAIStream(recorder, strings.NewReader(body), request)
	if err == nil {
		t.Fatalf("expected required-choice violation; body=%s", recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "data: [DONE]") {
		t.Fatalf("failure must not synthesize [DONE]: %s", recorder.Body.String())
	}
	if stats.DownstreamDone {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestRelayOpenAIStreamCanonicalTruncatedArgumentsFail(t *testing.T) {
	request := canonicalRequest(t, `[{"type":"function","function":{"name":"run","parameters":{"type":"object","properties":{"cmd":{"type":"string"}},"required":["cmd"]}}}]`, "")
	body := "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"run\",\"arguments\":\"{\\\"cmd\\\":\\\"rm -rf\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n"
	recorder := httptest.NewRecorder()
	_, err := RelayOpenAIStream(recorder, strings.NewReader(body), request)
	if err == nil {
		t.Fatal("expected truncated arguments to fail")
	}
	if strings.Contains(recorder.Body.String(), `"finish_reason":"tool_calls"`) {
		t.Fatalf("failure must not emit a success finish: %s", recorder.Body.String())
	}
}

func TestRelayAnthropicStreamCanonicalBuffersToolBlocksUntilValid(t *testing.T) {
	request := canonicalRequest(t, `[{"type":"function","function":{"name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}]`, "")
	body := strings.Join([]string{
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"read_file","arguments":"{\"path\":"}}]}}]}`,
		"",
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"arguments":"\"a\"}"}}]},"finish_reason":"tool_calls"}]}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")
	recorder := httptest.NewRecorder()
	stats, err := RelayAnthropicStream(recorder, strings.NewReader(body), "req", "model", request)
	if err != nil {
		t.Fatal(err)
	}
	if !stats.DownstreamDone {
		t.Fatalf("stats = %+v", stats)
	}
	output := recorder.Body.String()
	if !strings.Contains(output, `"id":"call_1"`) || !strings.Contains(output, `"name":"read_file"`) || !strings.Contains(output, `"partial_json":"{\"path\":\"a\"}"`) {
		t.Fatalf("canonical tool block missing: %s", output)
	}
	if strings.Contains(output, "event: error") {
		t.Fatalf("valid turn emitted an error: %s", output)
	}
}

func TestRelayResponsesStreamCanonicalKeepsCallIDAndArguments(t *testing.T) {
	request, err := toolcall.ParseRequest(toolcall.ProtocolResponses, json.RawMessage(`[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}]`), nil, nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Join([]string{
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"read_file","arguments":"{\"path\":"}}]}}]}`,
		"",
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"arguments":"\"a\"}"}}]},"finish_reason":"tool_calls"}]}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")
	recorder := httptest.NewRecorder()
	stats, err := RelayResponsesStream(recorder, strings.NewReader(body), "req", "model", nil, request)
	if err != nil {
		t.Fatal(err)
	}
	if !stats.DownstreamDone || stats.FinishReason != "tool_calls" {
		t.Fatalf("stats = %+v", stats)
	}
	output := recorder.Body.String()
	if !strings.Contains(output, `"call_id":"call_1"`) || !strings.Contains(output, `"name":"read_file"`) || !strings.Contains(output, `"arguments":"{\"path\":\"a\"}"`) {
		t.Fatalf("canonical Responses item missing: %s", output)
	}
	if strings.Contains(output, "event: error") {
		t.Fatalf("valid turn emitted an error: %s", output)
	}
}

func TestRelayAnthropicStreamCanonicalChoiceNoneViolation(t *testing.T) {
	request := canonicalRequest(t, `[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}]`, `"none"`)
	body := "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n"
	recorder := httptest.NewRecorder()
	stats, err := RelayAnthropicStream(recorder, strings.NewReader(body), "req", "model", request)
	if err == nil {
		t.Fatal("expected none-choice violation")
	}
	if stats.DownstreamDone {
		t.Fatalf("stats = %+v", stats)
	}
	if !strings.Contains(recorder.Body.String(), "event: error") {
		t.Fatalf("missing error event: %s", recorder.Body.String())
	}
}
