package translate

import (
	"encoding/json"
	"strings"
	"testing"
)

func decodeJSONObject(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("invalid JSON object: %v (%s)", err, raw)
	}
	return body
}

func TestProtocolMatrixChatFeaturesAcrossUpstreams(t *testing.T) {
	raw := []byte(`{
		"model":"m","stream":true,
		"messages":[
			{"role":"system","content":"rules"},
			{"role":"user","content":[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]},
			{"role":"assistant","tool_calls":[
				{"id":"t1","type":"function","function":{"name":"inspect","arguments":"{\"path\":\"x\"}"}},
				{"id":"t2","type":"function","function":{"name":"inspect","arguments":"{\"path\":\"y\"}"}}
			]},
			{"role":"tool","tool_call_id":"t1","content":"done","tool_result_images":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]},
			{"role":"tool","tool_call_id":"t2","content":"second"}
		],
		"tools":[
			{"type":"function","function":{"name":"inspect","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}},
			{"type":"function","function":{"name":"other","parameters":{"type":"object"}}}
		],
		"tool_choice":"auto","parallel_tool_calls":true,
		"response_format":{"type":"json_schema","json_schema":{"name":"out","schema":{"type":"object"},"strict":true}},
		"reasoning_effort":"high","temperature":0.3,"top_p":0.9,"max_tokens":512
	}`)
	chat, err := ParseChat(raw)
	if err != nil {
		t.Fatalf("parse chat: %v", err)
	}
	if len(chat.Messages) != 5 || len(chat.Tools) == 0 || chat.ParallelToolCalls == nil || !*chat.ParallelToolCalls {
		t.Fatalf("chat request lost fields: %+v", chat)
	}

	openaiRaw, err := BuildUpstreamBody(UpstreamOpenAI, chat, "m")
	if err != nil {
		t.Fatal(err)
	}
	openaiBody := decodeJSONObject(t, openaiRaw)
	if openaiBody["stream"] != true || openaiBody["reasoning_effort"] != "high" || openaiBody["temperature"] != 0.3 || openaiBody["top_p"] != 0.9 || openaiBody["max_tokens"] != float64(512) {
		t.Fatalf("openai sampling/reasoning lost: %s", openaiRaw)
	}
	if openaiBody["parallel_tool_calls"] != true {
		t.Fatalf("parallel_tool_calls lost: %s", openaiRaw)
	}
	format := openaiBody["response_format"].(map[string]any)
	if format["type"] != "json_schema" || format["json_schema"].(map[string]any)["name"] != "out" {
		t.Fatalf("response_format lost: %s", openaiRaw)
	}
	messages := openaiBody["messages"].([]any)
	if len(messages) != 5 {
		t.Fatalf("openai messages=%d: %s", len(messages), openaiRaw)
	}
	assistant := messages[2].(map[string]any)
	if calls, _ := assistant["tool_calls"].([]any); len(calls) != 2 {
		t.Fatalf("parallel tool calls lost: %s", openaiRaw)
	}
	toolResult := messages[3].(map[string]any)
	parts, ok := toolResult["content"].([]any)
	if !ok || len(parts) < 2 {
		t.Fatalf("tool result image not folded: %s", openaiRaw)
	}
	if tools, _ := openaiBody["tools"].([]any); len(tools) != 2 {
		t.Fatalf("tools lost: %s", openaiRaw)
	}

	anthropicRaw, err := BuildUpstreamBody(UpstreamAnthropic, chat, "m")
	if err != nil {
		t.Fatal(err)
	}
	anthropicBody := decodeJSONObject(t, anthropicRaw)
	if anthropicBody["stream"] != true || anthropicBody["max_tokens"] != float64(512) || anthropicBody["temperature"] != 0.3 {
		t.Fatalf("anthropic sampling lost: %s", anthropicRaw)
	}
	if _, ok := anthropicBody["top_p"]; ok {
		t.Fatalf("anthropic must not send temperature and top_p together: %s", anthropicRaw)
	}
	if _, ok := anthropicBody["response_format"]; ok {
		t.Fatalf("anthropic has no JSON mode field: %s", anthropicRaw)
	}
	if _, ok := anthropicBody["reasoning_effort"]; ok {
		t.Fatalf("anthropic must not receive OpenAI reasoning_effort: %s", anthropicRaw)
	}
	aMessages := anthropicBody["messages"].([]any)
	var sawUserImage, sawTwoToolUse, sawTwoToolResult, sawToolResultImage bool
	for _, rawMsg := range aMessages {
		msg := rawMsg.(map[string]any)
		blocks, _ := msg["content"].([]any)
		toolUses, toolResults := 0, 0
		for _, rawBlock := range blocks {
			block := rawBlock.(map[string]any)
			switch block["type"] {
			case "image":
				sawUserImage = true
			case "tool_use":
				toolUses++
			case "tool_result":
				toolResults++
				if content, ok := block["content"].([]any); ok {
					for _, part := range content {
						if part.(map[string]any)["type"] == "image" {
							sawToolResultImage = true
						}
					}
				}
			}
		}
		if toolUses == 2 {
			sawTwoToolUse = true
		}
		if toolResults == 2 {
			sawTwoToolResult = true
		}
	}
	if !sawUserImage || !sawTwoToolUse || !sawTwoToolResult || !sawToolResultImage {
		t.Fatalf("anthropic tool/image mapping lost: userImage=%v twoToolUse=%v twoToolResult=%v toolResultImage=%v body=%s",
			sawUserImage, sawTwoToolUse, sawTwoToolResult, sawToolResultImage, anthropicRaw)
	}
	if tools, _ := anthropicBody["tools"].([]any); len(tools) != 2 {
		t.Fatalf("anthropic tools lost: %s", anthropicRaw)
	}

	responsesRaw, err := BuildUpstreamBody(UpstreamResponses, chat, "m")
	if err != nil {
		t.Fatal(err)
	}
	responsesBody := decodeJSONObject(t, responsesRaw)
	if responsesBody["stream"] != true || responsesBody["temperature"] != 0.3 || responsesBody["top_p"] != 0.9 || responsesBody["max_output_tokens"] != float64(512) {
		t.Fatalf("responses sampling lost: %s", responsesRaw)
	}
	reasoning := responsesBody["reasoning"].(map[string]any)
	if reasoning["effort"] != "high" {
		t.Fatalf("responses reasoning lost: %s", responsesRaw)
	}
	text := responsesBody["text"].(map[string]any)
	textFormat := text["format"].(map[string]any)
	if textFormat["type"] != "json_schema" || textFormat["name"] != "out" || textFormat["strict"] != true || textFormat["schema"] == nil {
		t.Fatalf("responses text.format mapping lost: %s", responsesRaw)
	}
	if responsesBody["parallel_tool_calls"] != true {
		t.Fatalf("responses parallel_tool_calls lost: %s", responsesRaw)
	}
	input := responsesBody["input"].([]any)
	var sawInputImage, sawFunctionCall, sawFunctionOutputImage bool
	calls := 0
	for _, rawItem := range input {
		item := rawItem.(map[string]any)
		switch item["type"] {
		case "function_call":
			calls++
		case "function_call_output":
			if output, ok := item["output"].([]any); ok {
				for _, part := range output {
					if part.(map[string]any)["type"] == "input_image" {
						sawFunctionOutputImage = true
					}
				}
			}
		default:
			if content, ok := item["content"].([]any); ok {
				for _, part := range content {
					if part.(map[string]any)["type"] == "input_image" {
						sawInputImage = true
					}
				}
			}
		}
	}
	sawFunctionCall = calls == 2
	if !sawInputImage || !sawFunctionCall || !sawFunctionOutputImage {
		t.Fatalf("responses input/tool/image mapping lost: inputImage=%v calls=%v outputImage=%v body=%s",
			sawInputImage, sawFunctionCall, sawFunctionOutputImage, responsesRaw)
	}
}

func TestProtocolMatrixMessagesFeaturesAcrossUpstreams(t *testing.T) {
	raw := []byte(`{
		"model":"m","max_tokens":1024,"stream":true,"temperature":0.2,"top_p":0.8,"top_k":5,
		"stop_sequences":["END"],
		"system":[{"type":"text","text":"rules","cache_control":{"type":"ephemeral"}}],
		"thinking":{"type":"enabled","budget_tokens":2048},
		"output_config":{"effort":"high"},
		"tools":[{"name":"inspect","description":"look","input_schema":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]},"cache_control":{"type":"ephemeral"}}],
		"tool_choice":{"type":"auto"},
		"messages":[
			{"role":"user","content":[
				{"type":"text","text":"look","cache_control":{"type":"ephemeral"}},
				{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}},
				{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}},
				{"type":"document","title":"notes","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}
			]},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"plan","signature":"sig"},
				{"type":"tool_use","id":"toolu_1","name":"inspect","input":{"path":"x"}}
			]},
			{"role":"user","content":[
				{"type":"tool_result","tool_use_id":"toolu_1","content":[
					{"type":"text","text":"done"},
					{"type":"image","source":{"type":"base64","media_type":"image/png","data":"BBBB"}}
				]}
			]}
		]
	}`)
	source, err := ParseMessages(raw)
	if err != nil {
		t.Fatalf("parse messages: %v", err)
	}
	chat, err := TranslateAnthropicMessages(source)
	if err != nil {
		t.Fatalf("translate messages: %v", err)
	}
	if string(chat.Thinking) == "" || string(chat.ReasoningEffort) != `"high"` {
		t.Fatalf("thinking/effort lost: thinking=%s effort=%s", chat.Thinking, chat.ReasoningEffort)
	}
	if chat.ParallelToolCalls != nil {
		t.Fatalf("auto tool_choice must not invent parallel_tool_calls: %v", *chat.ParallelToolCalls)
	}

	openaiRaw, err := BuildUpstreamBody(UpstreamOpenAI, chat, "m")
	if err != nil {
		t.Fatal(err)
	}
	openaiBody := decodeJSONObject(t, openaiRaw)
	if openaiBody["reasoning_effort"] != "high" || openaiBody["stop"].([]any)[0] != "END" {
		t.Fatalf("openai reasoning/stop lost: %s", openaiRaw)
	}
	if _, ok := openaiBody["thinking"]; ok {
		t.Fatalf("OpenAI body must not carry Anthropic thinking object: %s", openaiRaw)
	}
	if _, ok := openaiBody["top_k"]; ok {
		t.Fatalf("OpenAI body must not carry top_k: %s", openaiRaw)
	}
	openaiMsgs := openaiBody["messages"].([]any)
	if len(openaiMsgs) < 4 {
		t.Fatalf("openai messages=%d: %s", len(openaiMsgs), openaiRaw)
	}
	var assistant, toolMsg, userMsg map[string]any
	for _, rawMsg := range openaiMsgs {
		msg := rawMsg.(map[string]any)
		switch msg["role"] {
		case "user":
			if userMsg == nil {
				userMsg = msg
			}
		case "assistant":
			assistant = msg
		case "tool":
			toolMsg = msg
		}
	}
	if assistant == nil || toolMsg == nil || userMsg == nil {
		t.Fatalf("openai roles missing: %s", openaiRaw)
	}
	if calls, _ := assistant["tool_calls"].([]any); len(calls) != 1 {
		t.Fatalf("openai tool call lost: %s", openaiRaw)
	}
	if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "toolu_1" {
		t.Fatalf("openai tool result lost: %s", openaiRaw)
	}
	if parts, ok := toolMsg["content"].([]any); !ok || len(parts) < 2 {
		t.Fatalf("openai tool result image not folded: %s", openaiRaw)
	}
	userParts := userMsg["content"].([]any)
	var sawOpenAIImage, sawOpenAIFile bool
	for _, part := range userParts {
		switch part.(map[string]any)["type"] {
		case "image_url":
			sawOpenAIImage = true
		case "file":
			sawOpenAIFile = true
		}
	}
	if !sawOpenAIImage || !sawOpenAIFile {
		t.Fatalf("openai image/document lost: image=%v file=%v body=%s", sawOpenAIImage, sawOpenAIFile, openaiRaw)
	}
	if strings.Contains(string(openaiRaw), "cache_control") {
		t.Fatalf("translated OpenAI body must not leak cache_control: %s", openaiRaw)
	}

	anthropicRaw, err := BuildUpstreamBody(UpstreamAnthropic, chat, "m")
	if err != nil {
		t.Fatal(err)
	}
	anthropicBody := decodeJSONObject(t, anthropicRaw)
	if anthropicBody["thinking"] == nil || anthropicBody["top_k"] != float64(5) || anthropicBody["max_tokens"] != float64(1024) {
		t.Fatalf("anthropic thinking/top_k/max_tokens lost: %s", anthropicRaw)
	}
	if stops, _ := anthropicBody["stop_sequences"].([]any); len(stops) != 1 || stops[0] != "END" {
		t.Fatalf("anthropic stop_sequences lost: %s", anthropicRaw)
	}
	if anthropicBody["temperature"] != 0.2 {
		t.Fatalf("anthropic temperature lost: %s", anthropicRaw)
	}
	if _, ok := anthropicBody["top_p"]; ok {
		t.Fatalf("anthropic must drop top_p when temperature is present: %s", anthropicRaw)
	}
	aTools := anthropicBody["tools"].([]any)
	if len(aTools) != 1 || aTools[0].(map[string]any)["input_schema"] == nil {
		t.Fatalf("anthropic tools lost: %s", anthropicRaw)
	}
	aMsgs := anthropicBody["messages"].([]any)
	var sawAnthropicImage, sawAnthropicDocument, sawToolUse, sawToolResultImage bool
	for _, rawMsg := range aMsgs {
		for _, rawBlock := range rawMsg.(map[string]any)["content"].([]any) {
			block := rawBlock.(map[string]any)
			switch block["type"] {
			case "image":
				sawAnthropicImage = true
			case "document":
				sawAnthropicDocument = true
			case "tool_use":
				sawToolUse = true
			case "tool_result":
				if content, ok := block["content"].([]any); ok {
					for _, part := range content {
						if part.(map[string]any)["type"] == "image" {
							sawToolResultImage = true
						}
					}
				}
			}
		}
	}
	if !sawAnthropicImage || !sawAnthropicDocument || !sawToolUse || !sawToolResultImage {
		t.Fatalf("anthropic same-protocol mapping lost: image=%v doc=%v toolUse=%v toolResultImage=%v body=%s",
			sawAnthropicImage, sawAnthropicDocument, sawToolUse, sawToolResultImage, anthropicRaw)
	}

	responsesRaw, err := BuildUpstreamBody(UpstreamResponses, chat, "m")
	if err != nil {
		t.Fatal(err)
	}
	responsesBody := decodeJSONObject(t, responsesRaw)
	reasoning := responsesBody["reasoning"].(map[string]any)
	if reasoning["effort"] != "high" {
		t.Fatalf("responses effort lost: %s", responsesRaw)
	}
	if responsesBody["max_output_tokens"] != float64(1024) || responsesBody["temperature"] != 0.2 || responsesBody["top_p"] != 0.8 {
		t.Fatalf("responses sampling lost: %s", responsesRaw)
	}
	if _, ok := responsesBody["stop"]; ok {
		t.Fatalf("responses has no stop field: %s", responsesRaw)
	}
	if _, ok := responsesBody["top_k"]; ok {
		t.Fatalf("responses has no top_k field: %s", responsesRaw)
	}
	if _, ok := responsesBody["thinking"]; ok {
		t.Fatalf("responses must not carry Anthropic thinking object: %s", responsesRaw)
	}
	var sawResponsesImage, sawResponsesFile bool
	for _, rawItem := range responsesBody["input"].([]any) {
		item := rawItem.(map[string]any)
		content, _ := item["content"].([]any)
		for _, part := range content {
			switch part.(map[string]any)["type"] {
			case "input_image":
				sawResponsesImage = true
			case "input_file":
				sawResponsesFile = true
			}
		}
	}
	if !sawResponsesImage || !sawResponsesFile {
		t.Fatalf("responses image/document lost: image=%v file=%v body=%s", sawResponsesImage, sawResponsesFile, responsesRaw)
	}
}

func TestProtocolMatrixResponsesFeaturesAcrossUpstreams(t *testing.T) {
	raw := []byte(`{
		"model":"m","stream":true,"temperature":0.4,"top_p":0.9,"max_output_tokens":256,
		"reasoning":{"effort":"low"},"parallel_tool_calls":false,
		"text":{"format":{"type":"json_schema","name":"out","schema":{"type":"object"},"strict":true}},
		"tools":[{"type":"function","name":"inspect","description":"look","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}],
		"tool_choice":{"type":"function","name":"inspect"},
		"input":[
			{"role":"user","content":[{"type":"input_text","text":"look"},{"type":"input_image","image_url":"https://example.com/a.png"}]},
			{"type":"function_call","call_id":"call_1","name":"inspect","arguments":"{\"path\":\"x\"}"},
			{"type":"function_call_output","call_id":"call_1","output":"done"},
			{"type":"reasoning","summary":[{"type":"summary_text","text":"plan"}]},
			{"role":"assistant","content":[{"type":"output_text","text":"answer"}]}
		]
	}`)
	native, err := ParseResponses(raw)
	if err != nil {
		t.Fatalf("parse responses: %v", err)
	}
	if native.Model() != "m" || !native.Stream() {
		t.Fatalf("native parse lost model/stream")
	}
	translated, err := native.Compat()
	if err != nil {
		t.Fatalf("compat: %v", err)
	}
	chat := translated.Chat
	if string(chat.Temperature) != "0.4" || string(chat.TopP) != "0.9" || string(chat.MaxTokens) != "256" {
		t.Fatalf("responses sampling lost in compat: temp=%s top_p=%s max=%s", chat.Temperature, chat.TopP, chat.MaxTokens)
	}
	if chat.ParallelToolCalls == nil || *chat.ParallelToolCalls {
		t.Fatalf("parallel_tool_calls=false lost: %v", chat.ParallelToolCalls)
	}

	openaiRaw, err := BuildUpstreamBody(UpstreamOpenAI, chat, "m")
	if err != nil {
		t.Fatal(err)
	}
	openaiBody := decodeJSONObject(t, openaiRaw)
	format := openaiBody["response_format"].(map[string]any)
	if format["type"] != "json_schema" || format["json_schema"].(map[string]any)["name"] != "out" {
		t.Fatalf("responses→openai JSON mode lost: %s", openaiRaw)
	}
	if openaiBody["reasoning_effort"] != "low" || openaiBody["temperature"] != 0.4 || openaiBody["top_p"] != 0.9 || openaiBody["max_tokens"] != float64(256) {
		t.Fatalf("responses→openai params lost: %s", openaiRaw)
	}
	if openaiBody["parallel_tool_calls"] != false {
		t.Fatalf("responses→openai parallel_tool_calls lost: %s", openaiRaw)
	}
	choice := openaiBody["tool_choice"].(map[string]any)
	if choice["type"] != "function" || choice["function"].(map[string]any)["name"] != "inspect" {
		t.Fatalf("responses→openai tool_choice lost: %s", openaiRaw)
	}

	anthropicRaw, err := BuildUpstreamBody(UpstreamAnthropic, chat, "m")
	if err != nil {
		t.Fatal(err)
	}
	anthropicBody := decodeJSONObject(t, anthropicRaw)
	if anthropicBody["max_tokens"] != float64(256) || anthropicBody["temperature"] != 0.4 {
		t.Fatalf("responses→anthropic sampling lost: %s", anthropicRaw)
	}
	if _, ok := anthropicBody["response_format"]; ok {
		t.Fatalf("anthropic has no response_format: %s", anthropicRaw)
	}
	aChoice := anthropicBody["tool_choice"].(map[string]any)
	if aChoice["type"] != "tool" || aChoice["name"] != "inspect" || aChoice["disable_parallel_tool_use"] != true {
		t.Fatalf("responses→anthropic tool_choice/parallel lost: %s", anthropicRaw)
	}
	aTools := anthropicBody["tools"].([]any)
	if len(aTools) != 1 || aTools[0].(map[string]any)["input_schema"] == nil {
		t.Fatalf("responses→anthropic tools lost: %s", anthropicRaw)
	}

	responsesRaw, err := BuildUpstreamBody(UpstreamResponses, chat, "m")
	if err != nil {
		t.Fatal(err)
	}
	responsesBody := decodeJSONObject(t, responsesRaw)
	text := responsesBody["text"].(map[string]any)
	textFormat := text["format"].(map[string]any)
	if textFormat["type"] != "json_schema" || textFormat["name"] != "out" || textFormat["strict"] != true || textFormat["schema"] == nil {
		t.Fatalf("responses→responses text.format lost: %s", responsesRaw)
	}
	if _, nested := textFormat["json_schema"]; nested {
		t.Fatalf("responses text.format must be flat, got nested: %s", responsesRaw)
	}
	reasoning := responsesBody["reasoning"].(map[string]any)
	if reasoning["effort"] != "low" {
		t.Fatalf("responses→responses effort lost: %s", responsesRaw)
	}
	if responsesBody["temperature"] != 0.4 || responsesBody["top_p"] != 0.9 || responsesBody["max_output_tokens"] != float64(256) {
		t.Fatalf("responses→responses sampling lost: %s", responsesRaw)
	}
	rChoice := responsesBody["tool_choice"].(map[string]any)
	if rChoice["type"] != "function" || rChoice["name"] != "inspect" {
		t.Fatalf("responses→responses tool_choice lost: %s", responsesRaw)
	}
}

func TestProtocolMatrixRejectsMalformedRequests(t *testing.T) {
	if _, err := ParseChat([]byte(`{"model":"m",`)); err == nil {
		t.Fatal("ParseChat accepted invalid JSON")
	}
	if _, err := TranslateAnthropicMessages(AnthropicMessagesRequest{}); err == nil {
		t.Fatal("Anthropic request without model/messages accepted")
	}
	if _, err := TranslateAnthropicMessages(AnthropicMessagesRequest{Model: "m"}); err == nil {
		t.Fatal("Anthropic request without messages accepted")
	}
	if _, err := TranslateResponses(ResponsesRequest{Model: "m", Input: json.RawMessage(`"hi"`), PreviousID: "resp_1"}); err == nil {
		t.Fatal("Responses previous_response_id accepted")
	}
	if _, err := TranslateResponses(ResponsesRequest{Model: "m"}); err == nil {
		t.Fatal("Responses request without input accepted")
	}
	if _, err := TranslateResponses(ResponsesRequest{
		Model: "m", Input: json.RawMessage(`"hi"`),
		Text: json.RawMessage(`{"format":{"type":"bogus"}}`),
	}); err == nil {
		t.Fatal("Responses unknown text.format accepted")
	}
	if _, err := BuildUpstreamBody(UpstreamAnthropic, ChatRequest{Model: "m", Messages: []ChatMessage{{Role: "system", Content: "sys"}}}, "m"); err == nil {
		t.Fatal("Anthropic system-only request accepted")
	}
}
