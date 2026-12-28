package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/executor"
)

func TestBuildChatUsageOmitsInventedSource(t *testing.T) {
	usage := BuildChatUsage(executor.ChatResult{
		PromptTokens:     3,
		CompletionTokens: 1,
	})
	if _, ok := usage["source"]; ok {
		t.Fatalf("pass-through must omit invented usage source: %#v", usage)
	}
	withSource := BuildChatUsage(executor.ChatResult{
		PromptTokens:     3,
		CompletionTokens: 1,
		UsageSource:      "upstream",
	})
	if withSource["source"] != "upstream" {
		t.Fatalf("client/upstream source must pass through: %#v", withSource)
	}
}

func TestRelayOpenAIStreamUsageSourceDefaultDoesNotRewriteClientFrames(t *testing.T) {
	body := strings.Join([]string{
		`data: {"id":"1","choices":[{"delta":{"content":"hi"}}]}`,
		`data: {"id":"1","model":"m","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"credit":0.5}}`,
		`data: [DONE]`,
		"",
	}, "\n")
	for _, test := range []struct {
		name        string
		defaultFrom string
		want        string
	}{
		{name: "upstream default", defaultFrom: "upstream", want: "upstream"},
		{name: "sourceless estimate", defaultFrom: "", want: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			stats, err := relayOpenAIStreamWithUsageSource(recorder, strings.NewReader(body), nil, test.defaultFrom)
			if err != nil {
				t.Fatal(err)
			}
			if stats.UsageSource != test.want {
				t.Fatalf("usage source = %q, want %q", stats.UsageSource, test.want)
			}
			if stats.PromptTokens == nil || *stats.PromptTokens != 3 || stats.Credits == nil || *stats.Credits != 0.5 {
				t.Fatalf("usage stats = %+v", stats)
			}
			if strings.Contains(recorder.Body.String(), `"source"`) {
				t.Fatalf("relay must not inject source into client SSE: %s", recorder.Body.String())
			}
		})
	}
	// An explicit provider source still wins over the default.
	explicit := strings.Join([]string{
		`data: {"id":"1","choices":[{"delta":{"content":"hi"}}]}`,
		`data: {"id":"1","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"source":"provider"}}`,
		`data: [DONE]`,
		"",
	}, "\n")
	stats, err := relayOpenAIStreamWithUsageSource(httptest.NewRecorder(), strings.NewReader(explicit), nil, "upstream")
	if err != nil || stats.UsageSource != "provider" {
		t.Fatalf("explicit source = %q err=%v", stats.UsageSource, err)
	}
}
