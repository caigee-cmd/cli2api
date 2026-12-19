package policy

import (
	"encoding/json"
	"os"
	"testing"
)

func TestShadowInventEnvFacade(t *testing.T) {
	t.Setenv("CLI2API_SHADOW_INVENT", "1")
	RefreshShadowInvent()
	ResetInvent()
	if !ShadowInvent() {
		t.Fatal("expected on")
	}
	LogInvent("qoder", "max_input_tokens", "model_settings", "180000")
	got := RecentInvent()
	if len(got) != 1 || got[0].Field != "max_input_tokens" {
		t.Fatalf("got=%+v", got)
	}
	t.Setenv("CLI2API_SHADOW_INVENT", "")
	RefreshShadowInvent()
	if ShadowInvent() {
		t.Fatal("expected off")
	}
	_ = os.Unsetenv("CLI2API_SHADOW_INVENT")
}

func TestForceStreamTrueFacade(t *testing.T) {
	t.Setenv("CLI2API_SHADOW_INVENT", "1")
	RefreshShadowInvent()
	ResetInvent()
	t.Cleanup(func() {
		t.Setenv("CLI2API_SHADOW_INVENT", "")
		RefreshShadowInvent()
		ResetInvent()
	})
	fields := map[string]json.RawMessage{"model": json.RawMessage(`"m"`)}
	ForceStreamTrueRaw("codex", fields)
	if string(fields["stream"]) != "true" {
		t.Fatalf("raw stream=%s", fields["stream"])
	}
}
