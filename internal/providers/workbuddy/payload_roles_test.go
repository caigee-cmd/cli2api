package workbuddy

import (
	"encoding/json"
	"testing"
)

func TestPrepareBodyNormalizesDeveloperRole(t *testing.T) {
	raw := []byte(`{
		"model":"deepseek-v4.1-flash",
		"messages":[
			{"role":"developer","content":"plugin instructions"},
			{"role":"developer","content":"more rules"},
			{"role":"user","content":"hi"}
		]
	}`)
	out := PrepareBody(raw)
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	messages, _ := body["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("messages=%v", messages)
	}
	first, _ := messages[0].(map[string]any)
	second, _ := messages[1].(map[string]any)
	if first["role"] != "system" || second["role"] != "system" {
		t.Fatalf("developer role leaked: %v", messages)
	}
	if first["content"] != "plugin instructions" {
		t.Fatalf("content changed: %v", first)
	}
}
