package providers

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/toolcall"
)

func TestEveryToolProviderHasAContract(t *testing.T) {
	for _, descriptor := range List() {
		if !descriptor.Capabilities.Tools {
			continue
		}
		profile := ToolProfileFor(descriptor.ID, "")
		if !profile.SupportsTools() {
			t.Fatalf("%s advertises tools but has no tool contract: %+v", descriptor.ID, profile)
		}
		if profile.Execution == toolcall.ExecutionNone || profile.ResultFormat == "" {
			t.Fatalf("%s has an incomplete contract: %+v", descriptor.ID, profile)
		}
		seen := map[toolcall.ChoiceMode]bool{}
		for _, choice := range profile.Choices {
			if choice == toolcall.ChoiceUnspecified || seen[choice] {
				t.Fatalf("%s has an invalid choice list: %+v", descriptor.ID, profile.Choices)
			}
			seen[choice] = true
		}
	}
}

func TestToolProfileChoiceParallelAndSchemaMatrix(t *testing.T) {
	type expectation struct {
		choices     []toolcall.ChoiceMode
		parallelOff bool
		strict      bool
	}
	want := map[string]expectation{
		"qoder":       {allChoices(), true, true},
		"workbuddy":   {allChoices(), false, false},
		"trae":        {allChoices(), false, false},
		"devin":       {allChoices(), false, false},
		"command":     {[]toolcall.ChoiceMode{toolcall.ChoiceAuto}, false, false},
		"codex":       {allChoices(), false, false},
		"meta":        {allChoices(), false, false},
		"zhipu":       {allChoices(), false, true},
		"kimi":        {allChoices(), false, true},
		"codearts":    {allChoices(), false, true},
		"qwenwork":    {[]toolcall.ChoiceMode{toolcall.ChoiceAuto, toolcall.ChoiceNone}, false, false},
		"kiro":        {[]toolcall.ChoiceMode{toolcall.ChoiceAuto, toolcall.ChoiceNone}, false, false},
		"doubaowork":  {allChoices(), false, false},
		"minimaxcode": {allChoices(), false, false},
		"opencode":    {allChoices(), false, false},
	}
	if len(want) != len(List()) {
		t.Fatalf("matrix covers %d providers, registry has %d", len(want), len(List()))
	}
	for provider, expected := range want {
		profile := ToolProfileFor(provider, "some-model")
		if profile.ParallelOff != expected.parallelOff || profile.StrictSchema != expected.strict {
			t.Fatalf("%s policy = %+v, want parallelOff=%v strict=%v", provider, profile, expected.parallelOff, expected.strict)
		}
		for _, mode := range []toolcall.ChoiceMode{toolcall.ChoiceAuto, toolcall.ChoiceNone, toolcall.ChoiceRequired, toolcall.ChoiceNamed} {
			allowed := false
			for _, choice := range expected.choices {
				allowed = allowed || choice == mode
			}
			if profile.SupportsChoice(mode) != allowed {
				t.Fatalf("%s SupportsChoice(%s) = %v, want %v", provider, mode, !allowed, allowed)
			}
		}
	}
}

func TestUnknownProviderHasNoToolContract(t *testing.T) {
	profile := ToolProfileFor("unknown", "model")
	if profile.SupportsTools() || profile.SupportsChoice(toolcall.ChoiceAuto) {
		t.Fatalf("unknown provider must not claim tools: %+v", profile)
	}
}
