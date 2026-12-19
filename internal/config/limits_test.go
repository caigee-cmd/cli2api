package config

import (
	"testing"
	"time"
)

func TestLoadBodyAndShutdownDefaults(t *testing.T) {
	t.Setenv("CLI2API_MAX_BODY_BYTES", "")
	t.Setenv("CLI2API_MAX_DECOMPRESSED_BODY_BYTES", "")
	t.Setenv("CLI2API_SHUTDOWN_TIMEOUT", "")
	t.Setenv("CLI2API_READY_DRAIN_DELAY", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxRequestBodyBytes != DefaultMaxRequestBodyBytes || cfg.MaxInflatedBodyBytes != DefaultMaxRequestBodyBytes {
		t.Fatalf("body limits = %d/%d", cfg.MaxRequestBodyBytes, cfg.MaxInflatedBodyBytes)
	}
	if cfg.ShutdownTimeout != DefaultShutdownTimeout {
		t.Fatalf("shutdown timeout = %s", cfg.ShutdownTimeout)
	}
	if cfg.ReadyDrainDelay != DefaultReadyDrainDelay {
		t.Fatalf("ready drain delay = %s", cfg.ReadyDrainDelay)
	}
}

func TestLoadConfigurableLimitsAndDurations(t *testing.T) {
	t.Setenv("CLI2API_MAX_BODY_BYTES", "1048576")
	t.Setenv("CLI2API_MAX_DECOMPRESSED_BODY_BYTES", "2097152")
	t.Setenv("CLI2API_SHUTDOWN_TIMEOUT", "90s")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxRequestBodyBytes != 1<<20 || cfg.MaxInflatedBodyBytes != 2<<20 {
		t.Fatalf("body limits = %d/%d", cfg.MaxRequestBodyBytes, cfg.MaxInflatedBodyBytes)
	}
	if cfg.ShutdownTimeout != 90*time.Second {
		t.Fatalf("shutdown timeout = %s", cfg.ShutdownTimeout)
	}
	t.Setenv("CLI2API_SHUTDOWN_TIMEOUT", "120")
	cfg, err = Load()
	if err != nil || cfg.ShutdownTimeout != 120*time.Second {
		t.Fatalf("bare seconds: %s err=%v", cfg.ShutdownTimeout, err)
	}
	t.Setenv("CLI2API_READY_DRAIN_DELAY", "0")
	cfg, err = Load()
	if err != nil || cfg.ReadyDrainDelay != 0 {
		t.Fatalf("ready drain delay 0: %s err=%v", cfg.ReadyDrainDelay, err)
	}
	t.Setenv("CLI2API_READY_DRAIN_DELAY", "15s")
	cfg, err = Load()
	if err != nil || cfg.ReadyDrainDelay != 15*time.Second {
		t.Fatalf("ready drain delay: %s err=%v", cfg.ReadyDrainDelay, err)
	}
}

func TestLoadRejectsMalformedLimits(t *testing.T) {
	for _, tc := range []struct{ name, value string }{
		{"CLI2API_MAX_BODY_BYTES", "0"},
		{"CLI2API_MAX_BODY_BYTES", "-5"},
		{"CLI2API_MAX_BODY_BYTES", "64MiB"},
		{"CLI2API_MAX_DECOMPRESSED_BODY_BYTES", "abc"},
		{"CLI2API_SHUTDOWN_TIMEOUT", "0s"},
		{"CLI2API_SHUTDOWN_TIMEOUT", "soon"},
	} {
		t.Setenv(tc.name, tc.value)
		if _, err := Load(); err == nil {
			t.Fatalf("%s=%q must fail closed", tc.name, tc.value)
		}
	}
}
