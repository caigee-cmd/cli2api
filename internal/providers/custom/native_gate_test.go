package custom

import (
	"context"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestSupportsNativeEntryFollowsCredentialProtocol(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name       string
		credential Credential
		model      string
		chat       bool
		messages   bool
		responses  bool
	}{
		{"openai", Credential{BaseURL: "https://api.example.com", Protocol: ProtocolOpenAI}, "gpt-4o", true, false, false},
		{"anthropic", Credential{BaseURL: "https://api.example.com", Protocol: ProtocolAnthropic}, "claude-sonnet-4", false, true, false},
		{"responses", Credential{BaseURL: "https://api.example.com", Protocol: ProtocolResponses}, "gpt-5", false, false, true},
		{"auto plain", Credential{BaseURL: "https://api.example.com", Protocol: ProtocolAuto}, "gpt-4o", true, false, false},
		{"auto anthropic prefix", Credential{BaseURL: "https://api.example.com", Protocol: ProtocolAuto}, "anthropic/claude-sonnet-4", false, true, false},
		{"auto responses prefix", Credential{BaseURL: "https://api.example.com", Protocol: ProtocolAuto}, "responses/gpt-5", false, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, accountID, cleanup := newTestClient(tc.credential)
			defer cleanup()
			if got := client.SupportsNativeEntry(ctx, accountID, providers.NativeEntryChat, tc.model); got != tc.chat {
				t.Fatalf("chat = %v, want %v", got, tc.chat)
			}
			if got := client.SupportsNativeEntry(ctx, accountID, providers.NativeEntryMessages, tc.model); got != tc.messages {
				t.Fatalf("messages = %v, want %v", got, tc.messages)
			}
			if got := client.SupportsNativeEntry(ctx, accountID, providers.NativeEntryResponses, tc.model); got != tc.responses {
				t.Fatalf("responses = %v, want %v", got, tc.responses)
			}
		})
	}
}
