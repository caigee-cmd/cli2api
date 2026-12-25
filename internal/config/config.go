package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	corepolicy "github.com/caigee-cmd/cli2api/internal/core/policy"
)

// DefaultCatalogRefreshInterval is the documented default for the background
// model-catalog reload. Operators can change it with
// CLI2API_CATALOG_REFRESH_INTERVAL (a Go duration such as 30s or 15m, or plain
// minutes); 0 disables the loop and leaves only manual/console refreshes.
const DefaultCatalogRefreshInterval = 10 * time.Minute

// Idle self-test defaults are intentionally conservative: only after 30
// minutes without inference traffic, at most once per hour, and at most 24
// tiny probes per UTC day. Confirmed free models are used unless the operator
// explicitly opts into paid fallback.
const (
	DefaultIdleSelfTestIdleAfter = 30 * time.Minute
	DefaultIdleSelfTestInterval  = time.Hour
	DefaultIdleSelfTestDailyMax  = 24
)

// Default request-body and shutdown limits. The 64 MiB body cap matches the
// historical gateway constant; the 5 minute shutdown drain covers long SSE
// generations that the former 10 second timeout cut off.
const (
	DefaultMaxRequestBodyBytes int64 = corepolicy.GatewayMaxBodyBytes
	// DefaultBodyReadTimeout bounds reading the request headers/body without
	// imposing a total timeout on long SSE responses.
	DefaultBodyReadTimeout = 90 * time.Second
	DefaultShutdownTimeout = 5 * time.Minute
	// DefaultReadyDrainDelay sits above the Compose healthcheck interval so
	// probes observe /ready=503 before the listener stops accepting.
	DefaultReadyDrainDelay = 12 * time.Second
)

// Default admission limits protect the process and personal upstream accounts
// from unbounded concurrent work. An explicitly configured zero disables the
// corresponding layer.
const (
	DefaultAdmissionGlobalMaxInFlight   = 128
	DefaultAdmissionAPIKeyMaxInFlight   = 16
	DefaultAdmissionProviderMaxInFlight = 32
	DefaultAdmissionMemoryBudgetBytes   = int64(268435456) // 256 MiB
	DefaultAdmissionRetryAfter          = time.Second
)

type Config struct {
	Host                   string
	Port                   int
	ProxyAPIKey            string
	ProxyURL               string
	MaxRetryAccounts       int
	QoderHome              string
	DataDir                string
	RuntimeDir             string
	WorkerBasePort         int
	NodeBinary             string
	WorkerDaemonPath       string
	QoderCLIPath           string
	QoderCNCLIPath         string
	PlainTemplatePath      string
	UpdateSocketPath       string
	UpdateAgentURL         string
	UpdateAgentToken       string
	UpdateGitHubToken      string
	CatalogRefreshInterval time.Duration
	// IdleSelfTest* controls the low-cost synthetic probe loop used to exercise
	// routing/protocol paths when the gateway has no real inference traffic.
	IdleSelfTestEnabled   bool
	IdleSelfTestIdleAfter time.Duration
	IdleSelfTestInterval  time.Duration
	IdleSelfTestDailyMax  int
	IdleSelfTestAllowPaid bool
	MaxRequestBodyBytes   int64
	MaxInflatedBodyBytes  int64
	// BodyReadTimeout is applied to http.Server.ReadTimeout. It covers only
	// request ingress, never the lifetime of a streaming response.
	BodyReadTimeout time.Duration
	ShutdownTimeout time.Duration
	// ReadyDrainDelay is how long to wait after flipping /ready to 503 before
	// http.Server.Shutdown. Zero disables the wait (tests / emergency stop).
	ReadyDrainDelay time.Duration
	// CreditFloor is the global default credit floor. Zero disables the gate;
	// per-account credit_floor overrides it when set.
	CreditFloor float64
	// PercentFloor is the global default floor for percent-denominated quota
	// snapshots (remaining percent). Zero disables the percent gate; a
	// per-account percent_floor overrides it when set.
	PercentFloor float64
	// External master-key keyring. Load only records these settings so it stays
	// usable without host secret mounts; app.Open validates and loads them.
	MasterKeyFile          string
	MasterKeyID            string
	MasterKeyRotationFiles string
	// Admission limits are process-wide, per-API-key, and per-provider caps.
	// Zero disables a layer; negative values make Load fail closed.
	AdmissionGlobalMaxInFlight   int
	AdmissionAPIKeyMaxInFlight   int
	AdmissionProviderMaxInFlight int
	AdmissionMemoryBudgetBytes   int64
	AdmissionRetryAfter          time.Duration
}

func Load() (Config, error) {
	creditFloor, err := parseFloorEnv("CLI2API_CREDIT_FLOOR", os.Getenv("CLI2API_CREDIT_FLOOR"))
	if err != nil {
		return Config{}, err
	}
	percentFloor, err := parseFloorEnv("CLI2API_PERCENT_FLOOR", os.Getenv("CLI2API_PERCENT_FLOOR"))
	if err != nil {
		return Config{}, err
	}
	masterKeyFile := strings.TrimSpace(os.Getenv("CLI2API_MASTER_KEY_FILE"))
	masterKeyID := strings.TrimSpace(os.Getenv("CLI2API_MASTER_KEY_ID"))
	masterKeyRotationFiles := strings.TrimSpace(os.Getenv("CLI2API_MASTER_KEY_ROTATION_FILES"))
	admissionGlobalMaxInFlight, err := parseNonNegativeIntEnv("CLI2API_ADMISSION_GLOBAL_MAX_INFLIGHT", os.Getenv("CLI2API_ADMISSION_GLOBAL_MAX_INFLIGHT"), DefaultAdmissionGlobalMaxInFlight)
	if err != nil {
		return Config{}, err
	}
	admissionAPIKeyMaxInFlight, err := parseNonNegativeIntEnv("CLI2API_ADMISSION_API_KEY_MAX_INFLIGHT", os.Getenv("CLI2API_ADMISSION_API_KEY_MAX_INFLIGHT"), DefaultAdmissionAPIKeyMaxInFlight)
	if err != nil {
		return Config{}, err
	}
	admissionProviderMaxInFlight, err := parseNonNegativeIntEnv("CLI2API_ADMISSION_PROVIDER_MAX_INFLIGHT", os.Getenv("CLI2API_ADMISSION_PROVIDER_MAX_INFLIGHT"), DefaultAdmissionProviderMaxInFlight)
	if err != nil {
		return Config{}, err
	}
	admissionMemoryBudgetBytes, err := parseNonNegativeInt64Env("CLI2API_ADMISSION_MEMORY_BUDGET_BYTES", os.Getenv("CLI2API_ADMISSION_MEMORY_BUDGET_BYTES"), DefaultAdmissionMemoryBudgetBytes)
	if err != nil {
		return Config{}, err
	}
	admissionRetryAfter, err := parseDurationEnv("CLI2API_ADMISSION_RETRY_AFTER", os.Getenv("CLI2API_ADMISSION_RETRY_AFTER"), DefaultAdmissionRetryAfter)
	if err != nil {
		return Config{}, err
	}
	idleSelfTestEnabled, err := parseBoolEnv("CLI2API_IDLE_SELF_TEST", os.Getenv("CLI2API_IDLE_SELF_TEST"), true)
	if err != nil {
		return Config{}, err
	}
	idleSelfTestIdleAfter, err := parseDurationEnv("CLI2API_IDLE_SELF_TEST_IDLE_AFTER", os.Getenv("CLI2API_IDLE_SELF_TEST_IDLE_AFTER"), DefaultIdleSelfTestIdleAfter)
	if err != nil {
		return Config{}, err
	}
	idleSelfTestInterval, err := parseDurationEnv("CLI2API_IDLE_SELF_TEST_INTERVAL", os.Getenv("CLI2API_IDLE_SELF_TEST_INTERVAL"), DefaultIdleSelfTestInterval)
	if err != nil {
		return Config{}, err
	}
	idleSelfTestDailyMax, err := parseNonNegativeIntEnv("CLI2API_IDLE_SELF_TEST_DAILY_MAX", os.Getenv("CLI2API_IDLE_SELF_TEST_DAILY_MAX"), DefaultIdleSelfTestDailyMax)
	if err != nil {
		return Config{}, err
	}
	idleSelfTestAllowPaid, err := parseBoolEnv("CLI2API_IDLE_SELF_TEST_ALLOW_PAID", os.Getenv("CLI2API_IDLE_SELF_TEST_ALLOW_PAID"), false)
	if err != nil {
		return Config{}, err
	}
	maxBody, err := parsePositiveInt64Env("CLI2API_MAX_BODY_BYTES", os.Getenv("CLI2API_MAX_BODY_BYTES"), DefaultMaxRequestBodyBytes)
	if err != nil {
		return Config{}, err
	}
	maxInflated, err := parsePositiveInt64Env("CLI2API_MAX_DECOMPRESSED_BODY_BYTES", os.Getenv("CLI2API_MAX_DECOMPRESSED_BODY_BYTES"), maxBody)
	if err != nil {
		return Config{}, err
	}
	bodyReadTimeout, err := parseDurationEnv("CLI2API_BODY_READ_TIMEOUT", os.Getenv("CLI2API_BODY_READ_TIMEOUT"), DefaultBodyReadTimeout)
	if err != nil {
		return Config{}, err
	}
	shutdownTimeout, err := parseDurationEnv("CLI2API_SHUTDOWN_TIMEOUT", os.Getenv("CLI2API_SHUTDOWN_TIMEOUT"), DefaultShutdownTimeout)
	if err != nil {
		return Config{}, err
	}
	readyDrainDelay, err := parseOptionalDurationEnv("CLI2API_READY_DRAIN_DELAY", os.Getenv("CLI2API_READY_DRAIN_DELAY"), DefaultReadyDrainDelay)
	if err != nil {
		return Config{}, err
	}
	port := 3010
	if v := strings.TrimSpace(os.Getenv("PORT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			port = n
		}
	}
	home := strings.TrimSpace(os.Getenv("QODER_HOME"))
	if home == "" {
		home = "/root/.qoder"
	}
	host := strings.TrimSpace(os.Getenv("HOST"))
	if host == "" {
		host = "127.0.0.1"
	}
	workerBasePort := 32100
	if v := strings.TrimSpace(os.Getenv("QODER_WORKER_BASE_PORT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			workerBasePort = n
		}
	}
	// Zero means exhaustive failover: every account eligible for the model is
	// tried before the request fails. A positive value is an explicit cap.
	maxRetryAccounts := 0
	if v := strings.TrimSpace(os.Getenv("QODER_MAX_RETRY_ACCOUNTS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			maxRetryAccounts = n
		}
	}
	if maxRetryAccounts > 256 {
		maxRetryAccounts = 256
	}
	dataDir := strings.TrimSpace(os.Getenv("QODER_DATA_DIR"))
	if dataDir == "" {
		if userHome, err := os.UserHomeDir(); err == nil {
			dataDir = userHome + "/.qoder-api-proxy"
		} else {
			dataDir = "data"
		}
	}
	runtimeDir := strings.TrimSpace(os.Getenv("QODER_RUNTIME_DIR"))
	if runtimeDir == "" {
		runtimeDir = "/tmp/cli2api-runtime"
	}
	return Config{
		Host:                         host,
		Port:                         port,
		ProxyAPIKey:                  "",
		ProxyURL:                     strings.TrimSpace(os.Getenv("QODER_PROXY_URL")),
		MaxRetryAccounts:             maxRetryAccounts,
		QoderHome:                    home,
		DataDir:                      dataDir,
		RuntimeDir:                   runtimeDir,
		WorkerBasePort:               workerBasePort,
		NodeBinary:                   firstNonEmpty(os.Getenv("QODER_NODE_BINARY"), "node"),
		WorkerDaemonPath:             firstNonEmpty(os.Getenv("QODER_WORKER_DAEMON"), "worker/src/daemon.mjs"),
		QoderCLIPath:                 firstNonEmpty(os.Getenv("QODERCLI_JS"), "/opt/qodercli.js"),
		QoderCNCLIPath:               firstNonEmpty(os.Getenv("QODERCNCLI_JS"), "/opt/qoderclicn.js"),
		PlainTemplatePath:            firstNonEmpty(os.Getenv("PLAIN_TEMPLATE_PATH"), "worker/last-plain.sample.json"),
		UpdateSocketPath:             firstNonEmpty(os.Getenv("UPDATE_SOCKET_PATH"), "/run/cli2api-updater/updater.sock"),
		UpdateAgentURL:               strings.TrimSpace(os.Getenv("UPDATE_AGENT_URL")),
		UpdateAgentToken:             strings.TrimSpace(os.Getenv("UPDATE_AGENT_TOKEN")),
		UpdateGitHubToken:            strings.TrimSpace(os.Getenv("UPDATE_GITHUB_TOKEN")),
		CatalogRefreshInterval:       catalogRefreshInterval(os.Getenv("CLI2API_CATALOG_REFRESH_INTERVAL")),
		IdleSelfTestEnabled:          idleSelfTestEnabled,
		IdleSelfTestIdleAfter:        idleSelfTestIdleAfter,
		IdleSelfTestInterval:         idleSelfTestInterval,
		IdleSelfTestDailyMax:         idleSelfTestDailyMax,
		IdleSelfTestAllowPaid:        idleSelfTestAllowPaid,
		MaxRequestBodyBytes:          maxBody,
		MaxInflatedBodyBytes:         maxInflated,
		BodyReadTimeout:              bodyReadTimeout,
		ShutdownTimeout:              shutdownTimeout,
		ReadyDrainDelay:              readyDrainDelay,
		CreditFloor:                  creditFloor,
		PercentFloor:                 percentFloor,
		MasterKeyFile:                masterKeyFile,
		MasterKeyID:                  masterKeyID,
		MasterKeyRotationFiles:       masterKeyRotationFiles,
		AdmissionGlobalMaxInFlight:   admissionGlobalMaxInFlight,
		AdmissionAPIKeyMaxInFlight:   admissionAPIKeyMaxInFlight,
		AdmissionProviderMaxInFlight: admissionProviderMaxInFlight,
		AdmissionMemoryBudgetBytes:   admissionMemoryBudgetBytes,
		AdmissionRetryAfter:          admissionRetryAfter,
	}, nil
}

// parsePositiveInt64Env parses a positive byte limit. Unset keeps the fallback;
// malformed or non-positive values fail closed so a typo cannot disable the
// cap or silently keep a stale default.
func parsePositiveInt64Env(name, raw string, fallback int64) (int64, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer number of bytes, got %q", name, value)
	}
	return n, nil
}

// parseDurationEnv accepts a Go duration ("5m", "90s") or a bare number of
// seconds. Unset keeps the fallback; malformed or non-positive values fail
// closed.
func parseDurationEnv(name, raw string, fallback time.Duration) (time.Duration, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return fallback, nil
	}
	if d, err := time.ParseDuration(value); err == nil {
		if d <= 0 {
			return 0, fmt.Errorf("%s must be positive, got %q", name, value)
		}
		return d, nil
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds <= 0 {
			return 0, fmt.Errorf("%s must be positive, got %q", name, value)
		}
		return time.Duration(seconds) * time.Second, nil
	}
	return 0, fmt.Errorf("%s must be a duration such as 5m or a number of seconds, got %q", name, value)
}

// parseOptionalDurationEnv is like parseDurationEnv but accepts 0 to disable
// the wait (ready-drain delay). Unset keeps the fallback.
func parseOptionalDurationEnv(name, raw string, fallback time.Duration) (time.Duration, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return fallback, nil
	}
	if d, err := time.ParseDuration(value); err == nil {
		if d < 0 {
			return 0, fmt.Errorf("%s must be >= 0, got %q", name, value)
		}
		return d, nil
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds < 0 {
			return 0, fmt.Errorf("%s must be >= 0, got %q", name, value)
		}
		return time.Duration(seconds) * time.Second, nil
	}
	return 0, fmt.Errorf("%s must be a duration such as 12s or a number of seconds, got %q", name, value)
}

func parseBoolEnv(name, raw string, fallback bool) (bool, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "" {
		return fallback, nil
	}
	switch value {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("%s must be a boolean such as true or false, got %q", name, raw)
	}
}

func parseNonNegativeIntEnv(name, raw string, fallback int) (int, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer, got %q", name, raw)
	}
	return n, nil
}

// parseNonNegativeInt64Env parses byte sizes where an explicit zero disables a
// cap. Unset keeps the fallback; malformed or negative values fail closed.
func parseNonNegativeInt64Env(name, raw string, fallback int64) (int64, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer, got %q", name, value)
	}
	return n, nil
}

// parseFloorEnv parses a unit-specific floor environment variable. Unset means
// 0 (disabled). Negative or non-numeric values fail closed so a typo cannot
// silently turn the gate off or admit a wrong threshold.
func parseFloorEnv(name, raw string) (float64, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, nil
	}
	floor, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be a number, got %q", name, value)
	}
	if floor < 0 {
		return 0, fmt.Errorf("%s must be >= 0, got %v", name, floor)
	}
	return floor, nil
}

// catalogRefreshInterval parses CLI2API_CATALOG_REFRESH_INTERVAL: a Go duration
// ("90s", "15m") or a bare number of minutes ("10"). Unset keeps the default,
// a negative or zero value disables the background loop, and garbage falls back
// to the default with a log line rather than failing the boot.
func catalogRefreshInterval(raw string) time.Duration {
	value := strings.TrimSpace(raw)
	if value == "" {
		return DefaultCatalogRefreshInterval
	}
	if d, err := time.ParseDuration(value); err == nil {
		if d < 0 {
			return 0
		}
		return d
	}
	if minutes, err := strconv.Atoi(value); err == nil {
		if minutes < 0 {
			return 0
		}
		return time.Duration(minutes) * time.Minute
	}
	return DefaultCatalogRefreshInterval
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
