package translate

import (
	"encoding/json"
	"testing"
)

func FuzzRewriteOpenAIChatBody(f *testing.F) {
	for _, seed := range []string{
		`{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"tool","tool_call_id":"missing","content":"old","tool_result_images":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}]}`,
		`{"model":"m","messages":[{"role":"assistant","tool_calls":[{"id":"t1","function":{"name":"x","arguments":"not-json"}}]},{"role":"tool","tool_call_id":"t1","content":"done"}]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		out, err := RewriteOpenAIChatBody(raw, "upstream", true)
		if err != nil {
			return
		}
		if !json.Valid(out) {
			t.Fatalf("invalid JSON: %s", out)
		}
		var body map[string]any
		if err := json.Unmarshal(out, &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if body["stream"] != true {
			t.Fatalf("stream not forced: %s", out)
		}
	})
}

func FuzzRewriteAnthropicMessagesBody(f *testing.F) {
	for _, seed := range []string{
		`{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"m","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"x","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"missing","content":"old"}]}]}`,
		`{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"},1,{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"done"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]}]}]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		out, _, err := RewriteAnthropicMessagesBody(raw, "upstream", true)
		if err != nil {
			return
		}
		if !json.Valid(out) {
			t.Fatalf("invalid JSON: %s", out)
		}
		var body map[string]any
		if err := json.Unmarshal(out, &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if body["stream"] != true {
			t.Fatalf("stream not forced: %s", out)
		}
	})
}
