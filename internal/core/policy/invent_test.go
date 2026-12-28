package policy

import (
	"encoding/json"
	"os"
	"testing"
)

func TestShadowInventEnv(t *testing.T) {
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

func TestDiffOutboundBodies(t *testing.T) {
	t.Setenv("CLI2API_SHADOW_INVENT", "1")
	RefreshShadowInvent()
	ResetInvent()
	DiffOutboundBodies("workbuddy",
		[]byte(`{"stream":true,"cache_retention":"long","model":"m"}`),
		[]byte(`{"stream":true,"model":"m"}`),
	)
	got := RecentInvent()
	if len(got) != 1 || got[0].Field != "cache_retention" || got[0].Source != "live_only" {
		t.Fatalf("got=%+v", got)
	}
	t.Setenv("CLI2API_SHADOW_INVENT", "")
	RefreshShadowInvent()
}

func TestForceStreamTrueOverrideOnly(t *testing.T) {
	t.Setenv("CLI2API_SHADOW_INVENT", "1")
	RefreshShadowInvent()
	ResetInvent()
	t.Cleanup(func() {
		t.Setenv("CLI2API_SHADOW_INVENT", "")
		RefreshShadowInvent()
		ResetInvent()
	})

	body := map[string]any{"model": "m"}
	ForceStreamTrue("wb", body)
	if body["stream"] != true {
		t.Fatalf("stream=%#v", body["stream"])
	}
	if len(RecentInvent()) != 0 {
		t.Fatalf("omit must be silent, got %+v", RecentInvent())
	}

	ResetInvent()
	body = map[string]any{"stream": false}
	ForceStreamTrue("wb", body)
	found := false
	for _, ev := range RecentInvent() {
		if ev.Field == "stream" && ev.Source == "protocol_override" {
			found = true
		}
	}
	if !found {
		t.Fatalf("false→true must LogInvent protocol_override, got %+v", RecentInvent())
	}

	ResetInvent()
	fields := map[string]json.RawMessage{"model": json.RawMessage(`"m"`)}
	ForceStreamTrueRaw("codex", fields)
	if string(fields["stream"]) != "true" {
		t.Fatalf("raw stream=%s", fields["stream"])
	}
	if len(RecentInvent()) != 0 {
		t.Fatalf("raw omit must be silent, got %+v", RecentInvent())
	}
}
