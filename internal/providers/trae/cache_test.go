package trae

import (
	"strings"
	"testing"
)

func TestTraeOutcomePreservesPromptCache(t *testing.T) {
	cached := 80
	aggregate := soloAggregate{
		Model: "glm-5.2",
		Usage: &soloUsage{
			PromptTokens:        100,
			CompletionTokens:    50,
			CachedTokensDetails: &cached,
		},
	}
	out, err := outcomeFromAggregate(aggregate, "fallback")
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if out.CacheReadTokens == nil || *out.CacheReadTokens != 80 {
		t.Fatalf("expected CacheReadTokens 80, got %v", out.CacheReadTokens)
	}
	if out.UsageSource != "upstream" {
		t.Fatalf("present usage must label source: %q", out.UsageSource)
	}
	// Pass-through: no choices / finish must not invent finish_reason "stop".
	if out.FinishReason != "" {
		t.Fatalf("must not invent finish_reason: %q", out.FinishReason)
	}
}

func TestAggregateOmitsInventedFinishReason(t *testing.T) {
	sse := strings.Join([]string{
		"event: output",
		`data: {"response":"hi"}`,
		"",
		"event: done",
		`data: {}`,
		"",
	}, "\n")
	aggregate, err := Aggregate(strings.NewReader(sse))
	if err != nil {
		t.Fatal(err)
	}
	out, err := outcomeFromAggregate(aggregate, "fallback")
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
	// Pass-through: omit invented usage.source when upstream sent no usage.
	if out.UsageSource != "" {
		t.Fatalf("must not invent usage source: %q", out.UsageSource)
	}
}

func TestOutcomeFromAggregateOmitsInventedUsageSource(t *testing.T) {
	out, err := outcomeFromAggregate(soloAggregate{
		Model:   "glm-5.2",
		Content: "hi",
	}, "fallback")
	if err != nil {
		t.Fatal(err)
	}
	if out.UsageSource != "" || out.PromptTokens != 0 || out.CompletionTokens != 0 {
		t.Fatalf("must not invent usage: source=%q tokens=%d/%d", out.UsageSource, out.PromptTokens, out.CompletionTokens)
	}
}

func TestNormalizeTraeUsageCacheAliases(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		want int
	}{
		{name: "cache read input tokens", raw: `{"prompt_tokens":100,"cache_read_input_tokens":64}`, want: 64},
		{name: "cached tokens", raw: `{"prompt_tokens":100,"cached_tokens":32}`, want: 32},
		{name: "cached content token count", raw: `{"prompt_tokens":100,"cached_content_token_count":16}`, want: 16},
		{name: "input tokens details", raw: `{"prompt_tokens":100,"input_tokens_details":{"cached_tokens":8}}`, want: 8},
	} {
		t.Run(test.name, func(t *testing.T) {
			normalized, ok := normalizeTraeUsage([]byte(test.raw)).(map[string]any)
			if !ok {
				t.Fatalf("normalized type = %T", normalizeTraeUsage([]byte(test.raw)))
			}
			value, ok := normalized["cache_read_tokens"].(float64)
			if !ok || int(value) != test.want {
				t.Fatalf("cache_read_tokens = %v, want %d", normalized["cache_read_tokens"], test.want)
			}
			parsed := parseSoloUsage([]byte(test.raw))
			if parsed == nil || parsed.CacheReadTokens == nil || *parsed.CacheReadTokens != test.want {
				t.Fatalf("parseSoloUsage cache_read = %v, want %d", parsed, test.want)
			}
		})
	}
}
