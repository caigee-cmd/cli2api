package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// largeChatBody builds a realistic agent body: a long history plus a tool
// schema, with no session alias anywhere in it.
func largeChatBody(messages int) []byte {
	var b strings.Builder
	b.Grow(messages * 320)
	b.WriteString(`{"model":"deepseek-v4.1-flash","stream":true,"messages":[{"role":"system","content":"You are a coding agent working in a large repository."}`)
	for i := 0; i < messages; i++ {
		if i%2 == 0 {
			fmt.Fprintf(&b, `,{"role":"user","content":"Inspect package %d, list the exported helpers, and explain the retry budget semantics precisely."}`, i)
		} else {
			fmt.Fprintf(&b, `,{"role":"assistant","content":"Package %d exposes a small set of helpers; the retry budget is consumed per failure kind."}`, i)
		}
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

func BenchmarkConversationIDFromDecodedFieldsHeader(b *testing.B) {
	body := largeChatBody(400)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		b.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	if err != nil {
		b.Fatal(err)
	}
	req.Header.Set("Session-Id", "sess-1")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if id := conversationIDFromRequest(req, fields, len(body)); id != "sess-1" {
			b.Fatalf("id = %q", id)
		}
	}
}

func BenchmarkMediaAndConversationIDFromRequestBodyAlias(b *testing.B) {
	body := append([]byte(`{"session_id":"body-1",`), largeChatBody(400)[1:]...)
	req, err := http.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		fields, err := inspectCompatibilityMedia(body, "chat")
		if err != nil {
			b.Fatal(err)
		}
		if id := conversationIDFromRequest(req, fields, len(body)); id != "body-1" {
			b.Fatalf("id = %q", id)
		}
	}
}

func BenchmarkReadConversationBodyLargeChat(b *testing.B) {
	body := largeChatBody(400)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, err := readConversationBody(bytes.NewReader(body), maxChatRequestBytes)
		if err != nil || len(got) != len(body) {
			b.Fatalf("read = %d bytes, err=%v", len(got), err)
		}
	}
}
