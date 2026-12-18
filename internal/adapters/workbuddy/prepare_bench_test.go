package workbuddy

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	legacy "github.com/caigee-cmd/cli2api/internal/providers/workbuddy"
)

var benchSrc = []byte(`{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"},{"role":"assistant","tool_calls":[{"id":"1","type":"function","function":{"name":"a","arguments":"{}"}}]},{"role":"tool","tool_call_id":"1","content":"ok"}],"tools":[{"type":"function","function":{"name":"a","parameters":{"type":"object"}}}]}`)

func BenchmarkPrepareBodyLegacy(b *testing.B) {
	b.Setenv("CLI2API_ENGINE", "legacy")
	engine.Refresh()
	b.ReportAllocs()
	for b.Loop() {
		_ = legacy.PrepareBody(benchSrc)
	}
}

func BenchmarkPrepareBodyV2(b *testing.B) {
	b.Setenv("CLI2API_ENGINE", "v2")
	engine.Refresh()
	b.ReportAllocs()
	for b.Loop() {
		_, _, _ = PrepareBody(benchSrc)
	}
}

func BenchmarkPrepareBodyObjLegacy(b *testing.B) {
	b.Setenv("CLI2API_ENGINE", "legacy")
	engine.Refresh()
	b.ReportAllocs()
	for b.Loop() {
		body := map[string]any{
			"model":  "m",
			"stream": false,
			"messages": []any{
				map[string]any{"role": "user", "content": "hi"},
			},
		}
		legacy.PrepareBodyObj(body)
	}
}

func BenchmarkPrepareBodyObjV2(b *testing.B) {
	b.Setenv("CLI2API_ENGINE", "v2")
	engine.Refresh()
	b.ReportAllocs()
	for b.Loop() {
		body := map[string]any{
			"model":  "m",
			"stream": false,
			"messages": []any{
				map[string]any{"role": "user", "content": "hi"},
			},
		}
		legacy.PrepareBodyObj(body)
	}
}
