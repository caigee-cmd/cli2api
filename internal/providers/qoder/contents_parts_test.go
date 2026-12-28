package qoder

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestUpstreamContentsKeepsInputImageAndFileMarkers(t *testing.T) {
	parts := upstreamContents("user", []any{
		map[string]any{"type": "text", "text": "look"},
		map[string]any{"type": "input_image", "image_url": map[string]any{"url": "https://example.com/a.png"}},
		map[string]any{"type": "document", "filename": "spec.pdf"},
		map[string]any{"type": "custom_widget", "id": "w1"},
	})
	if len(parts) != 4 {
		t.Fatalf("parts=%d want 4 (no silent drops): %#v", len(parts), parts)
	}
	img, _ := parts[1].(map[string]any)
	if img["type"] != "image_url" {
		t.Fatalf("input_image not mapped: %#v", parts[1])
	}
	doc, _ := parts[2].(map[string]any)
	if doc["type"] != "text" || !strings.Contains(doc["text"].(string), "spec.pdf") {
		t.Fatalf("document marker missing: %#v", parts[2])
	}
	unk, _ := parts[3].(map[string]any)
	if unk["type"] != "text" || !strings.Contains(unk["text"].(string), "custom_widget") {
		t.Fatalf("unknown part marker missing: %#v", parts[3])
	}
}

func TestBuildPlainChatBodyImageUrlsIncludeInputImage(t *testing.T) {
	req := translate.ChatRequest{
		Model: "qwen3.8-flash",
		Messages: []translate.ChatMessage{
			{Role: "user", Content: []any{
				map[string]any{"type": "input_image", "url": "https://example.com/b.png"},
			}},
		},
	}
	plain := BuildPlainChatBody(req, time.Now())
	cc, _ := plain["chat_context"].(map[string]any)
	urls, _ := cc["imageUrls"].([]any)
	if len(urls) != 1 || urls[0] != "https://example.com/b.png" {
		t.Fatalf("imageUrls=%#v", urls)
	}
	msgs, _ := plain["messages"].([]map[string]any)
	if len(msgs) == 0 {
		t.Fatal("messages empty")
	}
	contents, _ := msgs[0]["contents"].([]any)
	encoded, _ := json.Marshal(contents)
	if !strings.Contains(string(encoded), "https://example.com/b.png") {
		t.Fatalf("contents dropped image: %s", encoded)
	}
}
