package executor

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/toolcall"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestCanonicalToolingParsesChatAndNativeResponses(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","function":{"name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}]`)
	request, err := canonicalTooling(translate.ChatRequest{Tools: tools, ToolChoice: json.RawMessage(`"required"`)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !request.HasTools() || request.Protocol != toolcall.ProtocolChat || request.Choice.Mode != toolcall.ChoiceRequired || len(request.Specs) != 1 {
		t.Fatalf("chat tooling = %+v", request)
	}
	native, err := translate.ParseNativeResponses([]byte(`{"model":"m","input":"hi","tools":[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],"tool_choice":"auto","parallel_tool_calls":false}`))
	if err != nil {
		t.Fatal(err)
	}
	request, err = canonicalTooling(translate.ChatRequest{}, native)
	if err != nil {
		t.Fatal(err)
	}
	if request.Protocol != toolcall.ProtocolResponses || !request.HasTools() || request.Policy.Parallel == nil || *request.Policy.Parallel {
		t.Fatalf("native tooling = %+v", request)
	}
}

func TestCanonicalToolingRejectsMalformedNativeParallelFlag(t *testing.T) {
	native, err := translate.ParseNativeResponses([]byte(`{"model":"m","input":"hi","tools":[{"type":"function","name":"run","parameters":{"type":"object"}}],"parallel_tool_calls":"false"}`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = canonicalTooling(translate.ChatRequest{}, native)
	if err == nil || !strings.Contains(err.Error(), "parallel_tool_calls") {
		t.Fatalf("malformed parallel flag error = %v", err)
	}
}

func TestCanonicalToolingRejectsUnenforceableChoice(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}]`)
	_, err := canonicalTooling(translate.ChatRequest{Tools: tools, ToolChoice: json.RawMessage(`{"type":"function","function":{"name":"missing"}}`)}, nil)
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("named choice error = %v", err)
	}
	var prepareErr *PrepareError
	if !errors.As(err, &prepareErr) || prepareErr.Code != "invalid_tool_request" || prepareErr.Status != 400 {
		t.Fatalf("prepare error = %#v", err)
	}
}

func TestItemSupportsToolingUsesProviderContract(t *testing.T) {
	request, err := toolcall.ParseRequest(toolcall.ProtocolChat, json.RawMessage(`[{"type":"function","function":{"name":"run","parameters":{"type":"object"},"strict":true}}]`), json.RawMessage(`"required"`), boolPointer(false), toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		provider string
		want     bool
	}{
		{"qoder", true},
		{"codearts", false},    // required is native, but parallel=false is not guaranteed
		{"zhipu", false},       // required is native, but parallel=false is not guaranteed
		{"workbuddy", false},   // required is native, but strict is dropped by the normalizer
		{"trae", false},        // strict is dropped and parallel=false is not guaranteed
		{"codex", false},       // Chat-compat normalizer drops strict
		{"minimaxcode", false}, // Anthropic payload drops strict
		{"devin", false},       // only auto/none are enforceable
		{"command", false},     // only auto is enforceable
		{"qwenwork", false},    // auto/none only
		{"kiro", false},        // prompted auto/none only
	}
	for _, tc := range cases {
		item := Item{Provider: tc.provider}
		if got := (ChatExecutor{}).itemSupportsTooling(item, "m", request); got != tc.want {
			t.Fatalf("%s supports = %v, want %v", tc.provider, got, tc.want)
		}
	}
}

func TestItemSupportsToolingChoiceWithoutStrictOrParallelLimit(t *testing.T) {
	request, err := toolcall.ParseRequest(toolcall.ProtocolChat, json.RawMessage(`[{"type":"function","function":{"name":"run","parameters":{"type":"object"}}}]`), json.RawMessage(`"required"`), nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		provider string
		want     bool
	}{
		{"qoder", true},
		{"workbuddy", true},
		{"trae", true},
		{"codearts", true},
		{"zhipu", true},
		{"kimi", true},
		{"codex", true},
		{"meta", true},
		{"minimaxcode", true},
		{"opencode", true},
		{"doubaowork", true},
		{"devin", true},
		{"command", false},
		{"qwenwork", false},
		{"kiro", false},
	}
	for _, tc := range cases {
		item := Item{Provider: tc.provider}
		if got := (ChatExecutor{}).itemSupportsTooling(item, "m", request); got != tc.want {
			t.Fatalf("%s supports = %v, want %v", tc.provider, got, tc.want)
		}
	}
}

func boolPointer(value bool) *bool { return &value }
