package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caigee-cmd/cli2api/internal/adapters"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/buildinfo"
	"github.com/caigee-cmd/cli2api/internal/config"
	appconsole "github.com/caigee-cmd/cli2api/internal/console"
	appsvc "github.com/caigee-cmd/cli2api/internal/control"
	"github.com/caigee-cmd/cli2api/internal/core/admission"
	coreregistry "github.com/caigee-cmd/cli2api/internal/core/registry"
	"github.com/caigee-cmd/cli2api/internal/executor"
	apigateway "github.com/caigee-cmd/cli2api/internal/gateway"
	applogs "github.com/caigee-cmd/cli2api/internal/logs"
	"github.com/caigee-cmd/cli2api/internal/providers"
	accountruntime "github.com/caigee-cmd/cli2api/internal/runtime"
	"github.com/caigee-cmd/cli2api/internal/secrets"
	httpserver "github.com/caigee-cmd/cli2api/internal/server"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
	appupdate "github.com/caigee-cmd/cli2api/internal/update"
	"github.com/caigee-cmd/cli2api/internal/versionfeed"
)

// App owns process resources and assembles gateway/console/server.
// It is not a service locator for individual modules.
type App struct {
	Cfg                    config.Config
	Auth                   auth.Verifier
	Executor               executor.ChatExecutor
	Pool                   *executor.Pool
	Manager                *accountruntime.Manager
	Control                *appsvc.Services
	Providers              *providers.Registry
	SpecRegistry           *coreregistry.Registry
	Recorder               *applogs.RequestRecorder
	Ring                   *applogs.Ring
	stopLogs               chan struct{}
	stopLogsOnce           sync.Once
	bgCancel               context.CancelFunc
	bgWG                   sync.WaitGroup
	initialRefreshWG       sync.WaitGroup
	SettingsMu             sync.Mutex
	CrossProviderModelPool atomic.Bool
	Admission              *admission.Controller
	Gateway                *apigateway.Handler
	responseStates         apigateway.ResponseStateStore
	Console                *appconsole.Handler
	Update                 *appupdate.Coordinator
	idleSelfTest           *idleSelfTest
	HTTP                   *httpserver.Server

	store *sqlstore.Store
}

// New opens the historical store-only assembly. It exists for tests and the
// internal/api compatibility facade; production startup must use Open so the
// external master key and fail-closed migrations are always enforced.
func New(cfg config.Config) *App {
	dataDir := resolveDataDir(cfg)
	cfg.DataDir = dataDir
	store, err := sqlstore.OpenStore(filepath.Join(dataDir, "qoder.db"))
	if err != nil {
		panic(err)
	}
	a, err := buildApp(cfg, store, nil)
	if err != nil {
		_ = store.Close()
		panic(err)
	}
	return a
}

// Open is the production constructor. It loads the operator-supplied master
// key ring, opens SQLite through the secure store (including the verified
// backup and legacy credential migration), injects the external API-key codec,
// and returns any initialization error instead of panicking. A missing or bad
// key, failed migration, or failed component startup fails closed.
func Open(cfg config.Config) (*App, error) {
	dataDir := resolveDataDir(cfg)
	cfg.DataDir = dataDir
	keyring, err := secrets.Load(cfg.MasterKeyFile, cfg.MasterKeyID, cfg.MasterKeyRotationFiles)
	if err != nil {
		return nil, fmt.Errorf("load external master key: %w", err)
	}
	store, err := sqlstore.OpenStoreWithSecrets(context.Background(), filepath.Join(dataDir, "qoder.db"), keyring, filepath.Join(dataDir, "backups"))
	if err != nil {
		return nil, fmt.Errorf("open secure sqlite store: %w", err)
	}
	a, err := buildApp(cfg, store, keyring)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	return a, nil
}

func resolveDataDir(cfg config.Config) string {
	dataDir := cfg.DataDir
	if dataDir == "" {
		dataDir = filepath.Join(cfg.QoderHome, ".proxy-data")
	}
	return dataDir
}

// storeAPIKeyCodec adapts the store's purpose-bound API-key envelope to the
// control-facing codec interface. It never falls back to the historical
// in-database key even when the store was opened without an external keyring.
type storeAPIKeyCodec struct{ store *sqlstore.Store }

func (c storeAPIKeyCodec) SealAPIKey(plaintext string) (string, error) {
	if c.store == nil {
		return "", fmt.Errorf("api key codec store unavailable")
	}
	return c.store.SealAPIKeySecret(plaintext)
}

func (c storeAPIKeyCodec) OpenAPIKey(ciphertext string) (string, error) {
	if c.store == nil {
		return "", fmt.Errorf("api key codec store unavailable")
	}
	return c.store.OpenAPIKeySecret(ciphertext)
}

func buildApp(cfg config.Config, store *sqlstore.Store, keyring *secrets.Keyring) (*App, error) {
	if store == nil {
		return nil, fmt.Errorf("sqlite store required")
	}
	var manager *accountruntime.Manager
	var recorder *applogs.RequestRecorder
	fail := func(err error) (*App, error) {
		if recorder != nil {
			recorder.Close()
		}
		if manager != nil {
			_ = manager.Close()
		}
		return nil, err
	}
	proxyAPIKey, initialized, err := EnsureProxyAPIKey(context.Background(), store, cfg.ProxyAPIKey)
	if err != nil {
		return fail(fmt.Errorf("initialize console api key: %w", err))
	}
	// Publish the console key where the operator can retrieve it without the
	// secret ever reaching the log. Printing the key in full is unsafe (logs
	// outlive the container); printing only a prefix is unusable, because the
	// environment cannot seed the key and the console's rotate endpoint itself
	// requires the key. The file sits beside the SQLite database that already
	// holds the same value, so it does not widen the trust boundary.
	publishConsoleKey(cfg.DataDir, proxyAPIKey, initialized)
	proxyURL, err := EnsureProxyURL(context.Background(), store, cfg.ProxyURL)
	if err != nil {
		return fail(fmt.Errorf("initialize proxy URL: %w", err))
	}
	crossProviderModelPool, err := EnsureCrossProviderModelPool(context.Background(), store)
	if err != nil {
		return fail(fmt.Errorf("initialize cross-provider model pool: %w", err))
	}
	routingStrategy, err := EnsureRoutingStrategy(context.Background(), store)
	if err != nil {
		return fail(fmt.Errorf("initialize routing strategy: %w", err))
	}
	if _, err := appsvc.MigrateAggregationStrategies(context.Background(), store); err != nil {
		return fail(fmt.Errorf("migrate aggregation strategies: %w", err))
	}
	aggregationStrategyOverride, err := EnsureAggregationStrategyOverride(context.Background(), store)
	if err != nil {
		return fail(fmt.Errorf("initialize aggregation strategy override: %w", err))
	}
	if _, err := EnsureWorkBuddyCheckinTime(context.Background(), store); err != nil {
		return fail(fmt.Errorf("initialize WorkBuddy check-in time: %w", err))
	}
	if _, err := EnsureCheckinDisabledAccounts(context.Background(), store); err != nil {
		return fail(fmt.Errorf("initialize disabled check-in accounts: %w", err))
	}
	reliabilitySettings, err := EnsureReliabilitySettings(context.Background(), store)
	if err != nil {
		return fail(fmt.Errorf("initialize reliability settings: %w", err))
	}
	cfg.ProxyAPIKey = proxyAPIKey
	runtimeDir := cfg.RuntimeDir
	if runtimeDir == "" {
		runtimeDir = filepath.Join("/tmp", "cli2api-runtime")
	}
	ring := applogs.NewRing(2000)
	// One redaction pass in front of both sinks. The ring already redacted what
	// the console shows, but the stderr copy (the container log) was written
	// verbatim, so a credential that reached a log statement stayed readable
	// there.
	sinks := io.MultiWriter(os.Stderr, ring)
	log.SetOutput(applogs.RedactingWriter(sinks))
	// Single-process SQLite deployment: any request row still open at startup
	// belongs to a previous process that was replaced or crashed. Reconcile it
	// before serving so stale started/streaming rows do not linger forever.
	reconcileCtx, cancelReconcile := context.WithTimeout(context.Background(), 5*time.Second)
	reconciled, reconcileErr := store.ReconcileOpenRequestLogs(reconcileCtx, time.Now().UTC())
	cancelReconcile()
	if reconcileErr != nil {
		log.Printf("reconcile open request logs: %v", reconcileErr)
	} else if reconciled > 0 {
		log.Printf("reconciled %d abandoned request log(s) from previous process", reconciled)
	}
	manager = accountruntime.NewManager(accountruntime.ManagerConfig{
		DataDir: runtimeDir, BasePort: cfg.WorkerBasePort, NodeBinary: cfg.NodeBinary,
		DaemonPath: cfg.WorkerDaemonPath, QoderCLIPath: cfg.QoderCLIPath, QoderCNCLIPath: cfg.QoderCNCLIPath,
		TemplatePath: cfg.PlainTemplatePath, ProxyAPIKey: proxyAPIKey, ProxyURL: proxyURL,
		MaxLogWriters: applogs.RedactingWriter(io.MultiWriter(os.Stderr, ring)),
	}, store, nil)
	// Existing provider-region groups migrate to provider policies before the
	// runtime starts, so workers see the same unified values on first boot.
	providerSettings := appsvc.NewProviderSettings(manager)
	if err := providerSettings.SeedMissing(context.Background()); err != nil {
		log.Printf("[provider-settings] seed existing groups: %v", err)
	}
	if err := providerSettings.ReconcileAccountProxyOverrides(context.Background()); err != nil {
		log.Printf("[provider-settings] reconcile account proxies: %v", err)
	}
	if err := manager.Start(context.Background()); err != nil {
		return fail(fmt.Errorf("start account manager: %w", err))
	}
	pool := manager.Pool()
	pool.SetRoutingStrategy(routingStrategy)
	pool.SetAggregationStrategyOverride(aggregationStrategyOverride)
	pool.SetDefaultCreditFloor(cfg.CreditFloor)
	pool.SetDefaultPercentFloor(cfg.PercentFloor)
	// Load Spec+Hooks builtins first so adapter init installs engine prepare
	// seams before any chat request. CLI2API_ENGINE is a ModeV2 no-op.
	specReg := coreregistry.New()
	if err := adapters.LoadBuiltins(specReg); err != nil {
		return fail(fmt.Errorf("load provider builtins: %w", err))
	}
	regionOf := func(ctx context.Context, accountID string) (string, error) {
		account, err := store.Get(ctx, accountID)
		if err != nil {
			return "", err
		}
		return account.ProviderRegion, nil
	}
	built := adapters.RegisterProviders(store, adapters.QoderWire{
		Locate:   manager.AccountURL,
		ProxyKey: manager.ProxyAPIKey,
		RegionOf: regionOf,
		PATStore: store,
		Direct:   adapters.NewQoderDirect(store, regionOf),
	})
	providerReg := built.Registry
	manager.SetProviders(providerReg)
	manager.SetWorkBuddy(built.WorkBuddy)
	recorder = applogs.NewRequestRecorder(store)
	stopLogs := make(chan struct{})
	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer func() {
		// Until ownership of bgCancel is transferred to the returned App (at
		// the end of buildApp), any failure path must cancel the background
		// context instead of leaking it.
		if bgCancel != nil {
			bgCancel()
		}
	}()
	checker := appupdate.NewChecker(buildinfo.Version, appupdate.NewGitHubReleaseSource("caigee-cmd/cli2api", cfg.UpdateGitHubToken), buildinfo.Commit, buildinfo.BuildTime)
	var agent appupdate.Agent = appupdate.NewUnixAgentClient(cfg.UpdateSocketPath)
	if strings.TrimSpace(cfg.UpdateAgentURL) != "" {
		agent = appupdate.NewHTTPAgentClient(cfg.UpdateAgentURL, cfg.UpdateAgentToken)
	}
	// Account capacity remains owned by the executor Pool, but admission owns
	// the attempt-time provider+account lease through this callback adapter.
	// Executor detects the adapter and avoids a second Pool.Acquire.
	accountAdmission := admission.NewAccountCallbacks(pool.Acquire, pool.Release)
	admissionController, err := admission.New(admission.Config{
		GlobalMaxInFlight:   cfg.AdmissionGlobalMaxInFlight,
		APIKeyMaxInFlight:   cfg.AdmissionAPIKeyMaxInFlight,
		ProviderMaxInFlight: cfg.AdmissionProviderMaxInFlight,
		MemoryBudgetBytes:   cfg.AdmissionMemoryBudgetBytes,
		RetryAfter:          cfg.AdmissionRetryAfter,
	}, accountAdmission)
	if err != nil {
		return fail(fmt.Errorf("initialize admission controller: %w", err))
	}
	chatExecutor := executor.NewChatExecutor(pool, proxyAPIKey)
	chatExecutor.MaxAttempts = cfg.MaxRetryAccounts
	chatExecutor.Admission = admissionController
	chatExecutor.Providers = providerReg
	chatExecutor.OnAttempt = recorder.Attempt
	chatExecutor.OnInFlightAcquire = recorder.BindAccount
	chatExecutor.OnInFlightRelease = recorder.UnbindAccount
	chatExecutor.CatalogRefresher = func(ctx context.Context, accountIDs []string) {
		_ = manager.RefreshAccountCatalogs(ctx, accountIDs)
	}
	// Soft-open + retry + wall-clock from persisted reliability settings
	// (defaults to PersonalReliabilitySettings on first boot).
	// The pointer is shared with the value copies the gateway and console hold.
	chatExecutor.Reliability = &executor.ReliabilityState{}
	chatExecutor.ApplyReliabilitySettings(reliabilitySettings)
	var responseStates apigateway.ResponseStateStore
	if keyring != nil {
		responseStates = gatewayResponseStateStore{store: store}
	}
	a := &App{
		Cfg:            cfg,
		responseStates: responseStates,
		Auth:           auth.NewVerifier(proxyAPIKey, store),
		Executor:       chatExecutor,
		Pool:           pool,
		Manager:        manager,
		Control:        buildControl(manager, store, keyring),
		Providers:      providerReg,
		SpecRegistry:   specReg,
		Recorder:       recorder,
		Ring:           ring,
		stopLogs:       stopLogs,
		bgCancel:       bgCancel,
		store:          store,
	}
	a.CrossProviderModelPool.Store(crossProviderModelPool)
	a.Control.Catalog = appsvc.NewCatalog(a.accountCatalogSnapshot, a.refreshCatalogL0, a.Pool.CatalogGeneration)
	a.Control.Catalog.Interval = cfg.CatalogRefreshInterval
	a.Control.Catalog.Health = appsvc.NewCatalogHealth()
	a.Manager.SetCatalogHealth(a.Control.Catalog.Health)
	a.idleSelfTest = newIdleSelfTest(cfg, pool, chatExecutor)
	versionfeed.SetPromoteHook(func(channel, _ string) {
		a.Manager.ExpireCatalogsForChannels(channel)
	})
	// Background loops share one lifecycle: Close closes stopLogs, cancels
	// bgCtx and waits for them before Manager/store teardown so no goroutine
	// still touches SQLite while the store closes.
	a.initialRefreshWG.Add(1)
	a.goBackground(func() {
		defer a.initialRefreshWG.Done()
		// Startup refresh is best-effort; per-account failures are recorded
		// inside RefreshAll and surfaced through account health.
		_ = manager.RefreshAll(bgCtx, false)
	})
	a.goBackground(func() { recorder.MaintenanceLoop(stopLogs, time.Hour) })
	a.goBackground(func() { manager.RunMaintenanceLoop(stopLogs) })
	// Fill L0 from upstream using the current catalog client identity. This is
	// an automatic startup fill: it coalesces with RefreshAll and respects the
	// per-account failure backoff. Manual/versionfeed refreshes still force.
	a.initialRefreshWG.Add(1)
	a.goBackground(func() {
		defer a.initialRefreshWG.Done()
		a.Manager.EnsureModelCatalogs(bgCtx, false)
	})
	a.goBackground(func() { a.Control.Catalog.RunRefresher(stopLogs) })
	if a.idleSelfTest != nil && a.idleSelfTest.enabled {
		a.goBackground(func() { a.idleSelfTest.Run(bgCtx, stopLogs) })
	}
	if a.Control.Settings != nil {
		a.Control.Settings.BindCatalog(a.Control.Catalog)
	}
	// Auth copies and all executor copies read the same atomic live key.
	// Cfg.ProxyAPIKey and Executor.WorkerKey remain bootstrap snapshots.
	a.Executor.WorkerKeySource = a.Auth.ConsoleKey
	a.Update = a.newUpdateCoordinator(checker, agent)
	a.Gateway = a.newGateway()
	a.Console = a.newConsole()
	a.Console.Update = a.Update
	a.HTTP = a.newHTTP()
	if keyring != nil && a.Control != nil && a.Control.Accounts != nil {
		a.Control.Accounts.Exporter = appsvc.CredentialExportCodec{Ring: keyring}
	}
	bgCancel = nil
	return a, nil
}

func buildControl(manager *accountruntime.Manager, store *sqlstore.Store, keyring *secrets.Keyring) *appsvc.Services {
	if keyring == nil {
		return appsvc.New(manager)
	}
	keys := appsvc.NewKeysWithCodec(store, storeAPIKeyCodec{store: store})
	return appsvc.NewWithKeys(manager, keys)
}

func (a *App) Close() error {
	if a == nil {
		return nil
	}
	if a.stopLogs != nil {
		a.stopLogsOnce.Do(func() { close(a.stopLogs) })
	}
	if a.bgCancel != nil {
		a.bgCancel()
	}
	if a.Control != nil && a.Control.Catalog != nil {
		// Cancel and wait for console-triggered L0 fills before manager/store
		// teardown; request-triggered background loops are waited below.
		a.Control.Catalog.Stop()
	}
	// Wait for app-owned loops before Manager.Close tears down worker
	// processes and persistence, matching the lifecycle contract.
	a.bgWG.Wait()
	if a.Update != nil {
		// Cancel and wait for background update jobs so no backup or agent
		// request touches SQLite/HTTP after the store closes.
		a.Update.Close()
	}
	var managerErr error
	if a.Manager != nil {
		managerErr = a.Manager.Close()
	}
	if a.Recorder != nil {
		a.Recorder.Close()
	}
	if a.store != nil {
		return errors.Join(managerErr, a.store.Close())
	}
	if a.Manager != nil {
		return errors.Join(managerErr, a.Manager.Store().Close())
	}
	return managerErr
}

// SetDraining flips the readiness endpoint to 503 before the HTTP server stops
// accepting new connections.
func (a *App) SetDraining() {
	if a != nil && a.HTTP != nil {
		a.HTTP.MarkDraining()
	}
}

// checkReady verifies the dependencies /ready promises. The server package
// does not import store; the closure is injected here.
func (a *App) checkReady(ctx context.Context) error {
	if a == nil || a.store == nil {
		return errors.New("sqlite store unavailable")
	}
	if a.Manager == nil {
		return errors.New("account manager unavailable")
	}
	db := a.store.DB()
	if db == nil {
		return errors.New("sqlite handle unavailable")
	}
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("sqlite ping: %w", err)
	}
	return nil
}

func (a *App) goBackground(fn func()) {
	if a == nil || fn == nil {
		return
	}
	a.bgWG.Add(1)
	go func() {
		defer a.bgWG.Done()
		fn()
	}()
}

func (a *App) Handler() http.Handler {
	if a == nil || a.HTTP == nil {
		return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	}
	return a.HTTP.Handler()
}

func (a *App) RebuildHTTP() {
	if a == nil {
		return
	}
	if a.Gateway == nil {
		a.Gateway = a.newGateway()
	} else {
		a.Gateway.Executor = a.Executor
		a.Gateway.Pool = a.Pool
		a.Gateway.Recorder = a.Recorder
		a.Gateway.CrossProviderPool = &a.CrossProviderModelPool
		a.Gateway.Admission = a.Admission
		a.Gateway.ResponseStates = a.responseStates
		a.Gateway.ResponseStateTTL = defaultGatewayResponseStateTTL
		if a.Control != nil {
			a.Gateway.ModelContexts = a.Control.Settings
		}
		if a.Manager != nil {
			a.Gateway.Catalogs = a.Manager
		}
		if a.Recorder != nil {
			a.Gateway.Logs = a.Recorder
		}
	}
	if a.Console == nil {
		a.Console = a.newConsole()
	}
	a.Console.Update = a.Update
	if a.Console.Chat == nil && a.Gateway != nil {
		a.Console.Chat = a.Gateway.HandleChatCompletions
	}
	a.HTTP = a.newHTTP()
}

func (a *App) requestIdentity(r *http.Request) auth.Identity {
	identity, ok := auth.IdentityFrom(r.Context())
	if ok {
		return identity
	}
	return auth.Identity{Kind: auth.KindNone}
}

func (a *App) newHTTP() *httpserver.Server {
	return httpserver.New(httpserver.Server{
		Auth:          a.Auth,
		Gateway:       a.Gateway,
		Console:       a.Console,
		Update:        a.Update,
		CrossProvider: &a.CrossProviderModelPool,
		Ready:         a.checkReady,
		TouchKey: func(ctx context.Context, keyID string) {
			if a.Control != nil && a.Control.Keys != nil {
				_ = a.Control.Keys.Touch(ctx, keyID)
			}
		},
	})
}
