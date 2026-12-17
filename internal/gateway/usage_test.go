package gateway

import (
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
