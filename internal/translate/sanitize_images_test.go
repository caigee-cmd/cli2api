package translate

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSanitizeChatMessagesKeepsVisionToolImages(t *testing.T) {
	in := []ChatMessage{{
		Role:       "tool",
		ToolCallID: "t1",
		Content:    "caption",
		ToolResultImages: []any{
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAAA"}},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "file:///tmp/x.png"}},
		},
		ToolResultIsError: true,
	}}
	out := SanitizeChatMessages(in)
	if out[0].ToolResultIsError || len(out[0].ToolResultImages) != 0 {
		t.Fatalf("gateway-only fields survived: %+v", out[0])
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "tool_result_images") || strings.Contains(string(raw), "tool_result_is_error") {
		t.Fatalf("marshal leaked gateway fields: %s", raw)
	}
	parts, ok := out[0].Content.([]any)
	if !ok {
		t.Fatalf("content must become multimodal parts: %s", raw)
	}
	var urls []string
	var markers string
	for _, rawPart := range parts {
		part, _ := rawPart.(map[string]any)
		switch part["type"] {
		case "image_url":
			urls = append(urls, upstreamImageURLValue(part["image_url"]))
		case "text":
			text, _ := part["text"].(string)
			markers += text
		}
	}
	if len(urls) != 2 || urls[0] != "https://example.com/a.png" || urls[1] != "data:image/png;base64,AAAA" {
		t.Fatalf("vision urls = %v, want http + data URLs", urls)
	}
	if !strings.Contains(markers, "file:///tmp/x.png") {
		t.Fatalf("non-http image must fall back to a text marker: %s", raw)
	}
	if !contentHasText(parts, "caption") {
		t.Fatalf("original tool text lost: %s", raw)
	}
	// No-op path returns the same slice when nothing needs rewriting.
	plain := []ChatMessage{{Role: "user", Content: "hi"}}
	if got := SanitizeChatMessages(plain); &got[0] != &plain[0] {
		t.Fatal("plain messages must reuse the input slice")
	}
}

func TestSanitizeOpenAIWireMessagesKeepsVisionToolImages(t *testing.T) {
	body := map[string]any{
		"messages": []any{
			map[string]any{
				"role":         "tool",
				"tool_call_id": "t1",
				"content":      "caption",
				"tool_result_images": []any{
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}},
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAAA"}},
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": "file:///tmp/x.png"}},
				},
				"tool_result_is_error": true,
			},
		},
	}
	SanitizeOpenAIWireMessages(body)
	raw, _ := json.Marshal(body)
	if strings.Contains(string(raw), "tool_result_images") || strings.Contains(string(raw), "tool_result_is_error") {
		t.Fatalf("gateway-only fields survived: %s", raw)
	}
	message := body["messages"].([]any)[0].(map[string]any)
	parts, ok := message["content"].([]any)
	if !ok {
		t.Fatalf("content must become multimodal parts: %s", raw)
	}
	var urls []string
	var markers string
	for _, rawPart := range parts {
		part, _ := rawPart.(map[string]any)
		switch part["type"] {
		case "image_url":
			urls = append(urls, upstreamImageURLValue(part["image_url"]))
		case "text":
			text, _ := part["text"].(string)
			markers += text
		}
	}
	if len(urls) != 2 || urls[0] != "https://example.com/a.png" || urls[1] != "data:image/png;base64,AAAA" {
		t.Fatalf("vision urls = %v, want http + data URLs", urls)
	}
	if !strings.Contains(markers, "file:///tmp/x.png") {
		t.Fatalf("non-http image must fall back to a text marker: %s", raw)
	}
	if !contentHasText(parts, "caption") {
		t.Fatalf("original tool text lost: %s", raw)
	}
}

func contentHasText(parts []any, want string) bool {
	for _, raw := range parts {
		part, _ := raw.(map[string]any)
		if part["type"] == "text" {
			if text, _ := part["text"].(string); strings.Contains(text, want) {
				return true
			}
		}
	}
	return false
}
