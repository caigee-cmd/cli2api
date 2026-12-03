package toolcall

import (
	"encoding/json"
)

// ValidateNativeResponsesOutput folds one native Responses body through the
// canonical reducer without rewriting it. The upstream may use function_call or
// custom_tool_call items; both are checked before the body is delivered.
func ValidateNativeResponsesOutput(raw json.RawMessage, request Request) error {
	var document struct {
		Status            string `json:"status"`
		IncompleteDetails struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Output []struct {
			Type      string          `json:"type"`
			Name      string          `json:"name"`
			Arguments string          `json:"arguments"`
			Input     json.RawMessage `json:"input"`
			CallID    string          `json:"call_id"`
		} `json:"output"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return err
	}
	rawCalls := make([]map[string]any, 0)
	for _, item := range document.Output {
		name := nativeRequestToolName(request, item.Name)
		switch item.Type {
		case "function_call":
			rawCalls = append(rawCalls, map[string]any{
				"id": item.CallID, "type": "function",
				"function": map[string]any{"name": name, "arguments": item.Arguments},
			})
		case "custom_tool_call":
			input := item.Input
			if len(input) == 0 {
				input = json.RawMessage(`""`)
			}
			var text string
			if json.Unmarshal(input, &text) != nil {
				text = string(input)
			}
			arguments, _ := json.Marshal(map[string]string{"input": text})
			rawCalls = append(rawCalls, map[string]any{
				"id": item.CallID, "type": "function",
				"function": map[string]any{"name": name, "arguments": string(arguments)},
			})
		}
	}
	finish := "stop"
	if len(rawCalls) > 0 {
		finish = "tool_calls"
	}
	if document.Status == "incomplete" {
		finish = "length"
	}
	encoded, err := json.Marshal(rawCalls)
	if err != nil {
		return err
	}
	turn, err := ReduceChatCompletion(request, "", "", finish, encoded)
	if err != nil {
		return err
	}
	return turn.Validate()
}

func nativeRequestToolName(request Request, name string) string {
	if _, ok := request.SpecByName(name); ok {
		return name
	}
	for _, spec := range request.Specs {
		if spec.OriginalName == name {
			return spec.Name
		}
	}
	return name
}
