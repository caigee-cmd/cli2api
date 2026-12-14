package translate

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTranslateResponsesDropsOrphanToolChoiceWhenToolsEmpty(t *testing.T) {
	chat, err := TranslateResponses(ResponsesRequest{
		Model:      "devin/gpt-5-6-sol",
		Input:      json.RawMessage(`[{"role":"user","content":[{"type":"input_text","text":"compact this conversation"}]}]`),
		Tools:      json.RawMessage(`[{"type":"mcp","server_label":"codex_app"},{"type":"web_search"}]`),
		ToolChoice: json.RawMessage(`{"type":"function","name":"exec_command"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(chat.Tools) > 0 {
		t.Fatalf("tools=%s want empty after hosted shells drop", chat.Tools)
	}
	if len(chat.ToolChoice) > 0 {
		t.Fatalf("tool_choice=%s want dropped", chat.ToolChoice)
	}
}

func TestValidateChatRequestDropsOrphanToolChoice(t *testing.T) {
	req := ChatRequest{
		Model:      "devin/gpt-5-6-sol",
		Messages:   []ChatMessage{{Role: "user", Content: "compact"}},
		ToolChoice: json.RawMessage(`"auto"`),
	}
	if err := ValidateChatRequest(&req); err != nil {
		t.Fatal(err)
	}
	if len(req.ToolChoice) > 0 {
		t.Fatalf("tool_choice=%s want dropped", req.ToolChoice)
	}
}

func TestTranslateResponsesUnquotesFunctionCallArguments(t *testing.T) {
	request := ResponsesRequest{
		Model: "qoder/glm-5.2",
		Input: json.RawMessage(`[{
			"type":"function_call",
			"call_id":"call_1",
			"name":"weather",
			"arguments":"{\"city\":\"Shanghai\"}"
		}]`),
	}
	chat, err := TranslateResponses(request)
	if err != nil {
		t.Fatal(err)
	}
	var calls []struct {
		Function struct {
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	if err := json.Unmarshal(chat.Messages[0].ToolCalls, &calls); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].Function.Arguments != `{"city":"Shanghai"}` {
		t.Fatalf("calls=%s", chat.Messages[0].ToolCalls)
	}
}

func TestTranslateResponsesSkipsInvalidFunctionCallHistory(t *testing.T) {
	request := ResponsesRequest{
		Model: "qoder/deepseek-flash",
		Input: json.RawMessage(`[
			{"role":"user","content":"before"},
			{"type":"function_call","call_id":"call_bad","name":"mcp__fastctx__read","arguments":"{\"path\":\"x\",\"error_retry:: 240}"},
			{"type":"function_call_output","call_id":"call_bad","output":"unsupported call: mcp__fastctx__read"},
			{"role":"user","content":"continue"}
		]`),
	}
	chat, err := TranslateResponses(request)
	if err != nil {
		t.Fatal(err)
	}
	if len(chat.Messages) != 2 {
		t.Fatalf("messages=%#v", chat.Messages)
	}
	for _, message := range chat.Messages {
		if message.Role == "tool" || len(message.ToolCalls) > 0 {
			t.Fatalf("invalid tool history was retained: %#v", chat.Messages)
		}
	}
}

func TestTranslateAnthropicToolResultLiftsImages(t *testing.T) {
	request := AnthropicMessagesRequest{
		Model: "qoder/glm-5.2",
		Messages: []AnthropicMessage{
			{Role: "assistant", Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"inspect","input":{}}]`)},
			{Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"done"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]}]`)},
		},
	}
	chat, err := TranslateAnthropicMessages(request)
	if err != nil {
		t.Fatal(err)
	}
	if chat.Protocol != "anthropic_messages" {
		t.Fatalf("protocol = %q", chat.Protocol)
	}
	if len(chat.Messages) != 2 || chat.Messages[1].Role != "tool" {
		t.Fatalf("messages=%#v", chat.Messages)
	}
	parts := chat.Messages[1].ToolResultImages
	if len(parts) != 1 {
		t.Fatalf("tool result images=%#v", parts)
	}
	image, ok := parts[0].(map[string]any)
	if !ok || image["type"] != "image_url" {
		t.Fatalf("image part=%#v", parts[0])
	}
}

func TestTranslatedImageOnlyRequestsProduceContentSessionSeed(t *testing.T) {
	anthropic, err := TranslateAnthropicMessages(AnthropicMessagesRequest{
		Model: "glm-5.2",
		Messages: []AnthropicMessage{
			{Role: "user", Content: json.RawMessage(`[{"type":"image","source":{"type":"url","url":"https://example.com/cat.png"}}]`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	anthropicSeed := ContentSessionSeed(anthropic)
	if anthropicSeed == "" {
		t.Fatalf("anthropic image-only seed empty; content=%#v", anthropic.Messages[0].Content)
	}
	anthropicLater, err := TranslateAnthropicMessages(AnthropicMessagesRequest{
		Model: "glm-5.2",
		Messages: []AnthropicMessage{
			{Role: "user", Content: json.RawMessage(`[{"type":"image","source":{"type":"url","url":"https://example.com/cat.png"}}]`)},
			{Role: "assistant", Content: json.RawMessage(`[{"type":"text","text":"a cat"}]`)},
			{Role: "user", Content: json.RawMessage(`[{"type":"text","text":"what color?"}]`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ContentSessionSeed(anthropicLater) != anthropicSeed {
		t.Fatalf("anthropic later turn changed seed:\nfirst=%q\nlater=%q", anthropicSeed, ContentSessionSeed(anthropicLater))
	}

	responses, err := TranslateResponses(ResponsesRequest{
		Model: "glm-5.2",
		Input: json.RawMessage(`[{"role":"user","content":[{"type":"input_image","image_url":"https://example.com/cat.png"}]}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	responsesSeed := ContentSessionSeed(responses)
	if responsesSeed == "" {
		t.Fatalf("responses image-only seed empty; content=%#v", responses.Messages[0].Content)
	}
	responsesLater, err := TranslateResponses(ResponsesRequest{
		Model: "glm-5.2",
		Input: json.RawMessage(`[
				{"role":"user","content":[{"type":"input_image","image_url":"https://example.com/cat.png"}]},
				{"role":"assistant","content":[{"type":"output_text","text":"a cat"}]},
				{"role":"user","content":[{"type":"input_text","text":"what color?"}]}
			]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if ContentSessionSeed(responsesLater) != responsesSeed {
		t.Fatalf("responses later turn changed seed:\nfirst=%q\nlater=%q", responsesSeed, ContentSessionSeed(responsesLater))
	}

	otherAnthropic, err := TranslateAnthropicMessages(AnthropicMessagesRequest{
		Model: "glm-5.2",
		Messages: []AnthropicMessage{
			{Role: "user", Content: json.RawMessage(`[{"type":"image","source":{"type":"url","url":"https://example.com/dog.png"}}]`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ContentSessionSeed(otherAnthropic) == anthropicSeed {
		t.Fatal("different anthropic images must not share a seed")
	}
}

func TestTranslateAnthropicToolReferenceDegradesToText(t *testing.T) {
	request := AnthropicMessagesRequest{
		Model: "deepseek-flash",
		Messages: []AnthropicMessage{
			{Role: "assistant", Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"ToolSearch","input":{"query":"stop task"}}]`)},
			{Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"tool_reference","tool_name":"TaskStop"}]}]`)},
			{Role: "user", Content: json.RawMessage(`[{"type":"text","text":"continue"}]`)},
		},
	}
	chat, err := TranslateAnthropicMessages(request)
	if err != nil {
		t.Fatal(err)
	}
	if len(chat.Messages) != 3 || chat.Messages[1].Role != "tool" {
		t.Fatalf("messages=%#v", chat.Messages)
	}
	got := ContentToString(chat.Messages[1].Content)
	if !strings.Contains(got, "TaskStop") {
		t.Fatalf("tool reference lost: %#v", chat.Messages[1].Content)
	}
	if chat.Messages[2].Role != "user" || ContentToString(chat.Messages[2].Content) != "continue" {
		t.Fatalf("trailing user message=%#v", chat.Messages[2])
	}

	unnamed := AnthropicMessagesRequest{
		Model: "deepseek-flash",
		Messages: []AnthropicMessage{
			{Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_2","content":[{"type":"tool_reference"}]}]`)},
		},
	}
	chat, err = TranslateAnthropicMessages(unnamed)
	if err != nil {
		t.Fatal(err)
	}
	if ContentToString(chat.Messages[0].Content) == "" {
		t.Fatalf("unnamed tool reference must still render text: %#v", chat.Messages[0].Content)
	}
}

func TestTranslateResponsesInputFileBecomesPDFPart(t *testing.T) {
	chat, err := TranslateResponses(ResponsesRequest{
		Model: "glm-5.2",
		Input: json.RawMessage(`[{"type":"input_file","filename":"paper.pdf","file_data":"data:application/pdf;base64,JVBERi0="}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	parts, ok := chat.Messages[0].Content.([]any)
	if !ok || len(parts) != 1 {
		t.Fatalf("content=%#v", chat.Messages[0].Content)
	}
	part, _ := parts[0].(map[string]any)
	file, _ := part["file"].(map[string]any)
	if part["type"] != "file" || file["filename"] != "paper.pdf" {
		t.Fatalf("file part=%#v", parts[0])
	}
}

func TestTranslateAnthropicUnknownBlockDegradesWithoutFailing(t *testing.T) {
	chat, err := TranslateAnthropicMessages(AnthropicMessagesRequest{
		Model: "glm-5.2",
		Messages: []AnthropicMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"container_upload","container_id":"c1","filename":"x.bin"}]`),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := ContentToString(chat.Messages[0].Content); !strings.Contains(got, "container_upload") {
		t.Fatalf("unknown block marker=%q", got)
	}
}

func TestTranslateAnthropicEmptyToolResultGetsPlaceholder(t *testing.T) {
	chat, err := TranslateAnthropicMessages(AnthropicMessagesRequest{
		Model: "glm-5.2",
		Messages: []AnthropicMessage{
			{Role: "assistant", Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"noop","input":{}}]`)},
			{Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":""}]`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := ContentToString(chat.Messages[1].Content); got != "(no output)" {
		t.Fatalf("empty tool result = %q, want placeholder", got)
	}
}

func TestTranslateResponsesInputTextFileDecodesToText(t *testing.T) {
	chat, err := TranslateResponses(ResponsesRequest{
		Model: "glm-5.2",
		Input: json.RawMessage(`[{"type":"input_file","filename":"notes.txt","file_data":"data:text/plain;base64,aGVsbG8="}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := ContentToString(chat.Messages[0].Content); got != "hello" {
		t.Fatalf("text file content = %q", got)
	}
}

func TestTranslateAnthropicToolResultCarriesToolName(t *testing.T) {
	chat, err := TranslateAnthropicMessages(AnthropicMessagesRequest{
		Model: "glm-5.2",
		Messages: []AnthropicMessage{
			{Role: "assistant", Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"inspect","input":{}}]`)},
			{Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":"done"}]`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(chat.Messages) != 2 || chat.Messages[1].Role != "tool" {
		t.Fatalf("messages=%#v", chat.Messages)
	}
	if chat.Messages[1].Name != "inspect" {
		t.Fatalf("tool result name=%q, want inspect", chat.Messages[1].Name)
	}
}

func TestTranslateAnthropicTextDocumentBecomesText(t *testing.T) {
	chat, err := TranslateAnthropicMessages(AnthropicMessagesRequest{
		Model: "glm-5.2",
		Messages: []AnthropicMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"document","title":"notes.txt","source":{"type":"text","media_type":"text/plain","data":"hello document"}}]`),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := ContentToString(chat.Messages[0].Content)
	if !strings.Contains(got, "notes.txt") || !strings.Contains(got, "hello document") {
		t.Fatalf("document text lost: %q", got)
	}
}

func TestTranslateAnthropicPDFDocumentBecomesFilePart(t *testing.T) {
	chat, err := TranslateAnthropicMessages(AnthropicMessagesRequest{
		Model: "glm-5.2",
		Messages: []AnthropicMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}]`),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	parts, ok := chat.Messages[0].Content.([]any)
	if !ok || len(parts) != 1 {
		t.Fatalf("content=%#v", chat.Messages[0].Content)
	}
	part, _ := parts[0].(map[string]any)
	file, _ := part["file"].(map[string]any)
	if part["type"] != "file" || file["file_data"] != "data:application/pdf;base64,JVBERi0=" {
		t.Fatalf("file part=%#v", parts[0])
	}
}

func TestTranslateAnthropicServerToolBlocksDegradeToText(t *testing.T) {
	chat, err := TranslateAnthropicMessages(AnthropicMessagesRequest{
		Model: "glm-5.2",
		Messages: []AnthropicMessage{
			{Role: "assistant", Content: json.RawMessage(`[{"type":"server_tool_use","id":"srv_1","name":"web_search","input":{"query":"go"}}]`)},
			{Role: "user", Content: json.RawMessage(`[{"type":"web_search_tool_result","tool_use_id":"srv_1","content":[{"type":"web_search_result","title":"Go","url":"https://go.dev","snippet":"The Go language"}]}]`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(chat.Messages) != 2 {
		t.Fatalf("messages=%#v", chat.Messages)
	}
	if got := ContentToString(chat.Messages[0].Content); !strings.Contains(got, "web_search") {
		t.Fatalf("server tool marker=%q", got)
	}
	if got := ContentToString(chat.Messages[1].Content); !strings.Contains(got, "go.dev") || !strings.Contains(got, "The Go language") {
		t.Fatalf("web search result lost: %q", got)
	}
}

func TestTranslateAnthropicKeepsInBandSystemMessages(t *testing.T) {
	chat, err := TranslateAnthropicMessages(AnthropicMessagesRequest{
		Model:  "glm-5.2",
		System: json.RawMessage(`"top level"`),
		Messages: []AnthropicMessage{
			{Role: "user", Content: json.RawMessage(`"first"`)},
			{Role: "SYSTEM", Content: json.RawMessage(`[{"type":"text","text":"reminder"}]`)},
			{Role: "assistant", Content: json.RawMessage(`"reply"`)},
			{Role: "system", Content: json.RawMessage(`""`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(MessageRoles(chat.Messages), ","); got != "system,user,system,assistant" {
		t.Fatalf("roles=%s", got)
	}
	if ContentToString(chat.Messages[2].Content) != "reminder" {
		t.Fatalf("in-band system content=%#v", chat.Messages[2].Content)
	}

	toolBlock := AnthropicMessagesRequest{
		Model:    "glm-5.2",
		Messages: []AnthropicMessage{{Role: "system", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":"x"}]`)}},
	}
	if _, err := TranslateAnthropicMessages(toolBlock); err == nil {
		t.Fatal("system message carrying a tool block must be rejected")
	}
	unknownRole := AnthropicMessagesRequest{
		Model:    "glm-5.2",
		Messages: []AnthropicMessage{{Role: "employee", Content: json.RawMessage(`"x"`)}},
	}
	if _, err := TranslateAnthropicMessages(unknownRole); err == nil {
		t.Fatal("unknown role must be rejected")
	}
}
