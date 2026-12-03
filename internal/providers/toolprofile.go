package providers

import (
	"strings"

	"github.com/caigee-cmd/cli2api/internal/toolcall"
)

// ToolProfile is the provider-declared contract routing needs before it
// reserves an account. It is deliberately coarser than each adapter's wire
// details: a capability is advertised only when the adapter can guarantee it.
type ToolProfile struct {
	Execution      toolcall.ExecutionLevel `json:"execution"`
	Choices        []toolcall.ChoiceMode   `json:"choices"`
	ParallelOff    bool                    `json:"parallel_off"`
	StrictSchema   bool                    `json:"strict_schema"`
	ResultFormat   string                  `json:"result_format"`
	StableStreamID bool                    `json:"stable_stream_id"`
}

func (p ToolProfile) SupportsChoice(mode toolcall.ChoiceMode) bool {
	if mode == "" || mode == toolcall.ChoiceUnspecified {
		return true
	}
	if p.Execution == toolcall.ExecutionNone {
		return false
	}
	for _, supported := range p.Choices {
		if supported == mode {
			return true
		}
	}
	return false
}

func (p ToolProfile) SupportsTools() bool {
	return p.Execution != "" && p.Execution != toolcall.ExecutionNone && len(p.Choices) > 0
}

func allChoices() []toolcall.ChoiceMode {
	return []toolcall.ChoiceMode{toolcall.ChoiceAuto, toolcall.ChoiceNone, toolcall.ChoiceRequired, toolcall.ChoiceNamed}
}

// ToolProfileFor declares the conservative per-family tool contract. A model
// may narrow it, but no adapter may claim a capability it cannot enforce:
// choice modes and parallel-off are routing gates, not documentation.
func ToolProfileFor(provider, model string) ToolProfile {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "qoder":
		return ToolProfile{Execution: toolcall.ExecutionNative, Choices: allChoices(), ParallelOff: true, StrictSchema: true, ResultFormat: "native", StableStreamID: true}
	case "workbuddy":
		// WorkBuddy converts function schemas and tool_choice, but its normalizer
		// rebuilds each function tool and drops the strict flag; the request body
		// now carries parallel_tool_calls, yet the adapter cannot guarantee that
		// upstream honors it.
		return ToolProfile{Execution: toolcall.ExecutionNative, Choices: allChoices(), ParallelOff: false, StrictSchema: false, ResultFormat: "native", StableStreamID: true}
	case "trae":
		// Trae converts choice, but drops the client's parallel limit and the
		// strict flag while rebuilding tools; `none` deletes tools instead of
		// using a native selector.
		return ToolProfile{Execution: toolcall.ExecutionNative, Choices: allChoices(), ParallelOff: false, StrictSchema: false, ResultFormat: "native", StableStreamID: true}
	case "devin":
		// The Connect-RPC request carries native tool definitions, tool calls,
		// results and a ChatToolChoice (auto/none/required/named). The adapter
		// rewrites namespaced names to stable aliases before sending.
		return ToolProfile{Execution: toolcall.ExecutionNative, Choices: allChoices(), ParallelOff: false, StrictSchema: false, ResultFormat: "native", StableStreamID: false}
	case "command":
		// Command sends tools but its request struct has no tool_choice field.
		return ToolProfile{Execution: toolcall.ExecutionPrompted, Choices: []toolcall.ChoiceMode{toolcall.ChoiceAuto}, ParallelOff: false, StrictSchema: false, ResultFormat: "prompt", StableStreamID: false}
	case "codex":
		// The Chat-compat payload rewrites function tools into Responses shape
		// and drops the strict flag.
		return ToolProfile{Execution: toolcall.ExecutionNative, Choices: allChoices(), ParallelOff: false, StrictSchema: false, ResultFormat: "responses", StableStreamID: true}
	case "meta":
		// Same Chat-compat normalization as Codex: function tools are rebuilt
		// without the strict flag.
		return ToolProfile{Execution: toolcall.ExecutionNative, Choices: allChoices(), ParallelOff: false, StrictSchema: false, ResultFormat: "responses", StableStreamID: true}
	case "zhipu", "kimi", "codearts":
		return ToolProfile{Execution: toolcall.ExecutionNative, Choices: allChoices(), ParallelOff: false, StrictSchema: true, ResultFormat: "openai_chat", StableStreamID: true}
	case "qwenwork":
		// Only `none` is special-cased; required/named have no native field.
		return ToolProfile{Execution: toolcall.ExecutionValidated, Choices: []toolcall.ChoiceMode{toolcall.ChoiceAuto, toolcall.ChoiceNone}, ParallelOff: false, StrictSchema: false, ResultFormat: "native", StableStreamID: true}
	case "kiro":
		// Kiro accepts Anthropic client tools but expresses partial selection in
		// the prompt; required/named cannot be guaranteed natively.
		return ToolProfile{Execution: toolcall.ExecutionPrompted, Choices: []toolcall.ChoiceMode{toolcall.ChoiceAuto, toolcall.ChoiceNone}, ParallelOff: false, StrictSchema: false, ResultFormat: "prompt", StableStreamID: false}
	case "doubaowork":
		// Tools are parsed from prompt/output and required/named are verified
		// after the fact. A validated profile is still not a native guarantee.
		return ToolProfile{Execution: toolcall.ExecutionValidated, Choices: allChoices(), ParallelOff: false, StrictSchema: false, ResultFormat: "prompt", StableStreamID: false}
	case "minimaxcode":
		// The Anthropic payload rebuilds each function tool as name +
		// input_schema, so the OpenAI strict flag is not forwarded.
		return ToolProfile{Execution: toolcall.ExecutionNative, Choices: allChoices(), ParallelOff: false, StrictSchema: false, ResultFormat: "anthropic", StableStreamID: true}
	case "opencode":
		// Chat/Responses/Anthropic payloads all rebuild function tools and drop
		// the OpenAI strict flag.
		return ToolProfile{Execution: toolcall.ExecutionNative, Choices: allChoices(), ParallelOff: false, StrictSchema: false, ResultFormat: "opencode", StableStreamID: true}
	default:
		return ToolProfile{}
	}
}
