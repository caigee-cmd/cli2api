package stream_test

import (
	"errors"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/stream"
)

func TestParseFrameJoinsDataLines(t *testing.T) {
	event, data := stream.ParseFrame([]string{
		"event: delta",
		"data: hello",
		"data: world",
	})
	if event != "delta" || data != "hello\nworld" {
		t.Fatalf("event=%q data=%q", event, data)
	}
}

func TestIsClientDisconnect(t *testing.T) {
	if stream.IsClientDisconnect(errors.New("other")) {
		t.Fatal("plain error must not count as disconnect")
	}
	if !stream.IsClientDisconnect(stream.NewWriteError(errors.New("gone"))) {
		t.Fatal("WriteError must count as disconnect")
	}
}

func TestParseUsageLine(t *testing.T) {
	stats, ok := stream.ParseUsageLine(`data: {"model":"m","usage":{"prompt_tokens":1,"completion_tokens":2,"source":"upstream"}}`)
	if !ok || stats.Model != "m" || stats.PromptTokens == nil || *stats.PromptTokens != 1 {
		t.Fatalf("stats=%+v ok=%v", stats, ok)
	}
	if stats.UsageSource != "upstream" {
		t.Fatalf("source=%q", stats.UsageSource)
	}
}

func TestParseUsageLineWithSourcePreservesExplicitAndEmptySemantics(t *testing.T) {
	upstream, ok := stream.ParseUsageLineWithSource(`data: {"usage":{"prompt_tokens":1,"completion_tokens":2}}`, "upstream")
	if !ok || upstream.UsageSource != "upstream" {
		t.Fatalf("default upstream source=%q ok=%v", upstream.UsageSource, ok)
	}
	explicit, ok := stream.ParseUsageLineWithSource(`data: {"usage":{"prompt_tokens":1,"completion_tokens":2,"source":"estimate"}}`, "upstream")
	if !ok || explicit.UsageSource != "estimate" {
		t.Fatalf("explicit source must win: %q ok=%v", explicit.UsageSource, ok)
	}
	empty, ok := stream.ParseUsageLineWithSource(`data: {"usage":{}}`, "upstream")
	if !ok || empty.UsageSource != "" {
		t.Fatalf("empty usage must stay sourceless: %q ok=%v", empty.UsageSource, ok)
	}
	estimated, ok := stream.ParseUsageLineWithSource(`data: {"usage":{"prompt_tokens":1,"completion_tokens":2}}`, "")
	if !ok || estimated.UsageSource != "" {
		t.Fatalf("empty default must preserve sourceless estimation: %q ok=%v", estimated.UsageSource, ok)
	}
	if _, ok := stream.ParseUsageLineWithSource(`data: {"choices":[]}`, "upstream"); ok {
		t.Fatal("frame without usage must not parse as usage")
	}
}
