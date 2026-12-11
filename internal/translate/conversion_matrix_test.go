package translate

import (
	"encoding/json"
	"testing"
)

// This file is a deterministic conversion matrix. It is intentionally broader
// than the example-driven tests: each content block, role and protocol edge is
// crossed with the three upstream body builders. Fuzz tests at the bottom feed
// arbitrary JSON/SSE through the same invariants.

func TestAnthropicRequestMatrixValidBlocks(t *testing.T) {
	cases := []struct {
		name    string
		role    string
		content string
	}{
		{"plain text", "user", `"hello"`},
		{"text blocks", "user", `[{"type":"text","text":"a"},{"type":"text","text":"b"}]`},
		{"base64 image", "user", `[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]`},
		{"url image", "user", `[{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]`},
		{"text document", "user", `[{"type":"document","title":"notes","source":{"type":"text","media_type":"text/plain","data":"body"}}]`},
		{"pdf document", "user", `[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}]`},
		{"content document", "user", `[{"type":"document","source":{"type":"content","content":[{"type":"text","text":"nested"}]}}]`},
		{"url document", "user", `[{"type":"document","source":{"type":"url","url":"https://example.com/a.pdf"}}]`},
		{"tool use", "assistant", `[{"type":"tool_use","id":"toolu_1","name":"inspect","input":{"path":"x"}}]`},
		{"tool use empty input", "assistant", `[{"type":"tool_use","id":"toolu_2","name":"noop"}]`},
		{"tool result text", "user", `[{"type":"tool_result","tool_use_id":"toolu_1","content":"done"}]`},
		{"tool result image", "user", `[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"done"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]}]`},
		{"tool result document", "user", `[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"document","title":"doc","source":{"type":"text","media_type":"text/plain","data":"body"}}]}]`},
		{"tool result search", "user", `[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"search_result","title":"Go","source":"https://go.dev","content":"language"}]}]`},
		{"tool result tool reference", "user", `[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"tool_reference","tool_name":"TaskStop"}]}]`},
		{"tool result unknown", "user", `[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"custom_result","value":1}]}]`},
		{"server tool use", "assistant", `[{"type":"server_tool_use","id":"srv_1","name":"web_search","input":{"query":"go"}}]`},
		{"web search result", "user", `[{"type":"web_search_tool_result","tool_use_id":"srv_1","content":[{"type":"web_search_result","title":"Go","url":"https://go.dev","snippet":"language"}]}]`},
		{"mcp result", "user", `[{"type":"mcp_tool_result","tool_use_id":"srv_1","content":[{"type":"text","text":"mcp done"}]}]`},
		{"unknown block", "user", `[{"type":"container_upload","container_id":"c1","filename":"x.bin"}]`},
		{"thinking then text", "assistant", `[{"type":"thinking","thinking":"plan"},{"type":"text","text":"answer"}]`},
		{"redacted thinking then text", "assistant", `[{"type":"redacted_thinking","data":"opaque"},{"type":"text","text":"answer"}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			chat, err := TranslateAnthropicMessages(AnthropicMessagesRequest{
				Model:    "glm-5.2",
				Messages: []AnthropicMessage{{Role: tc.role, Content: json.RawMessage(tc.content)}},
			})
			if err != nil {
				t.Fatalf("translate %s: %v", tc.name, err)
			}
			assertChatRequestJSON(t, chat)
			assertAllUpstreamBodies(t, chat)
		})
	}
}

func TestAnthropicRequestMatrixRejectsMalformedWithoutPanic(t *testing.T) {
	cases := []struct {
		name    string
		role    string
		content string
	}{
		{"object content", "user", `{"text":"x"}`},
		{"number block", "user", `[1]`},
		{"tool use missing id", "assistant", `[{"type":"tool_use","name":"x","input":{}}]`},
		{"image missing source", "user", `[{"type":"image"}]`},
		{"image bad source", "user", `[{"type":"image","source":{"type":"base64","media_type":"image/png"}}]`},
		{"document bad source", "user", `[{"type":"document","source":{"type":"base64","media_type":"text/plain","data":"AAAA"}}]`},
		{"tool result missing id", "user", `[{"type":"tool_result","content":"x"}]`},
		{"unknown role", "employee", `"x"`},
		{"null content", "user", `null`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Fatalf("panic: %v", recovered)
				}
			}()
			_, err := TranslateAnthropicMessages(AnthropicMessagesRequest{
				Model:    "glm-5.2",
				Messages: []AnthropicMessage{{Role: tc.role, Content: json.RawMessage(tc.content)}},
			})
			if err == nil {
				t.Fatalf("malformed case %s unexpectedly succeeded", tc.name)
			}
		})
	}
}

func TestResponsesInputMatrix(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"string input", `"hello"`},
		{"message text", `[{"role":"user","content":"hello"}]`},
		{"message parts", `[{"role":"user","content":[{"type":"input_text","text":"a"},{"type":"input_image","image_url":"https://example.com/a.png"}]}]`},
		{"function call and output", `[{"type":"function_call","call_id":"call_1","name":"inspect","arguments":"{\"path\":\"x\"}"},{"type":"function_call_output","call_id":"call_1","output":"done"}]`},
		{"custom call", `[{"type":"custom_tool_call","call_id":"call_2","name":"shell","input":"ls"},{"type":"custom_tool_call_output","call_id":"call_2","output":"ok"}]`},
		{"reasoning then assistant", `[{"type":"reasoning","summary":[{"type":"summary_text","text":"plan"}]},{"role":"assistant","content":"answer"}]`},
		{"pdf input file", `[{"type":"input_file","filename":"a.pdf","file_data":"data:application/pdf;base64,JVBERi0="}]`},
		{"text input file", `[{"type":"input_file","filename":"a.txt","file_data":"data:text/plain;base64,aGVsbG8="}]`},
		{"additional tools", `[{"type":"additional_tools","tools":[{"type":"function","name":"x","parameters":{"type":"object"}}]},{"role":"user","content":"go"}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			chat, err := TranslateResponses(ResponsesRequest{
				Model: "glm-5.2",
				Input: json.RawMessage(tc.raw),
			})
			if err != nil {
				t.Fatalf("translate responses %s: %v", tc.name, err)
			}
			assertChatRequestJSON(t, chat)
			assertAllUpstreamBodies(t, chat)
		})
	}
}

func TestUpstreamBodyMatrix(t *testing.T) {
	cases := []struct {
		name     string
		messages []ChatMessage
		topK     string
		thinking string
	}{
		{"user text", []ChatMessage{{Role: "user", Content: "hi"}}, "", ""},
		{"assistant first", []ChatMessage{{Role: "assistant", Content: "answer"}}, "", ""},
		{"assistant tool call", []ChatMessage{{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"t1","type":"function","function":{"name":"inspect","arguments":"{\"path\":\"x\"}"}}]`)}}, "", ""},
		{"tool result", []ChatMessage{{Role: "tool", Name: "inspect", ToolCallID: "t1", Content: "done"}}, "", ""},
		{"tool result image", []ChatMessage{{Role: "tool", ToolCallID: "t1", Content: "done", ToolResultImages: []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}}}}}, "", ""},
		{"file part", []ChatMessage{{Role: "user", Content: []any{map[string]any{"type": "file", "file": map[string]any{"filename": "a.pdf", "file_data": "data:application/pdf;base64,JVBERi0="}}}}}, "", ""},
		{"image part", []ChatMessage{{Role: "user", Content: []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}}}}}, "", ""},
		{"top k thinking", []ChatMessage{{Role: "user", Content: "hi"}}, `5`, `{"type":"enabled","budget_tokens":1024}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := ChatRequest{Model: "m", Messages: tc.messages, Stream: true}
			if tc.topK != "" {
				req.TopK = json.RawMessage(tc.topK)
			}
			if tc.thinking != "" {
				req.Thinking = json.RawMessage(tc.thinking)
			}
			assertAllUpstreamBodies(t, req)
		})
	}
}

func assertChatRequestJSON(t *testing.T, chat ChatRequest) {
	t.Helper()
	encoded, err := json.Marshal(chat)
	if err != nil {
		t.Fatalf("chat request does not marshal: %v", err)
	}
	if !json.Valid(encoded) {
		t.Fatalf("chat request is invalid JSON: %s", encoded)
	}
}

func assertAllUpstreamBodies(t *testing.T, req ChatRequest) {
	t.Helper()
	for _, protocol := range []UpstreamProtocol{UpstreamOpenAI, UpstreamAnthropic, UpstreamResponses} {
		raw, err := BuildUpstreamBody(protocol, req, "upstream-model")
		if err != nil {
			t.Fatalf("build %s: %v", protocol, err)
		}
		if !json.Valid(raw) {
			t.Fatalf("build %s invalid JSON: %s", protocol, raw)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("build %s not an object: %v (%s)", protocol, err, raw)
		}
		if body["model"] != "upstream-model" {
			t.Fatalf("build %s model = %#v", protocol, body["model"])
		}
		switch protocol {
		case UpstreamOpenAI:
			if _, ok := body["messages"].([]any); !ok {
				t.Fatalf("openai body has no messages array: %s", raw)
			}
		case UpstreamAnthropic:
			if _, ok := body["messages"].([]any); !ok {
				t.Fatalf("anthropic body has no messages array: %s", raw)
			}
		case UpstreamResponses:
			if _, ok := body["input"]; !ok {
				t.Fatalf("responses body has no input: %s", raw)
			}
		}
	}
}

func FuzzTranslateAnthropicMessages(f *testing.F) {
	for _, seed := range []string{
		`{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"document","source":{"type":"text","data":"body"}}]}]}`,
		`{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"x","input":{}}]}]}`,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[]}]}]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		var request AnthropicMessagesRequest
		if json.Unmarshal(raw, &request) != nil {
			return
		}
		chat, err := TranslateAnthropicMessages(request)
		if err != nil {
			return
		}
		assertChatRequestJSON(t, chat)
		for _, protocol := range []UpstreamProtocol{UpstreamOpenAI, UpstreamAnthropic, UpstreamResponses} {
			if body, err := BuildUpstreamBody(protocol, chat, "m"); err == nil && !json.Valid(body) {
				t.Fatalf("build %s invalid JSON: %s", protocol, body)
			}
		}
	})
}

func FuzzBuildUpstreamBody(f *testing.F) {
	for _, seed := range []string{
		`{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"m","messages":[{"role":"assistant","tool_calls":[{"id":"t","type":"function","function":{"name":"x","arguments":"{}"}}]}]}`,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		var request ChatRequest
		if json.Unmarshal(raw, &request) != nil {
			return
		}
		for _, protocol := range []UpstreamProtocol{UpstreamOpenAI, UpstreamAnthropic, UpstreamResponses} {
			body, err := BuildUpstreamBody(protocol, request, "m")
			if err == nil && !json.Valid(body) {
				t.Fatalf("build %s invalid JSON: %s", protocol, body)
			}
		}
	})
}
