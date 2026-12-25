package translate

import (
	"strings"
	"testing"
)

func TestSelectStreamHopMatrix(t *testing.T) {
	cases := []struct {
		client   string
		upstream UpstreamProtocol
		want     StreamHop
	}{
		{ClientProtocolAnthropic, UpstreamOpenAI, StreamHopOpenAIToAnthropic},
		{ClientProtocolAnthropic, UpstreamAnthropic, StreamHopPassthrough},
		{ClientProtocolAnthropic, UpstreamResponses, StreamHopResponsesToAnthropic},
		{ClientProtocolChat, UpstreamAnthropic, StreamHopAnthropicToOpenAI},
		{ClientProtocolChat, UpstreamOpenAI, StreamHopPassthrough},
		{ClientProtocolChat, UpstreamResponses, StreamHopResponsesToOpenAI},
		{ClientProtocolResponses, UpstreamOpenAI, StreamHopOpenAIToResponses},
		{ClientProtocolResponses, UpstreamAnthropic, StreamHopAnthropicToResponses},
		{"", "", StreamHopPassthrough},
	}
	for _, tc := range cases {
		if got := SelectStreamHop(tc.client, tc.upstream); got != tc.want {
			t.Fatalf("SelectStreamHop(%q,%q)=%q want %q", tc.client, tc.upstream, got, tc.want)
		}
	}
}

func TestMapStopReasonsRoundTripEdges(t *testing.T) {
	if got := mapAnthropicStopToOpenAI("tool_use"); got != "tool_calls" {
		t.Fatalf("tool_use → %q", got)
	}
	if got := mapAnthropicStopToOpenAI("max_tokens"); got != "length" {
		t.Fatalf("max_tokens → %q", got)
	}
	if got := mapAnthropicStopToOpenAI("refusal"); got != "content_filter" {
		t.Fatalf("refusal → %q", got)
	}
	if got := MapOpenAIFinishToAnthropic("tool_calls", false); got != "tool_use" {
		t.Fatalf("tool_calls → %q", got)
	}
	if got := MapOpenAIFinishToAnthropic("stop", true); got != "tool_use" {
		t.Fatalf("stop+tools → %q", got)
	}
	if got := MapOpenAIFinishToAnthropic("content_filter", false); got != "refusal" {
		t.Fatalf("content_filter → %q", got)
	}
}

func TestRequestDropTablesDocumentTopKAndCacheControl(t *testing.T) {
	foundTopK := false
	for _, drop := range anthropicToChatRequestDrops() {
		if drop.Field == "top_k" && drop.To == UpstreamOpenAI {
			foundTopK = true
			if !strings.Contains(drop.Reason, "top_k") {
				t.Fatalf("top_k drop reason too vague: %q", drop.Reason)
			}
		}
	}
	if !foundTopK {
		t.Fatal("Anthropic→OpenAI request drops must document top_k")
	}
	foundCache := false
	for _, drop := range anthropicToChatRequestDrops() {
		if drop.Field == "cache_control" {
			foundCache = true
		}
	}
	if !foundCache {
		t.Fatal("Anthropic→OpenAI request drops must document cache_control")
	}
}
