package providers

import (
	"encoding/json"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestResolveMaxOutputTokens(t *testing.T) {
	for _, test := range []struct {
		name            string
		request         translate.ChatRequest
		maximum         int
		protocolDefault int
		want            int
	}{
		{name: "catalog maximum when omitted", maximum: 128000, want: 128000},
		{name: "client limit below maximum", request: translate.ChatRequest{MaxTokens: json.RawMessage(`32000`)}, maximum: 128000, want: 32000},
		{name: "client limit clamped to maximum", request: translate.ChatRequest{MaxTokens: json.RawMessage(`256000`)}, maximum: 128000, want: 128000},
		{name: "max completion token spelling wins", request: translate.ChatRequest{MaxTokens: json.RawMessage(`32000`), MaxCompletionTokens: json.RawMessage(`64000`)}, maximum: 128000, want: 64000},
		{name: "protocol default without catalog cap", protocolDefault: 32000, want: 32000},
		{name: "unbounded explicit client limit without catalog cap", request: translate.ChatRequest{MaxTokens: json.RawMessage(`48000`)}, want: 48000},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ResolveMaxOutputTokens(test.request, test.maximum, test.protocolDefault); got != test.want {
				t.Fatalf("limit=%d, want %d", got, test.want)
			}
		})
	}
}

func TestRequestedMaxOutputTokens(t *testing.T) {
	for _, test := range []struct {
		name    string
		request translate.ChatRequest
		want    int
	}{
		{name: "omitted is zero"},
		{name: "null is zero", request: translate.ChatRequest{MaxTokens: json.RawMessage(`null`)}},
		{name: "zero is zero", request: translate.ChatRequest{MaxTokens: json.RawMessage(`0`)}},
		{name: "unparsable is zero", request: translate.ChatRequest{MaxTokens: json.RawMessage(`"nope"`)}},
		{name: "max_tokens read", request: translate.ChatRequest{MaxTokens: json.RawMessage(`4096`)}, want: 4096},
		{name: "max_completion_tokens wins", request: translate.ChatRequest{MaxTokens: json.RawMessage(`4096`), MaxCompletionTokens: json.RawMessage(`2048`)}, want: 2048},
		{name: "string spelling read", request: translate.ChatRequest{MaxTokens: json.RawMessage(`"8192"`)}, want: 8192},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := RequestedMaxOutputTokens(test.request); got != test.want {
				t.Fatalf("requested=%d, want %d", got, test.want)
			}
		})
	}
}

func TestClampToCeiling(t *testing.T) {
	for _, test := range []struct {
		name    string
		limit   int
		ceiling int
		want    int
	}{
		{name: "inside ceiling passes through", limit: 4096, ceiling: 128000, want: 4096},
		{name: "above ceiling is clamped", limit: 500000, ceiling: 128000, want: 128000},
		{name: "equal to ceiling passes through", limit: 128000, ceiling: 128000, want: 128000},
		{name: "zero ceiling declares nothing", limit: 500000, want: 500000},
		{name: "negative ceiling declares nothing", limit: 500000, ceiling: -1, want: 500000},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ClampToCeiling(test.limit, test.ceiling); got != test.want {
				t.Fatalf("limit=%d, want %d", got, test.want)
			}
		})
	}
}

func TestDeclaredOutputCeiling(t *testing.T) {
	for _, test := range []struct {
		name string
		caps ModelCapabilities
		want int
	}{
		{name: "nothing declared", caps: ModelCapabilities{}},
		{name: "output maximum wins", caps: ModelCapabilities{MaxOutput: 32000, ContextWindow: 200000}, want: 32000},
		{name: "context window when no output maximum", caps: ModelCapabilities{ContextWindow: 200000}, want: 200000},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := DeclaredOutputCeiling(test.caps); got != test.want {
				t.Fatalf("ceiling=%d, want %d", got, test.want)
			}
		})
	}
}
