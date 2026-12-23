package gateway

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRelayOpenAIStreamCollectsMultilineUsageAndFinishReason(t *testing.T) {
	input := "event: message\n" +
		"data: {\"id\":\"chunk\",\"choices\":[\n" +
		"data: {\"index\":0,\"delta\":{\"content\":\"hello\"},\"finish_reason\":\"stop\"}],\n" +
		"data: \"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n" +
		"data: [DONE]\n\n"
	out := httptest.NewRecorder()
	stats, err := relayOpenAIStreamWithUsageSource(out, bytes.NewBufferString(input), nil, "upstream")
	if err != nil {
		t.Fatal(err)
	}
	if out.Body.String() != input {
		t.Fatalf("multiline OpenAI relay changed bytes:\n got %q\nwant %q", out.Body.String(), input)
	}
	if stats.FinishReason != "stop" {
		t.Fatalf("finish reason = %q, want stop", stats.FinishReason)
	}
	if stats.PromptTokens == nil || *stats.PromptTokens != 3 || stats.CompletionTokens == nil || *stats.CompletionTokens != 2 {
		t.Fatalf("tokens = %v/%v, want 3/2", stats.PromptTokens, stats.CompletionTokens)
	}
	if stats.FirstTokenAt == nil || !stats.SawDone {
		t.Fatalf("firstToken=%v sawDone=%v", stats.FirstTokenAt, stats.SawDone)
	}
}

func TestRelayOpenAIStreamNormalizesMultilineToolCallFrame(t *testing.T) {
	input := "data: {\"id\":\"chunk\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\n" +
		"data: \"name\":\"foo_bar\",\"arguments\":\"{\\\"path\\\":\\\"a.go\\\"}\"}}]} ,\"finish_reason\":\"tool_calls\"}]}\n\n" +
		"data: [DONE]\n\n"
	out := httptest.NewRecorder()
	stats, err := relayOpenAIStreamWithUsageSource(out, strings.NewReader(input), map[string]string{"foo_bar": "foo.bar"}, "upstream")
	if err != nil {
		t.Fatal(err)
	}
	if !stats.SawDone || stats.FinishReason != "tool_calls" {
		t.Fatalf("stats = %+v", stats)
	}
	var names []string
	var arguments []string
	for _, line := range strings.Split(out.Body.String(), "\n") {
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						Function struct {
							Name      string `json:"name"`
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
				names = append(names, call.Function.Name)
				arguments = append(arguments, call.Function.Arguments)
			}
		}
	}
	if len(names) != 1 || names[0] != "foo.bar" {
		t.Fatalf("tool names = %#v, body=%s", names, out.Body.String())
	}
	if len(arguments) != 1 || !json.Valid([]byte(arguments[0])) || arguments[0] != `{"path":"a.go"}` {
		t.Fatalf("arguments = %#v", arguments)
	}
}

func TestClassifyStreamSSEErrorPrioritizesStrongSignals(t *testing.T) {
	if err := classifyStreamSSEError("message", `{"choices":[],"error":{"code":"rate_limit_exceeded","message":"slow down"}}`); err == nil {
		t.Fatal("error alongside choices must be classified")
	}
	if err := classifyStreamSSEError("message", `{"error":null,"message":null}`); err != nil {
		t.Fatalf("null error fields must not be classified: %v", err)
	}
}

func TestRelayOpenAIStreamClassifiesMultilineErrorPayload(t *testing.T) {
	input := "data: {\"code\":4008,\n" +
		"data: \"message\":\"Your requests have exceeded the quota.\"}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"must not pass\"}}]}\n\n"
	out := httptest.NewRecorder()
	if _, err := relayOpenAIStreamWithUsageSource(out, strings.NewReader(input), nil, "upstream"); err == nil {
		t.Fatal("expected multiline quota frame to terminate the relay")
	}
	if strings.Contains(out.Body.String(), "must not pass") {
		t.Fatalf("trailing frames were relayed after terminal error: %s", out.Body.String())
	}
	if !strings.Contains(out.Body.String(), `"kind":"quota"`) {
		t.Fatalf("structured quota error missing: %s", out.Body.String())
	}
}
