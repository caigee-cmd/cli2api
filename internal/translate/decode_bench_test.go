package translate

import (
	"strings"
	"testing"
)

func benchChatBody(messages int) []byte {
	var b strings.Builder
	b.Grow(512 + messages*220)
	b.WriteString(`{"model":"claude-sonnet-4-5","stream":true,"max_tokens":4096,"temperature":0.7,`)
	b.WriteString(`"tools":[{"type":"function","function":{"name":"read_file","description":"Read a file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}],`)
	b.WriteString(`"messages":[{"role":"system","content":"You are a coding assistant working in the repository."}`)
	for i := 0; i < messages; i++ {
		if i%2 == 0 {
			b.WriteString(`,{"role":"user","content":[{"type":"text","text":"Please inspect the routing layer and summarize the retry budget semantics in detail."}]}`)
		} else {
			b.WriteString(`,{"role":"assistant","content":"I will inspect the routing layer and report the retry budget semantics with references."}`)
		}
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

func benchMessagesBody(messages int) []byte {
	var b strings.Builder
	b.Grow(512 + messages*220)
	b.WriteString(`{"model":"claude-sonnet-4-5","stream":true,"max_tokens":4096,"system":[{"type":"text","text":"You are a coding assistant working in the repository.","cache_control":{"type":"ephemeral"}}],"tools":[{"name":"read_file","description":"Read a file","input_schema":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],"messages":[{"role":"user","content":[{"type":"text","text":"Please inspect the routing layer and summarize the retry budget semantics in detail.","cache_control":{"type":"ephemeral"}}]}`)
	for i := 0; i < messages; i++ {
		if i%2 == 0 {
			b.WriteString(`,{"role":"assistant","content":[{"type":"text","text":"I will inspect the routing layer and report the retry budget semantics with references."}]}`)
		} else {
			b.WriteString(`,{"role":"user","content":[{"type":"text","text":"Continue with the session affinity and cooldown decision details please."}]}`)
		}
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

func benchResponsesBody(items int) []byte {
	var b strings.Builder
	b.Grow(512 + items*220)
	b.WriteString(`{"model":"gpt-5.2-codex","stream":true,"instructions":"You are a coding assistant working in the repository.","tools":[{"type":"function","name":"read_file","description":"Read a file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Please inspect the routing layer and summarize the retry budget semantics in detail."}]}`)
	for i := 0; i < items; i++ {
		b.WriteString(`,{"type":"message","role":"assistant","content":[{"type":"output_text","text":"I will inspect the routing layer and report the retry budget semantics with references."}]}`)
		b.WriteString(`,{"type":"message","role":"user","content":[{"type":"input_text","text":"Continue with the session affinity and cooldown decision details please."}]}`)
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

func BenchmarkParseChat(b *testing.B) {
	body := benchChatBody(20)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ParseChat(body); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseMessages(b *testing.B) {
	body := benchMessagesBody(20)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ParseMessages(body); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseResponses(b *testing.B) {
	body := benchResponsesBody(20)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ParseResponses(body); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkContentSessionSeed(b *testing.B) {
	req, err := ParseChat(benchChatBody(20))
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if ContentSessionSeed(req) == "" {
			b.Fatal("empty seed")
		}
	}
}

func BenchmarkPrefixSessionSeed(b *testing.B) {
	req, err := ParseChat(benchChatBody(20))
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if PrefixSessionSeed(req) == "" {
			b.Fatal("empty seed")
		}
	}
}
