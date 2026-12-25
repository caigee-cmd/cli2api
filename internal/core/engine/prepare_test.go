package engine_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	"github.com/caigee-cmd/cli2api/internal/core/policy"
)

func TestApplyOutboundJSONEmptyTransformsPassthrough(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "legacy")
	engine.Refresh()
	t.Cleanup(engine.Refresh)

	src := []byte(`{"stream":false}`)
	got, trace, err := engine.ApplyOutboundJSON(context.Background(), "demo", src, nil, func(b []byte) []byte {
		return []byte(`{"should":"not-use-legacy"}`)
	})
	if err != nil || len(trace) != 0 {
		t.Fatalf("trace=%v err=%v", trace, err)
	}
	// Exclusive Spec+Hooks with empty IDs must keep the body (not call legacy).
	var obj map[string]any
	if json.Unmarshal(got, &obj) != nil || obj["stream"] != false {
		t.Fatalf("got=%s", got)
	}
}

func TestMaybePrepareJSONRunsUnderLegacyEnv(t *testing.T) {
	// Outbound prepare is exclusive Spec+Hooks; ENGINE env is ignored.
	t.Setenv("CLI2API_ENGINE", "legacy")
	engine.Refresh()
	t.Cleanup(engine.Refresh)
	src := []byte(`{"stream":false}`)
	got := engine.MaybePrepareJSON(context.Background(), "kimi", src, func(m map[string]any) bool {
		m["stream"] = true
		return true
	})
	var obj map[string]any
	if json.Unmarshal(got, &obj) != nil || obj["stream"] != true {
		t.Fatalf("got=%s", got)
	}
}

func TestApplyOutboundMapMutatesUnderLegacyEnv(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "legacy")
	engine.Refresh()
	t.Cleanup(engine.Refresh)

	name := "test.apply_outbound.force"
	_ = policy.Register(name, policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		body["stream"] = true
		return policy.TraceEntry{Name: name, Class: policy.ClassProtocol}
	})
	body := map[string]any{"stream": false}
	ok := engine.ApplyOutboundMap(context.Background(), "demo", body, []string{name}, func(b []byte) []byte { return b })
	if !ok || body["stream"] != true {
		t.Fatalf("ok=%v body=%#v", ok, body)
	}
}

func TestApplyOutboundMapLeavesBodyUntouchedOnFailure(t *testing.T) {
	engine.Refresh()
	t.Cleanup(engine.Refresh)

	okName := "test.apply_outbound.ok_then_fail"
	_ = policy.Register(okName, policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		body["stream"] = true
		body["touched"] = true
		return policy.TraceEntry{Name: okName, Class: policy.ClassProtocol}
	})
	body := map[string]any{"stream": false, "model": "m"}
	ok := engine.ApplyOutboundMap(context.Background(), "demo", body, []string{okName, "missing.transform"}, nil)
	if ok {
		t.Fatal("expected false when a later transform is missing")
	}
	if body["stream"] != false || body["touched"] != nil || body["model"] != "m" {
		t.Fatalf("dst must stay untouched on failure: %#v", body)
	}
}
