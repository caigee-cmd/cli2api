package opencode

import (
	"context"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestSessionIDStableAcrossTurns(t *testing.T) {
	req := translate.ChatRequest{
		Model: "m",
		Messages: []translate.ChatMessage{
			{Role: "user", Content: "hello"},
			{Role: "assistant", Content: "hi"},
			{Role: "user", Content: "follow-up"},
		},
	}
	ctx := providers.WithConversation(context.Background(), "conv-a")
	first := sessionID(ctx, "acct-1", &req)
	second := sessionID(ctx, "acct-1", &req)
	if first == "" || first != second {
		t.Fatalf("stable session = %q / %q", first, second)
	}

	ctxOther := providers.WithConversation(context.Background(), "conv-b")
	if other := sessionID(ctxOther, "acct-1", &req); other == first {
		t.Fatal("different conversations must not share session ids")
	}

	// Without a gateway conversation key, the stable content seed still keeps
	// the same transcript on one upstream lane across appended turns.
	ctxNo := context.Background()
	a := sessionID(ctxNo, "acct-1", &req)
	b := sessionID(ctxNo, "acct-1", &req)
	if a == "" || a != b {
		t.Fatalf("content-seed session = %q / %q", a, b)
	}
	if a == first {
		t.Fatal("gateway conversation key and content seed must derive different ids")
	}
}
