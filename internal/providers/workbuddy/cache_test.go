package workbuddy

import (
	"strings"
	"testing"
)

func TestWorkBuddyOutcomePreservesPromptCacheHitTokens(t *testing.T) {
	aggregate := chatAggregate{
		Model:    "deepseek-v4.1",
		HasUsage: true,
		Usage:    []byte(`{"prompt_tokens":100,"completion_tokens":50,"prompt_cache_hit_tokens":80}`),
	}
	out, err := outcomeFromAggregate(aggregate)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if out.CacheReadTokens == nil || *out.CacheReadTokens != 80 {
		t.Fatalf("expected CacheReadTokens 80, got %v", out.CacheReadTokens)
	}
}

func TestAggregateOmitsInventedFinishReason(t *testing.T) {
	aggregate, err := Aggregate(strings.NewReader(strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":""}]}`,
		`data: [DONE]`,
		``,
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	out, err := outcomeFromAggregate(aggregate)
	if err != nil {
		t.Fatal(err)
	}
	if out.Content != "hi" {
		t.Fatalf("content=%q", out.Content)
	}
	// Pass-through: upstream omit must not invent finish_reason "stop".
	if out.FinishReason != "" {
		t.Fatalf("must not invent finish_reason: %q", out.FinishReason)
	}
	// Pass-through: omit invented id/created and usage.source when upstream sent neither.
	if aggregate.HasID {
		t.Fatalf("must not invent id: %q", aggregate.ID)
	}
	if aggregate.HasCreated {
		t.Fatalf("must not invent created: %d", aggregate.Created)
	}
	if out.UsageSource != "" {
		t.Fatalf("must not invent usage source: %q", out.UsageSource)
	}
}
