package config

import (
	"testing"
	"time"
)

func TestLoadDoesNotReadAPIKeyFromEnvironment(t *testing.T) {
	t.Setenv("PROXY_API_KEY", "environment-key")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ProxyAPIKey != "" {
		t.Fatalf("got %q", cfg.ProxyAPIKey)
	}
}

func TestLoadAccountRuntimeDefaults(t *testing.T) {
	t.Setenv("QODER_DATA_DIR", "/tmp/qoder-data")
	t.Setenv("QODER_WORKER_BASE_PORT", "33000")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != "/tmp/qoder-data" || cfg.WorkerBasePort != 33000 || cfg.RuntimeDir == "" {
		t.Fatalf("runtime config = %+v", cfg)
	}
	if cfg.NodeBinary == "" || cfg.WorkerDaemonPath == "" || cfg.QoderCLIPath == "" || cfg.UpdateSocketPath == "" {
		t.Fatalf("missing runtime paths: %+v", cfg)
	}
}

func TestLoadLocalUpdaterEndpoint(t *testing.T) {
	t.Setenv("UPDATE_AGENT_URL", "http://host.docker.internal:3011")
	t.Setenv("UPDATE_AGENT_TOKEN", "local-token")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UpdateAgentURL != "http://host.docker.internal:3011" || cfg.UpdateAgentToken != "local-token" {
		t.Fatalf("updater config = %+v", cfg)
	}
}

func TestLoadPercentFloor(t *testing.T) {
	t.Setenv("CLI2API_PERCENT_FLOOR", "15")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PercentFloor != 15 {
		t.Fatalf("percent floor = %v, want 15", cfg.PercentFloor)
	}
}

func TestLoadRejectsNegativePercentFloor(t *testing.T) {
	t.Setenv("CLI2API_PERCENT_FLOOR", "-1")
	if _, err := Load(); err == nil {
		t.Fatal("negative percent floor must fail closed")
	}
}

func TestLoadRetryAccountBudget(t *testing.T) {
	t.Setenv("QODER_MAX_RETRY_ACCOUNTS", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxRetryAccounts != 4 {
		t.Fatalf("default retry budget = %d, want 4", cfg.MaxRetryAccounts)
	}
	t.Setenv("QODER_MAX_RETRY_ACCOUNTS", "999")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxRetryAccounts != 256 {
		t.Fatalf("max retry accounts = %d", cfg.MaxRetryAccounts)
	}
	t.Setenv("QODER_MAX_RETRY_ACCOUNTS", "0")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxRetryAccounts != 0 {
		t.Fatalf("exhaustive retry budget = %d, want 0", cfg.MaxRetryAccounts)
	}
}

func TestLoadIdleSelfTestDefaultsAndOverrides(t *testing.T) {
	for _, key := range []string{
		"CLI2API_IDLE_SELF_TEST",
		"CLI2API_IDLE_SELF_TEST_IDLE_AFTER",
		"CLI2API_IDLE_SELF_TEST_INTERVAL",
		"CLI2API_IDLE_SELF_TEST_DAILY_MAX",
		"CLI2API_IDLE_SELF_TEST_ALLOW_PAID",
	} {
		t.Setenv(key, "")
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.IdleSelfTestEnabled || cfg.IdleSelfTestIdleAfter != 30*time.Minute || cfg.IdleSelfTestInterval != time.Hour || cfg.IdleSelfTestDailyMax != 24 || cfg.IdleSelfTestAllowPaid {
		t.Fatalf("idle self-test defaults = %+v", cfg)
	}
	t.Setenv("CLI2API_IDLE_SELF_TEST", "0")
	t.Setenv("CLI2API_IDLE_SELF_TEST_IDLE_AFTER", "5m")
	t.Setenv("CLI2API_IDLE_SELF_TEST_INTERVAL", "2h")
	t.Setenv("CLI2API_IDLE_SELF_TEST_DAILY_MAX", "3")
	t.Setenv("CLI2API_IDLE_SELF_TEST_ALLOW_PAID", "yes")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IdleSelfTestEnabled || cfg.IdleSelfTestIdleAfter != 5*time.Minute || cfg.IdleSelfTestInterval != 2*time.Hour || cfg.IdleSelfTestDailyMax != 3 || !cfg.IdleSelfTestAllowPaid {
		t.Fatalf("idle self-test overrides = %+v", cfg)
	}
	t.Setenv("CLI2API_IDLE_SELF_TEST", "maybe")
	if _, err := Load(); err == nil {
		t.Fatal("invalid boolean must fail closed")
	}
	t.Setenv("CLI2API_IDLE_SELF_TEST", "1")
	t.Setenv("CLI2API_IDLE_SELF_TEST_DAILY_MAX", "-1")
	if _, err := Load(); err == nil {
		t.Fatal("negative daily max must fail closed")
	}
}
