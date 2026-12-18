package kimi

import "testing"

func BenchmarkPrepareBodyKimi(b *testing.B) {
	src := []byte(`{"model":"kimi-k2-thinking","stream":false,"temperature":0.6,` +
		`"messages":[{"role":"system","content":"You are a coding assistant."},` +
		`{"role":"developer","content":"Prefer minimal diffs."},` +
		`{"role":"user","content":"Inspect the routing layer."},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"call_function_read_file_1234567890_abcdefghijklmnopqrstuvwxyz_ABCDEFGHIJKLMNOPQRSTUVWXYZ_0123456789","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"internal/executor/chat.go\"}"}}]},` +
		`{"role":"tool","tool_call_id":"call_function_read_file_1234567890_abcdefghijklmnopqrstuvwxyz_ABCDEFGHIJKLMNOPQRSTUVWXYZ_0123456789","content":"package executor"}]}`)
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, _, err := PrepareBody(src)
		if err != nil || len(out) == 0 {
			b.Fatalf("prepare failed: %v", err)
		}
	}
}
