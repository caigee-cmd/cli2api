package executor

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func benchSessionRequest() translate.ChatRequest {
	return translate.ChatRequest{
		Model: "claude-sonnet-4-5",
		Messages: []translate.ChatMessage{
			{Role: "system", Content: "You are a coding assistant working in the repository."},
			{Role: "user", Content: "Please inspect the routing layer and summarize the retry budget semantics in detail."},
			{Role: "assistant", Content: "I will inspect the routing layer and report the retry budget semantics with references."},
			{Role: "user", Content: []any{
				map[string]any{"type": "text", "text": "Continue with the session affinity and cooldown decision details please."},
			}},
		},
		Tools: []byte(`[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}]`),
	}
}

func BenchmarkSessionKeyFor(b *testing.B) {
	identity := auth.Identity{Kind: auth.KindKey, KeyID: "key-1"}
	req := benchSessionRequest()
	header := "session-3f0c8e2a"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if SessionKeyFor(header, identity, req) == "" {
			b.Fatal("empty session key")
		}
	}
}

func BenchmarkSessionKeyForContentSeed(b *testing.B) {
	identity := auth.Identity{Kind: auth.KindKey, KeyID: "key-1"}
	req := benchSessionRequest()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if SessionKeyFor("", identity, req) == "" {
			b.Fatal("empty session key")
		}
	}
}

func BenchmarkShardKeyFor(b *testing.B) {
	identity := auth.Identity{Kind: auth.KindKey, KeyID: "key-1"}
	req := benchSessionRequest()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if ShardKeyFor(identity, req, 8) == "" {
			b.Fatal("empty shard key")
		}
	}
}

func BenchmarkSessionKeyForHeader(b *testing.B) {
	identity := auth.Identity{Kind: auth.KindKey, KeyID: "key-1"}
	req := translate.ChatRequest{Model: "m"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = sessionKeyFor("session-3f0c8e2a", "", identity, req)
	}
}
