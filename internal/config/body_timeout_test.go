package config

import (
	"testing"
	"time"
)

func TestLoadBodyReadTimeoutDefaultsAndOverrides(t *testing.T) {
	t.Setenv("CLI2API_BODY_READ_TIMEOUT", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BodyReadTimeout != 90*time.Second || DefaultBodyReadTimeout != 90*time.Second {
		t.Fatalf("default body read timeout = %s, want 90s", cfg.BodyReadTimeout)
	}
	t.Setenv("CLI2API_BODY_READ_TIMEOUT", "45s")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BodyReadTimeout != 45*time.Second {
		t.Fatalf("override body read timeout = %s, want 45s", cfg.BodyReadTimeout)
	}
	for _, bad := range []string{"0", "-1s", "soon"} {
		t.Setenv("CLI2API_BODY_READ_TIMEOUT", bad)
		if _, err := Load(); err == nil {
			t.Fatalf("CLI2API_BODY_READ_TIMEOUT=%q must fail closed", bad)
		}
	}
}
