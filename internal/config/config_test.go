package config

import (
	"strings"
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
	if cfg.MaxRetryAccounts != 0 {
		t.Fatalf("default retry budget = %d, want 0 (exhaustive)", cfg.MaxRetryAccounts)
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

func clearAdmissionEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"CLI2API_MASTER_KEY_FILE",
		"CLI2API_MASTER_KEY_ID",
		"CLI2API_MASTER_KEY_ROTATION_FILES",
		"CLI2API_ADMISSION_GLOBAL_MAX_INFLIGHT",
		"CLI2API_ADMISSION_API_KEY_MAX_INFLIGHT",
		"CLI2API_ADMISSION_PROVIDER_MAX_INFLIGHT",
		"CLI2API_ADMISSION_MEMORY_BUDGET_BYTES",
		"CLI2API_ADMISSION_RETRY_AFTER",
	} {
		t.Setenv(key, "")
	}
}

func TestLoadMasterKeySettings(t *testing.T) {
	clearAdmissionEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MasterKeyFile != "" || cfg.MasterKeyID != "" || cfg.MasterKeyRotationFiles != "" {
		t.Fatalf("master key defaults = %+v", cfg)
	}
	t.Setenv("CLI2API_MASTER_KEY_FILE", " /run/secrets/cli2api-master ")
	t.Setenv("CLI2API_MASTER_KEY_ID", " 2026-12 ")
	t.Setenv("CLI2API_MASTER_KEY_ROTATION_FILES", " old=/run/secrets/old, /run/secrets/older ")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MasterKeyFile != "/run/secrets/cli2api-master" || cfg.MasterKeyID != "2026-12" || cfg.MasterKeyRotationFiles != "old=/run/secrets/old, /run/secrets/older" {
		t.Fatalf("master key config = %+v", cfg)
	}
}

func TestLoadAdmissionDefaultsAndExplicitZero(t *testing.T) {
	clearAdmissionEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdmissionGlobalMaxInFlight != DefaultAdmissionGlobalMaxInFlight ||
		cfg.AdmissionAPIKeyMaxInFlight != DefaultAdmissionAPIKeyMaxInFlight ||
		cfg.AdmissionProviderMaxInFlight != DefaultAdmissionProviderMaxInFlight ||
		cfg.AdmissionMemoryBudgetBytes != DefaultAdmissionMemoryBudgetBytes ||
		cfg.AdmissionRetryAfter != DefaultAdmissionRetryAfter {
		t.Fatalf("admission defaults = %+v", cfg)
	}
	t.Setenv("CLI2API_ADMISSION_GLOBAL_MAX_INFLIGHT", "0")
	t.Setenv("CLI2API_ADMISSION_API_KEY_MAX_INFLIGHT", "0")
	t.Setenv("CLI2API_ADMISSION_PROVIDER_MAX_INFLIGHT", "0")
	t.Setenv("CLI2API_ADMISSION_MEMORY_BUDGET_BYTES", "0")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdmissionGlobalMaxInFlight != 0 || cfg.AdmissionAPIKeyMaxInFlight != 0 || cfg.AdmissionProviderMaxInFlight != 0 || cfg.AdmissionMemoryBudgetBytes != 0 {
		t.Fatalf("explicit zero must disable layers: %+v", cfg)
	}
}

func TestLoadAdmissionOverrides(t *testing.T) {
	clearAdmissionEnv(t)
	t.Setenv("CLI2API_ADMISSION_GLOBAL_MAX_INFLIGHT", "64")
	t.Setenv("CLI2API_ADMISSION_API_KEY_MAX_INFLIGHT", "8")
	t.Setenv("CLI2API_ADMISSION_PROVIDER_MAX_INFLIGHT", "4")
	t.Setenv("CLI2API_ADMISSION_MEMORY_BUDGET_BYTES", "1048576")
	t.Setenv("CLI2API_ADMISSION_RETRY_AFTER", "2500ms")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdmissionGlobalMaxInFlight != 64 || cfg.AdmissionAPIKeyMaxInFlight != 8 || cfg.AdmissionProviderMaxInFlight != 4 || cfg.AdmissionMemoryBudgetBytes != 1048576 || cfg.AdmissionRetryAfter != 2500*time.Millisecond {
		t.Fatalf("admission overrides = %+v", cfg)
	}
	t.Setenv("CLI2API_ADMISSION_RETRY_AFTER", "3")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdmissionRetryAfter != 3*time.Second {
		t.Fatalf("bare-second retry after = %s", cfg.AdmissionRetryAfter)
	}
}

func TestLoadAdmissionRejectsInvalidValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  string
		val  string
	}{
		{"global negative", "CLI2API_ADMISSION_GLOBAL_MAX_INFLIGHT", "-1"},
		{"global garbage", "CLI2API_ADMISSION_GLOBAL_MAX_INFLIGHT", "many"},
		{"api key negative", "CLI2API_ADMISSION_API_KEY_MAX_INFLIGHT", "-1"},
		{"api key garbage", "CLI2API_ADMISSION_API_KEY_MAX_INFLIGHT", "1.5"},
		{"provider negative", "CLI2API_ADMISSION_PROVIDER_MAX_INFLIGHT", "-1"},
		{"provider garbage", "CLI2API_ADMISSION_PROVIDER_MAX_INFLIGHT", "x"},
		{"memory negative", "CLI2API_ADMISSION_MEMORY_BUDGET_BYTES", "-1"},
		{"memory garbage", "CLI2API_ADMISSION_MEMORY_BUDGET_BYTES", "1MiB"},
		{"retry after negative", "CLI2API_ADMISSION_RETRY_AFTER", "-1s"},
		{"retry after zero", "CLI2API_ADMISSION_RETRY_AFTER", "0"},
		{"retry after garbage", "CLI2API_ADMISSION_RETRY_AFTER", "soon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearAdmissionEnv(t)
			t.Setenv(tc.key, tc.val)
			if _, err := Load(); err == nil {
				t.Fatalf("%s=%q must fail closed", tc.key, tc.val)
			} else if !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("error %q must name %s", err, tc.key)
			}
		})
	}
}
