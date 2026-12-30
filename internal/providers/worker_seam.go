package providers

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"
)

// ErrAccountNotRunning reports that an account has no live child-process
// worker to talk to (disabled, stopped, or not yet spawned).
var ErrAccountNotRunning = errors.New("account worker is not running")

// ErrCredentialNotFound reports that no stored native credential exists for an
// account yet. Callers that materialize a worker HOME treat it as "skip".
var ErrCredentialNotFound = errors.New("native credential not found")

// AdminSpec describes how a logical account action maps onto the legacy worker
// admin HTTP surface. Paths are protocol facts owned by the provider.
type AdminSpec struct {
	Path               string
	WaitForAuthManager bool
	SyncAuth           string
}

// WorkerHealth is the provider-neutral /health payload of a child-process
// worker.
type WorkerHealth struct {
	OK             bool   `json:"ok"`
	Ready          bool   `json:"ready"`
	Hot            bool   `json:"hot"`
	UID            string `json:"uid"`
	InFlight       int    `json:"inFlight"`
	LastError      string `json:"lastError"`
	HasAuthManager bool   `json:"hasAuthManager"`
}

// WorkerPaths is the resolved child-process runtime layout (CLI bundle, site,
// config directory and the environment variable that points at it).
type WorkerPaths struct {
	CLIPath   string
	Site      string
	ConfigDir string
	ConfigEnv string
}

// WorkerStartConfig carries the process-spawn configuration a WorkerRuntime
// needs to build a starter. Runtime maps its ManagerConfig onto this struct.
type WorkerStartConfig struct {
	NodeBinary    string
	DaemonPath    string
	CLIPath       string
	CNCLIPath     string
	TemplatePath  string
	ProxyAPIKey   string
	ProxyURL      string
	MaxLogWriters io.Writer
}

// WorkerAccount is the account projection a child-process worker spawn needs:
// identity, region (selects CLI/config dir), proxy override and concurrency.
type WorkerAccount struct {
	ID          string
	Region      string
	ProxyURL    string
	MaxInFlight int
}

// WorkerProcess is one spawned child-process worker.
type WorkerProcess interface {
	URL() string
	Done() <-chan error
	Stop() error
	PID() int
}

// WorkerStarter spawns and reconfigures child-process workers for one
// provider runtime.
type WorkerStarter interface {
	Start(ctx context.Context, account WorkerAccount, home string, port int) (WorkerProcess, error)
	SetProxyURL(value string)
	SetProxyAPIKey(value string)
}

// NativeCredential is the stored credential blob of a legacy native account.
type NativeCredential struct {
	UserBlob  []byte
	MachineID string
}

// NativeCredentialStore is the narrow store surface MaterializeHome and
// SyncCredential need. Runtime adapts its AccountStore onto it.
type NativeCredentialStore interface {
	LoadNativeCredential(ctx context.Context, accountID string) (NativeCredential, error)
	SaveNativeCredential(ctx context.Context, accountID, authType string, credential NativeCredential) error
}

// WorkerQuota is the provider-neutral quota snapshot produced by a legacy
// worker's /admin/quota endpoint. Runtime maps it onto accounts.QuotaSnapshot.
type WorkerQuota struct {
	Used       float64
	Total      float64
	Remaining  float64
	Percentage float64
	Unit       string
	Exceeded   bool
	FetchedAt  string

	HasAddOn       bool
	AddOnUsed      float64
	AddOnTotal     float64
	AddOnRemaining float64
	AddOnUnit      string
	AddOnAvailable *bool

	HasResourcePackage       bool
	ResourcePackageUsed      float64
	ResourcePackageTotal     float64
	ResourcePackageRemaining float64
	ResourcePackageUnit      string
	ResourcePackageAvailable *bool
}

// WorkerRuntime is the adapter seam for providers that still run a legacy
// per-account child-process worker (Qoder native-v1 accounts). Runtime looks it
// up through Adapter.Worker and falls back to DefaultWorkerRuntime; it never
// imports a concrete provider package.
type WorkerRuntime interface {
	// AdminAction resolves a logical account action to its worker admin spec.
	AdminAction(action string) (AdminSpec, bool)
	// WaitForAuthManager blocks until the worker reports its auth manager is
	// ready, returning the canonical worker URL.
	WaitForAuthManager(ctx context.Context, lookup func() (string, bool), proxyAPIKey string, timeout, interval time.Duration) (string, error)
	// LoginCompleteAuthType maps a successful admin response to the auth type
	// that should be synced into the credential store ("" means no sync).
	LoginCompleteAuthType(syncAuth string, responseBody []byte) string
	// WorkerAdmin forwards one admin HTTP request to the worker.
	WorkerAdmin(ctx context.Context, workerURL, accountID, proxyAPIKey, method, path, contentType string, body []byte) (status int, header http.Header, responseBody []byte, err error)
	// WorkerHealth reads /health with a short probe timeout.
	WorkerHealth(ctx context.Context, workerURL, proxyAPIKey string) (WorkerHealth, int, error)
	// WorkerModels reads /admin/models and normalizes entries into ModelInfo.
	WorkerModels(ctx context.Context, workerURL, proxyAPIKey string) (models []ModelInfo, status int, rawBody string, err error)
	// WorkerQuota reads /admin/quota (refresh when force is true).
	WorkerQuota(ctx context.Context, workerURL, proxyAPIKey string, force bool) (*WorkerQuota, error)
	// MaterializeHome writes the stored native credential into the worker HOME
	// before spawn. Missing credentials are not an error.
	MaterializeHome(ctx context.Context, store NativeCredentialStore, accountID, region, home string) error
	// SyncCredential reads the credential files back out of the worker HOME and
	// saves them under authType.
	SyncCredential(ctx context.Context, store NativeCredentialStore, accountID, region, home, authType string) error
	// NewWorkerStarter builds a starter from cfg.
	NewWorkerStarter(cfg WorkerStartConfig) WorkerStarter
	// StarterEnv builds the child-process environment.
	StarterEnv(cfg WorkerStartConfig, account WorkerAccount, home string, port int) ([]string, error)
	// RuntimePaths resolves CLI/site/config paths for a region.
	RuntimePaths(cfg WorkerStartConfig, region, home string) (WorkerPaths, error)
	// InProcessCredentialFormat returns the stored credential format that makes
	// an account run in-process instead of spawning a worker ("" means none).
	InProcessCredentialFormat() string
}

var (
	defaultWorkerMu      sync.RWMutex
	defaultWorkerRuntime WorkerRuntime
)

// SetDefaultWorkerRuntime registers the fallback worker seam used when the
// provider registry has no Adapter.Worker for an account (bare registries in
// tests, or callers that resolve runtime before wiring providers). The Qoder
// provider package registers itself here from init.
func SetDefaultWorkerRuntime(runtime WorkerRuntime) {
	defaultWorkerMu.Lock()
	defaultWorkerRuntime = runtime
	defaultWorkerMu.Unlock()
}

// DefaultWorkerRuntime returns the fallback worker seam, or nil when none was
// registered.
func DefaultWorkerRuntime() WorkerRuntime {
	defaultWorkerMu.RLock()
	defer defaultWorkerMu.RUnlock()
	return defaultWorkerRuntime
}
