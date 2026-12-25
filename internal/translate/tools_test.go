package translate

import (
	"encoding/json"
	"strings"
	"testing"
)

const namespaceTestTools = `[{"type":"namespace","name":"mcp__fastctx","tools":[{"type":"function","name":"glob","parameters":{"type":"object"}}]}]`

func TestSanitizeChatToolNamesRewritesInvalidUpstreamNames(t *testing.T) {
	req := ChatRequest{Tools: json.RawMessage(`[
		{"type":"function","function":{"name":"foo.bar","parameters":{"type":"object"}}},
		{"type":"function","function":{"name":"foo/bar","parameters":{"type":"object"}}},
		{"type":"function","function":{"name":"foo:bar","parameters":{"type":"object"}}},
		{"type":"function","function":{"name":"ok_name-1","parameters":{"type":"object"}}}
	]`), ToolChoice: json.RawMessage(`{"type":"function","function":{"name":"foo.bar"}}`)}
	names := SanitizeChatToolNames(&req)
	if len(names) != 3 {
		t.Fatalf("reverse map = %v, want 3 changed names", names)
	}
	var tools []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(req.Tools, &tools); err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		for _, r := range tool.Function.Name {
			if !(r == '_' || r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
				t.Fatalf("unsafe upstream name %q", tool.Function.Name)
			}
		}
		if len(tool.Function.Name) > 64 {
			t.Fatalf("name too long: %q", tool.Function.Name)
		}
	}
	if string(req.ToolChoice) == "" || !strings.Contains(string(req.ToolChoice), `"function"`) {
		t.Fatalf("tool_choice not rewritten: %s", req.ToolChoice)
	}
	if got := RestoreToolCallName("foo_bar", names); got != "foo.bar" && got != "foo/bar" && got != "foo:bar" {
		t.Fatalf("restore = %q", got)
	}
}

func TestSanitizeChatToolNamesCollisionIsStable(t *testing.T) {
	req := ChatRequest{Tools: json.RawMessage(`[
		{"type":"function","function":{"name":"a.b"}},
		{"type":"function","function":{"name":"a/b"}}
	]`)}
	names := SanitizeChatToolNames(&req)
	if len(names) != 2 {
		t.Fatalf("collision must produce two reverse entries: %v", names)
	}
	for safe, original := range names {
		if RestoreToolCallName(safe, names) != original {
			t.Fatalf("round trip failed for %q", safe)
		}
	}
}

func TestSanitizeChatToolNamesRewritesHistoricalCallsWithoutDeclarations(t *testing.T) {
	req := ChatRequest{Messages: []ChatMessage{
		{Role: "user", Content: "run"},
		{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"repo.search","arguments":"{}"}}]`)},
		{Role: "tool", Name: "repo.search", ToolCallID: "call_1", Content: "done"},
	}}
	names := SanitizeChatToolNames(&req)
	if names["repo_search"] != "repo.search" {
		t.Fatalf("historical name not mapped: %v", names)
	}
	var calls []map[string]any
	if err := json.Unmarshal(req.Messages[1].ToolCalls, &calls); err != nil {
		t.Fatal(err)
	}
	name := calls[0]["function"].(map[string]any)["name"]
	if name != "repo_search" {
		t.Fatalf("historical tool call kept invalid name: %s", req.Messages[1].ToolCalls)
	}
	if req.Messages[2].Name != "repo_search" {
		t.Fatalf("tool message name kept invalid name: %q", req.Messages[2].Name)
	}
	if got := RestoreToolCallName("repo_search", names); got != "repo.search" {
		t.Fatalf("restore = %q", got)
	}
}

func TestRestoreToolCallNamesKeepsUnknownMembers(t *testing.T) {
	raw := json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"foo_bar","arguments":"{}"},"extra":1}]`)
	got := RestoreToolCallNames(raw, map[string]string{"foo_bar": "foo.bar"})
	var calls []map[string]any
	if err := json.Unmarshal(got, &calls); err != nil {
		t.Fatal(err)
	}
	if calls[0]["function"].(map[string]any)["name"] != "foo.bar" || calls[0]["extra"].(float64) != 1 {
		t.Fatalf("restored = %s", got)
	}
}

func TestRestoreToolCallNamesSkipsRemarshalWhenUnchanged(t *testing.T) {
	// Full chat.completion bodies must not pay a second Marshal when no
	// top-level tool name needs rewriting (gateway native relay path).
	raw := json.RawMessage(`{"id":"chatcmpl_1","model":"m","choices":[{"message":{"content":"hi"}}]}`)
	got := RestoreToolCallNames(raw, map[string]string{"foo_bar": "foo.bar"})
	if string(got) != string(raw) {
		t.Fatalf("unchanged completion must keep original bytes, got %s", got)
	}
	calls := json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"other","arguments":"{}"}}]`)
	got = RestoreToolCallNames(calls, map[string]string{"foo_bar": "foo.bar"})
	if string(got) != string(calls) {
		t.Fatalf("unchanged tool_calls must keep original bytes, got %s", got)
	}
}

func TestResponsesNamespaceMappingMatchesNormalization(t *testing.T) {
	for _, raw := range []string{
		`[{"type":" NAMESPACE ","name":" mcp__fastctx ","tools":[{"type":" FUNCTION ","function":{"name":"glob"}}]}]`,
		`[{"type":"namespace","name":"mcp__fastctx","tools":null}]`,
		`[{"type":"namespace","name":"mcp__fastctx","tools":{}}]`,
	} {
		names, err := responseToolNames(json.RawMessage(raw))
		if err != nil {
			t.Fatal(err)
		}
		normalized, err := NormalizeOpenAITools(json.RawMessage(raw))
		if err != nil {
			t.Fatal(err)
		}
		var tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}
		if len(normalized) > 0 {
			if err := json.Unmarshal(normalized, &tools); err != nil {
				t.Fatal(err)
			}
		}
		if len(names) != len(tools) {
			t.Fatalf("mapping=%v tools=%s", names, normalized)
		}
		for _, tool := range tools {
			if names[tool.Function.Name] != (ResponseToolName{Namespace: "mcp__fastctx", Name: "glob"}) {
				t.Fatal(names)
			}
		}
	}
}

func TestResponsesNamespaceHistoryAndChoice(t *testing.T) {
	var source ResponsesRequest
	if err := json.Unmarshal([]byte(`{"model":"test","input":[{"role":"user","content":"find"},{"type":"function_call","namespace":"mcp__fastctx","name":"glob","call_id":"call_1","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":"found"}],"tool_choice":{"type":"function","namespace":"mcp__fastctx","name":"glob"}}`), &source); err != nil {
		t.Fatal(err)
	}
	source.Tools = json.RawMessage(namespaceTestTools)
	translated, err := TranslateResponsesRequest(source)
	if err != nil {
		t.Fatal(err)
	}
	chat := translated.Chat
	if translated.ToolNames["mcp__fastctx__glob"] != (ResponseToolName{Namespace: "mcp__fastctx", Name: "glob"}) {
		t.Fatal(translated.ToolNames)
	}
	if !strings.Contains(string(chat.Messages[1].ToolCalls), `"name":"mcp__fastctx__glob"`) {
		t.Fatal(string(chat.Messages[1].ToolCalls))
	}
	if !strings.Contains(string(chat.ToolChoice), `"name":"mcp__fastctx__glob"`) {
		t.Fatal(string(chat.ToolChoice))
	}
	if chat.Messages[2].ToolCallID != "call_1" {
		t.Fatal(chat.Messages)
	}
	encoded, _ := json.Marshal(chat)
	if strings.Contains(string(encoded), "ResponseToolNames") || strings.Contains(string(encoded), `"Namespace"`) {
		t.Fatal("internal metadata leaked")
	}
}

func TestResponsesNamespaceAdditionalTools(t *testing.T) {
	var source ResponsesRequest
	if err := json.Unmarshal([]byte(`{"model":"test","input":[{"role":"user","content":"find"},{"type":"additional_tools","tools":`+namespaceTestTools+`}]}`), &source); err != nil {
		t.Fatal(err)
	}
	translated, err := TranslateResponsesRequest(source)
	if err != nil {
		t.Fatal(err)
	}
	if len(translated.ToolNames) != 1 {
		t.Fatalf("additional tools mapping=%v", translated.ToolNames)
	}
}

func TestResponsesNamespaceCollision(t *testing.T) {
	for _, extra := range []string{
		`{"type":"function","name":"mcp__fastctx__glob"}`,
		`{"type":"namespace","name":"other","tools":[{"type":"function","name":"mcp__fastctx__glob"}]}`,
	} {
		raw := strings.TrimSuffix(namespaceTestTools, "]") + "," + extra + "]"
		if _, err := responseToolNames(json.RawMessage(raw)); err == nil {
			t.Fatalf("expected collision: %s", raw)
		}
	}
}

func TestRestoreNamespaceUsesDeclarationsOnly(t *testing.T) {
	names, err := responseToolNames(json.RawMessage(`[{"type":"namespace","name":"one","tools":[{"type":"function","name":"lookup"}]},{"type":"namespace","name":"two","tools":[{"type":"function","name":"lookup"}]},{"type":"function","name":"mcp__flat__glob"}]`))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one__lookup", "two__lookup", "mcp__flat__glob"} {
		item := map[string]any{"type": "function_call", "name": name, "arguments": `{"name":"one__lookup"}`}
		changed := RestoreResponseToolNames(item, names)
		if identity, ok := names[name]; ok {
			if !changed {
				t.Fatalf("expected changed=true for %s", name)
			}
			if item["name"] != identity.Name || item["namespace"] != identity.Namespace {
				t.Fatal(item)
			}
			if RestoreResponseToolNames(item, names) {
				t.Fatal("already-restored name must report changed=false")
			}
		} else if changed || item["name"] != name || item["namespace"] != nil {
			t.Fatal(item)
		}
		if item["arguments"] != `{"name":"one__lookup"}` {
			t.Fatal("arguments changed")
		}
	}
}

func TestNormalizeOpenAIToolsExpandsNamespaceAndDropsHostedShells(t *testing.T) {
	raw := json.RawMessage(`[
		{"type":"function","name":"lookup","description":"lookup","parameters":{"type":"object"}},
		{"type":"namespace","name":"mcp__computer-use","tools":[
			{"type":"function","name":"left_click","description":"click","parameters":{"type":"object","properties":{"x":{"type":"number"}}}},
			{"type":"function","function":{"name":"mcp__computer-use__type","description":"type","parameters":{"type":"object"}}}
		]},
		{"type":"mcp","server_label":"computer-use"},
		{"type":"web_search"},
		{"type":"web_search_preview"},
		{"type":"namespace","name":"mcp__empty","tools":[]},
		{"type":"custom","name":"exec","description":"run code","format":{"type":"grammar","syntax":"lark","definition":"start: \"x\""}}
	]`)
	got, err := NormalizeOpenAITools(raw)
	if err != nil {
		t.Fatal(err)
	}
	var tools []struct {
		Type     string `json:"type"`
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"function"`
	}
	if err := json.Unmarshal(got, &tools); err != nil {
		t.Fatal(err)
	}
	want := []string{"lookup", "mcp__computer-use__left_click", "mcp__computer-use__type", "__codex_custom__exec"}
	if len(tools) != len(want) {
		t.Fatalf("tools=%v want %v", toolNames(tools), want)
	}
	for i, name := range want {
		if tools[i].Type != "function" || tools[i].Function.Name != name {
			t.Fatalf("tools[%d]=%#v want %q", i, tools[i], name)
		}
	}
	if string(tools[1].Function.Parameters) == "" || string(tools[1].Function.Parameters) == "null" {
		t.Fatalf("left_click parameters missing: %s", tools[1].Function.Parameters)
	}
}

func TestNormalizeOpenAIToolsHardensSchemaKeywords(t *testing.T) {
	raw := json.RawMessage(`[{
		"type":"function",
		"function":{
			"name":"bounded",
			"description":"ok",
			"parameters":{
				"type":"object",
				"additionalProperties":"false",
				"default":null,
				"properties":{
					"n":{"type":"integer","minimum":"1","maximum":"10","exclusiveMinimum":"0","multipleOf":"2"},
					"g":{"type":"number","minimum":"1.5"},
					"bad":{"type":"integer","minimum":"abc","maxLength":null},
					"flag":{"type":"array","uniqueItems":"true","deprecated":"false"},
					"named":{"type":"string","enum":"x","examples":null,"description":5,"title":null,"format":1},
					"kept":{"type":"string","examples":["x"],"enum":["a","b"]},
					"nested":{"anyOf":[{"type":"integer","minimum":"3"}]}
				}
			}
		}
	}]`)
	got, err := NormalizeOpenAITools(raw)
	if err != nil {
		t.Fatal(err)
	}
	again, err := NormalizeOpenAITools(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(again) {
		t.Fatalf("schema harden is not idempotent:\n%s\n%s", got, again)
	}
	var tools []struct {
		Function struct {
			Parameters json.RawMessage `json:"parameters"`
		} `json:"function"`
	}
	if err := json.Unmarshal(got, &tools); err != nil {
		t.Fatal(err)
	}
	var params map[string]any
	if err := json.Unmarshal(tools[0].Function.Parameters, &params); err != nil {
		t.Fatal(err)
	}
	if params["additionalProperties"] != false {
		t.Fatalf("additionalProperties=%#v", params["additionalProperties"])
	}
	if _, ok := params["default"]; !ok || params["default"] != nil {
		t.Fatalf("default=%#v want null kept", params["default"])
	}
	props := params["properties"].(map[string]any)
	n := props["n"].(map[string]any)
	for key, want := range map[string]float64{"minimum": 1, "maximum": 10, "exclusiveMinimum": 0, "multipleOf": 2} {
		if n[key] != want {
			t.Fatalf("%s=%#v want %v", key, n[key], want)
		}
	}
	if props["g"].(map[string]any)["minimum"] != 1.5 {
		t.Fatalf("fractional minimum=%#v", props["g"])
	}
	bad := props["bad"].(map[string]any)
	if _, ok := bad["minimum"]; ok {
		t.Fatalf("unparseable minimum kept: %#v", bad)
	}
	if _, ok := bad["maxLength"]; ok {
		t.Fatalf("null maxLength kept: %#v", bad)
	}
	flag := props["flag"].(map[string]any)
	if flag["uniqueItems"] != true || flag["deprecated"] != false {
		t.Fatalf("booleans=%#v", flag)
	}
	named := props["named"].(map[string]any)
	if _, ok := named["enum"]; ok {
		t.Fatalf("non-list enum kept: %#v", named)
	}
	if _, ok := named["examples"]; ok {
		t.Fatalf("null examples kept: %#v", named)
	}
	if _, ok := named["title"]; ok {
		t.Fatalf("null title kept: %#v", named)
	}
	if named["description"] != "5" || named["format"] != "1" {
		t.Fatalf("string keywords=%#v", named)
	}
	kept := props["kept"].(map[string]any)
	if examples, _ := kept["examples"].([]any); len(examples) != 1 || examples[0] != "x" {
		t.Fatalf("examples=%#v", kept["examples"])
	}
	nested := props["nested"].(map[string]any)["anyOf"].([]any)[0].(map[string]any)
	if nested["minimum"] != float64(3) {
		t.Fatalf("nested minimum=%#v", nested)
	}
}

func TestNormalizeOpenAIToolsExpandsNamespacedCustomTools(t *testing.T) {
	got, err := NormalizeOpenAITools(json.RawMessage(`[
		{"type":"namespace","name":"functions","tools":[
			{"type":"custom","name":"apply_patch","description":"Apply a patch","format":{"type":"grammar","syntax":"lark","definition":"start: patch"}}
		]}
	]`))
	if err != nil {
		t.Fatal(err)
	}
	var tools []struct {
		Function struct {
			Name        string          `json:"name"`
			Parameters  json.RawMessage `json:"parameters"`
			Description string          `json:"description"`
		} `json:"function"`
	}
	if err := json.Unmarshal(got, &tools); err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Function.Name != "functions__codex_custom__apply_patch" {
		t.Fatalf("tools=%s", got)
	}
	if !strings.Contains(tools[0].Function.Description, "start: patch") {
		t.Fatalf("description=%q", tools[0].Function.Description)
	}
	namespace, name, ok := DecodeCustomToolName(tools[0].Function.Name)
	if !ok || namespace != "functions" || name != "apply_patch" {
		t.Fatalf("decoded=(%q,%q,%v)", namespace, name, ok)
	}
}

func TestTranslateResponsesAcceptsCustomToolChoice(t *testing.T) {
	chat, err := TranslateResponses(ResponsesRequest{
		Model:      "workbuddy/glm-5.2",
		Input:      json.RawMessage(`"hi"`),
		Tools:      json.RawMessage(`[{"type":"custom","name":"exec","format":{"type":"grammar","syntax":"lark","definition":"start: \"x\""}}]`),
		ToolChoice: json.RawMessage(`{"type":"custom","name":"exec"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(chat.Tools), `"name":"__codex_custom__exec"`) {
		t.Fatalf("tools=%s", chat.Tools)
	}
	if !strings.Contains(string(chat.ToolChoice), `"__codex_custom__exec"`) {
		t.Fatalf("tool_choice=%s", chat.ToolChoice)
	}
}

func TestTranslateResponsesDropsAutoChoiceWhenToolsNormalizeEmpty(t *testing.T) {
	chat, err := TranslateResponses(ResponsesRequest{
		Model:      "workbuddy/glm-5.2",
		Input:      json.RawMessage(`"hi"`),
		Tools:      json.RawMessage(`[{"type":"mcp","server_label":"codex_apps"}]`),
		ToolChoice: json.RawMessage(`"auto"`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(chat.Tools) != 0 || len(chat.ToolChoice) != 0 {
		t.Fatalf("tools=%q choice=%q", chat.Tools, chat.ToolChoice)
	}
	if err := ValidateChatRequest(&chat); err != nil {
		t.Fatal(err)
	}
}

func TestTranslateResponsesAcceptsNamespaceTools(t *testing.T) {
	chat, err := TranslateResponses(ResponsesRequest{
		Model: "workbuddy/glm-5.2",
		Input: json.RawMessage(`"hi"`),
		Tools: json.RawMessage(`[
			{"type":"namespace","name":"mcp__computer-use","tools":[
				{"type":"function","name":"left_click","parameters":{"type":"object"}}
			]},
			{"type":"web_search"}
		]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var tools []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(chat.Tools, &tools); err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Function.Name != "mcp__computer-use__left_click" {
		t.Fatalf("tools=%s", chat.Tools)
	}
}

func TestTranslateResponsesAttachesReasoningToAssistant(t *testing.T) {
	chat, err := TranslateResponses(ResponsesRequest{
		Model: "workbuddy/glm-5.2",
		Input: json.RawMessage(`[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},
			{"type":"reasoning","id":"rs_1","status":"completed","summary":[{"type":"summary_text","text":"think"}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"again"}]}
		]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(chat.Messages) != 3 {
		t.Fatalf("messages=%#v", chat.Messages)
	}
	if chat.Messages[0].Role != "user" || ContentToString(chat.Messages[0].Content) != "hi" {
		t.Fatalf("first=%#v", chat.Messages[0])
	}
	if chat.Messages[1].Role != "assistant" || ContentToString(chat.Messages[1].Content) != "hello" || chat.Messages[1].ReasoningContent != "think" {
		t.Fatalf("second=%#v", chat.Messages[1])
	}
	if chat.Messages[2].Role != "user" || ContentToString(chat.Messages[2].Content) != "again" {
		t.Fatalf("third=%#v", chat.Messages[2])
	}
}

func TestTranslateResponsesAttachesReasoningToFunctionCall(t *testing.T) {
	chat, err := TranslateResponses(ResponsesRequest{
		Model: "deepseek-v4.1-flash",
		Input: json.RawMessage(`[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},
			{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"need tool"}]},
			{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}
		]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(chat.Messages) != 2 {
		t.Fatalf("messages=%#v", chat.Messages)
	}
	if chat.Messages[1].Role != "assistant" || chat.Messages[1].ReasoningContent != "need tool" || len(chat.Messages[1].ToolCalls) == 0 {
		t.Fatalf("assistant=%#v", chat.Messages[1])
	}
}

func TestTranslateResponsesLiftsFunctionCallOutputImages(t *testing.T) {
	chat, err := TranslateResponses(ResponsesRequest{
		Model: "deepseek-v4.1-flash",
		Input: json.RawMessage(`[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"look"}]},
			{"type":"function_call","call_id":"call_1","name":"screenshot","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_1","output":[
				{"type":"input_text","text":"captured"},
				{"type":"input_image","image_url":"data:image/png;base64,AAAA"}
			]}
		]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(chat.Messages) != 4 {
		t.Fatalf("messages=%#v", chat.Messages)
	}
	if chat.Messages[2].Role != "tool" || ContentToString(chat.Messages[2].Content) != "captured" || chat.Messages[2].ToolCallID != "call_1" {
		t.Fatalf("tool=%#v", chat.Messages[2])
	}
	if chat.Messages[3].Role != "user" {
		t.Fatalf("image lift=%#v", chat.Messages[3])
	}
	parts, ok := chat.Messages[3].Content.([]any)
	if !ok || len(parts) != 1 {
		t.Fatalf("image content=%#v", chat.Messages[3].Content)
	}
	image, ok := parts[0].(map[string]any)
	if !ok || image["type"] != "image_url" {
		t.Fatalf("image part=%#v", parts[0])
	}
}

func TestTranslateResponsesMergesReasoningMessageAndFunctionCall(t *testing.T) {
	chat, err := TranslateResponses(ResponsesRequest{
		Model: "deepseek-v4.1-flash",
		Input: json.RawMessage(`[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},
			{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"plan tool use"}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"checking"}]},
			{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"x\"}"},
			{"type":"function_call_output","call_id":"call_1","output":"result"},
			{"type":"reasoning","id":"rs_2","summary":[{"type":"summary_text","text":"answer now"}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}
		]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(chat.Messages) != 4 {
		t.Fatalf("messages=%#v", chat.Messages)
	}
	first := chat.Messages[1]
	if first.Role != "assistant" || first.ReasoningContent != "plan tool use" || ContentToString(first.Content) != "checking" || len(first.ToolCalls) == 0 {
		t.Fatalf("tool turn=%#v tools=%s", first, first.ToolCalls)
	}
	if chat.Messages[2].Role != "tool" {
		t.Fatalf("tool result=%#v", chat.Messages[2])
	}
	second := chat.Messages[3]
	if second.Role != "assistant" || second.ReasoningContent != "answer now" || ContentToString(second.Content) != "done" {
		t.Fatalf("final=%#v", second)
	}
}

func toolNames(tools []struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Function.Name)
	}
	return names
}
