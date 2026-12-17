package qoder

import (
	"encoding/json"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestQoderDirectPreservesPromptCacheHitTokens(t *testing.T) {
	raw := json.RawMessage(`{"prompt_tokens":100,"completion_tokens":50,"prompt_tokens_details":{"cached_tokens":80}}`)
	var out providers.ChatOutcome
	applyUsage(&out, raw)
	if out.CacheReadTokens == nil || *out.CacheReadTokens != 80 {
		t.Fatalf("expected CacheReadTokens 80, got %v", out.CacheReadTokens)
	}
	if out.UsageSource != "upstream" {
		t.Fatalf("parsed usage must mark source upstream, got %q", out.UsageSource)
	}

	rawHit := json.RawMessage(`{"prompt_tokens":100,"completion_tokens":50,"prompt_cache_hit_tokens":75}`)
	var outHit providers.ChatOutcome
	applyUsage(&outHit, rawHit)
	if outHit.CacheReadTokens == nil || *outHit.CacheReadTokens != 75 {
		t.Fatalf("expected CacheReadTokens 75, got %v", outHit.CacheReadTokens)
	}
}

func TestQoderDirectApplyUsageOmitsEstimateOnMissing(t *testing.T) {
	var out providers.ChatOutcome
	applyUsage(&out, nil)
	if out.UsageSource != "" {
		t.Fatalf("missing usage must not invent estimate, got %q", out.UsageSource)
	}
	applyUsage(&out, json.RawMessage(`not-json`))
	if out.UsageSource != "" {
		t.Fatalf("unparseable usage must not invent estimate, got %q", out.UsageSource)
	}
}

func TestOutcomeFromUpstreamSSEOmitsInventedFinish(t *testing.T) {
	raw := []byte("data: {\"body\":{\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}}\n\n")
	out, err := outcomeFromUpstreamSSE("m", raw)
	if err != nil {
		t.Fatal(err)
	}
	if out.Content != "hi" {
		t.Fatalf("content = %q", out.Content)
	}
	if out.FinishReason != "" {
		t.Fatalf("must not invent finish_reason: %q", out.FinishReason)
	}
	if out.UsageSource != "" {
		t.Fatalf("must not invent usage source: %q", out.UsageSource)
	}
}
