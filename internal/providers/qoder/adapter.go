package qoder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// Client wraps S08 worker transport behind providers.Adapter slots. PAT-backed
// accounts run fully in-process through the qauth Bridge (chat, login, catalog,
// quota, check-in); the child-process worker remains only as a legacy fallback
// for accounts that still carry the old qoder-native-v1 CLI blob.
type Client struct {
	mu sync.RWMutex

	locate      func(accountID string) (string, bool)
	proxyAPIKey func() string

	modelsHTTP *http.Client
	healthHTTP *http.Client
	quotaHTTP  *http.Client
	adminHTTP  *http.Client
	chatHTTP   *http.Client

	loginTimeout  time.Duration
	loginInterval time.Duration

	// firstByteTimeout bounds how long the worker-path ChatStream waits for the
	// upstream response head before failing over. Resolved from
	// QODER_STREAM_TTFB_MS at construction; zero falls back to the default.
	firstByteTimeout time.Duration
	// streamIdleTimeout bounds silence while the legacy worker-path
	// ChatNonStream buffers a response body. Zero resolves
	// CLI2API_STREAM_IDLE_MS at use time.
	streamIdleTimeout time.Duration

	// direct is the in-process chat path. When set, chat does not enter the
	// per-account Node worker. Login, catalog, and quota still use that worker.
	direct *Direct

	// patStore loads the stored PAT payload (format qoder-pat-v1) for an
	// account. When set, the in-process Bridge is the canonical path for
	// login/catalog/quota/checkin; the worker HTTP path becomes legacy.
	patStore PATStore
	// regionOf resolves an account's provider region ("cn" / "global"). When
	// nil the bridge defaults to global (the historical Qoder default).
	regionOf func(ctx context.Context, accountID string) (string, error)

	// bridges is the per-account Bridge cache, lazily constructed from the
	// stored PAT. A bridge is invalidated when the account's PAT or region
	// changes (observed via the pat signature returned by patStore).
	bridgesMu sync.Mutex
	bridges   map[string]*cachedBridge
}

// PATStore loads and persists the Qoder PAT credential payload. It is a
// subset of accounts.AccountStore so the SQLite store satisfies it without an
// adapter.
type PATStore interface {
	LoadCredentialPayload(ctx context.Context, accountID string) (string, []byte, error)
	SaveCredentialPayload(ctx context.Context, accountID, format string, payload []byte) error
}

type cachedBridge struct {
	mu     sync.Mutex
	bridge *Bridge
	patSig string // sha256 of PAT+region, to invalidate on rotate
}

func NewClient() *Client {
	return &Client{
		modelsHTTP:        providers.NewHTTPClient(15 * time.Second),
		healthHTTP:        providers.NewHTTPClient(2 * time.Second),
		quotaHTTP:         providers.NewHTTPClient(5 * time.Second),
		adminHTTP:         providers.NewHTTPClient(120 * time.Second),
		chatHTTP:          providers.NewHTTPClient(120 * time.Second),
		loginTimeout:      90 * time.Second,
		loginInterval:     200 * time.Millisecond,
		firstByteTimeout:  resolveFirstByteTimeout(),
		streamIdleTimeout: providers.ResolveStreamIdleTimeout(),
		bridges:           make(map[string]*cachedBridge),
	}
}

type classifier struct{}

func (classifier) Classify(status int, body string) providers.ClassifiedError {
	return Classify(status, body)
}

// Classify maps Qoder worker/gateway HTTP failures onto the shared taxonomy.
// Chat errors already carry Kind via providers.Error; this classifier covers
// runtime probes and worker/admin responses that surface as raw status+body.
func Classify(status int, body string) providers.ClassifiedError {
	safe := providers.RedactUpstreamBody(body, 500)
	lower := strings.ToLower(safe)
	statusOr := func(fallback int) int {
		if status > 0 {
			return status
		}
		return fallback
	}
	message := func(fallback string) string {
		if strings.TrimSpace(safe) != "" {
			return safe
		}
		return fallback
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden ||
		strings.Contains(lower, "unauthorized") || strings.Contains(lower, "token_expire"):
		return providers.ClassifiedError{Kind: accounts.KindAuth, Status: statusOr(http.StatusUnauthorized), Message: message("qoder session dead; re-login required")}
	case status == http.StatusPaymentRequired || strings.Contains(lower, "insufficient_quota") || strings.Contains(lower, "quota"):
		return providers.ClassifiedError{Kind: accounts.KindQuota, Status: statusOr(http.StatusPaymentRequired), Message: message("qoder quota exhausted")}
	case status == http.StatusTooManyRequests || strings.Contains(lower, "10605") || strings.Contains(lower, "rate limit"):
		return providers.ClassifiedError{Kind: accounts.KindRateLimit, Status: statusOr(http.StatusTooManyRequests), Message: message("qoder rate limited")}
	case status == http.StatusNotFound:
		return providers.ClassifiedError{Kind: accounts.KindModelNotAvailable, Status: status, Message: safe}
	case status == http.StatusBadRequest || accounts.IsInvalidRequestText(safe):
		return providers.ClassifiedError{Kind: accounts.KindInvalidRequest, Status: statusOr(http.StatusBadRequest), Message: safe}
	case status >= 500:
		return providers.ClassifiedError{Kind: accounts.KindUnavailable, Status: status, Message: message("qoder upstream unavailable")}
	}
	if safe != "" && status >= 400 {
		return providers.ClassifiedError{Kind: accounts.KindUnavailable, Status: status, Message: safe}
	}
	return providers.ClassifiedError{}
}

// SetDirect switches chat onto the in-process COSY client. A nil direct keeps
// the worker HTTP path used by tests that stub a worker URL.
func (c *Client) SetDirect(direct *Direct) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.direct = direct
	c.mu.Unlock()
	if direct != nil {
		direct.SetBridgeResolver(c.Bridge)
	}
}

// SetPATStore wires the in-process Bridge path. After this, Models/Quota/
// Checkin/Login prefer the Bridge over the worker HTTP transport; the worker
// is only a legacy fallback for accounts that still carry a qoder-native-v1
// blob instead of a PAT.
func (c *Client) SetPATStore(store PATStore, regionOf func(ctx context.Context, accountID string) (string, error)) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.patStore = store
	c.regionOf = regionOf
	direct := c.direct
	c.mu.Unlock()
	if direct != nil {
		direct.SetBridgeResolver(c.Bridge)
	}
}

func (c *Client) Bind(locate func(string) (string, bool), proxyAPIKey func() string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.locate = locate
	c.proxyAPIKey = proxyAPIKey
	c.mu.Unlock()
}

func (c *Client) SetHTTP(httpClient *http.Client) {
	if c == nil || httpClient == nil {
		return
	}
	c.mu.Lock()
	c.modelsHTTP = httpClient
	c.healthHTTP = httpClient
	c.quotaHTTP = httpClient
	c.adminHTTP = httpClient
	c.chatHTTP = httpClient
	c.mu.Unlock()
}

func (c *Client) SetLoginWait(timeout, interval time.Duration) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.loginTimeout = timeout
	c.loginInterval = interval
	c.mu.Unlock()
}

func (c *Client) Adapter() providers.Adapter {
	return providers.Adapter{
		ID:              "qoder",
		Credential:      patCodec{},
		Login:           c,
		Chat:            c,
		Models:          c,
		Classifier:      classifier{},
		Checkin:         c,
		CheckinStatus:   c,
		UpstreamDialect: providers.DialectCOSY,
		// Prober covers PAT-backed in-process accounts (no worker URL): Probe
		// bootstraps/renews the Bridge session and Quota pulls the OpenAPI
		// usage, so the console's status and "refresh credits" match the
		// browser/worker path instead of showing a value that never moves.
		// For legacy worker accounts Probe/Quota transparently fall back to the
		// per-account worker URL, and refreshOne keeps using the worker /health
		// branch because those items carry a non-empty URL.
		Prober: c,
		Worker: workerSeam{},
	}
}

func (c *Client) directClient() *Direct {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.direct
}

func (c *Client) lookup(accountID string) (string, error) {
	c.mu.RLock()
	locate := c.locate
	c.mu.RUnlock()
	if locate == nil {
		return "", ErrAccountNotRunning
	}
	workerURL, ok := locate(accountID)
	workerURL = strings.TrimRight(strings.TrimSpace(workerURL), "/")
	if !ok || workerURL == "" {
		return "", ErrAccountNotRunning
	}
	return workerURL, nil
}

func (c *Client) key() string {
	c.mu.RLock()
	fn := c.proxyAPIKey
	c.mu.RUnlock()
	if fn == nil {
		return ""
	}
	return fn()
}

func (c *Client) worker(httpClient *http.Client) WorkerClient {
	return WorkerClient{HTTP: httpClient, ProxyAPIKey: c.key()}
}

func (c *Client) accountWorker(httpClient *http.Client, accountID string) WorkerClient {
	return WorkerClient{HTTP: httpClient, ProxyAPIKey: c.key(), AccountID: accountID}
}

func (c *Client) Models(ctx context.Context, accountID string) ([]providers.ModelInfo, error) {
	// In-process path: when the account has a stored PAT, the Bridge fetches
	// /model/list directly from the Qoder gateway. Accounts that predate the
	// PAT model (legacy qoder-native-v1 blob) fall through to the worker.
	if b, err := c.bridge(ctx, accountID); err == nil {
		entries, err := b.CatalogModels(ctx)
		if err != nil {
			return nil, err
		}
		return ModelInfos(entries), nil
	} else if !errors.Is(err, ErrPATRequired) {
		return nil, err
	}
	// Legacy fallback: account has no PAT, talk to the worker.
	workerURL, err := c.lookup(accountID)
	if err != nil {
		return nil, err
	}
	c.mu.RLock()
	httpClient := c.modelsHTTP
	c.mu.RUnlock()
	entries, status, rawBody, err := c.worker(httpClient).Models(ctx, workerURL, false)
	if err != nil {
		return nil, err
	}
	if status >= 300 {
		snippet := strings.TrimSpace(rawBody)
		if len(snippet) > 512 {
			snippet = snippet[:512]
		}
		return nil, HTTPStatusError{Op: "models", Status: status, Body: snippet}
	}
	return ModelInfos(entries), nil
}

func numberFieldValue(entry map[string]any, key string) (int, bool) {
	switch value := entry[key].(type) {
	case float64:
		return int(value), true
	case int:
		return value, true
	case json.Number:
		n, err := value.Int64()
		return int(n), err == nil
	default:
		return 0, false
	}
}

func intSliceField(entry map[string]any, key string) ([]int, bool) {
	raw, ok := entry[key].([]any)
	if !ok {
		if typed, ok := entry[key].([]int); ok {
			return typed, len(typed) > 0
		}
		return nil, false
	}
	out := make([]int, 0, len(raw))
	for _, item := range raw {
		switch value := item.(type) {
		case float64:
			out = append(out, int(value))
		case int:
			out = append(out, value)
		case json.Number:
			if n, err := value.Int64(); err == nil {
				out = append(out, int(n))
			}
		}
	}
	return out, len(out) > 0
}

// contextWindowDefault is the model's default context window: Qoder's
// `default_context_window` when present, else the legacy `context_length`.
func contextWindowDefault(entry map[string]any) int {
	if window, ok := qoderDefaultContextWindow(entry); ok {
		return window
	}
	return 0
}

func ModelInfos(entries []map[string]any) []providers.ModelInfo {
	out := make([]providers.ModelInfo, 0, len(entries))
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		if enable, ok := entry["enable"].(bool); ok && !enable {
			continue
		}
		publicID := stringField(entry, "id")
		native := stringField(entry, "mapped_key", "native_model", "key")
		displayName := stringField(entry, "display_name")
		if publicID == "" {
			if displayName != "" {
				publicID = accounts.CanonicalModelID(displayName)
			} else if native != "" {
				publicID = accounts.CanonicalModelID(native)
			}
		}
		if native == "" {
			native = publicID
		}
		if displayName == "" {
			displayName = publicID
		}
		maxInputTokens, _ := numberFieldValue(entry, "max_input_tokens")
		info := providers.ModelInfo{
			PublicModel: publicID,
			NativeModel: native,
			DisplayName: displayName,
			Credits:     qoderEntryCredits(entry),
			Free:        qoderEntryFree(entry),
			Capabilities: providers.ModelCapabilities{
				ContextWindow:   contextWindowDefault(entry),
				PromptMaxTokens: maxInputTokens,
				Reasoning:       boolField(entry, "is_reasoning"),
				Tools:           true,
				// Images follows catalog is_vl only; never invent true when absent.
				Images: qoderEntryImages(entry),
			},
		}
		if maxWindow, ok := qoderLargestContextWindow(entry); ok {
			if maxWindow > info.Capabilities.ContextWindow {
				info.Capabilities.ContextWindowMax = maxWindow
			}
		}
		if output, ok := numberFieldValue(entry, "max_output_tokens"); ok && output > 0 {
			info.Capabilities.MaxOutput = output
		}
		if info.PublicModel == "" && info.NativeModel == "" {
			continue
		}
		out = append(out, info)
	}
	return out
}

// qoderEntryCredits renders a catalog entry's price as the console credits text,
// mirroring the Qoder client label: a model tagged `limited_time_free` reads as
// "0" (the console then shows its free badge); otherwise the numeric
// `price_factor` renders as `<factor>x`. An explicit upstream `credits` string
// wins. Returns "" when Qoder reported neither.
func qoderEntryCredits(entry map[string]any) string {
	if explicit := stringField(entry, "credits"); explicit != "" {
		return explicit
	}
	if qoderEntryLimitedTimeFree(entry) {
		return "0"
	}
	factor, ok := floatField(entry, "price_factor")
	if !ok {
		return ""
	}
	if factor == 0 {
		return "0"
	}
	return "x" + strconv.FormatFloat(factor, 'f', -1, 64)
}

// qoderEntryLimitedTimeFree is the Qoder client's own free signal: the
// `limited_time_free` tag.
func qoderEntryLimitedTimeFree(entry map[string]any) bool {
	for _, tag := range stringSliceField(entry, "tags") {
		if strings.EqualFold(strings.TrimSpace(tag), "limited_time_free") {
			return true
		}
	}
	return false
}

// qoderEntryFree reports whether the model should carry the console's free
// badge. It is derived from the same credits it renders, so the badge can never
// contradict a positive multiplier: a `limited_time_free` tag or a zero factor
// is free, and a positive factor is not (Qwen3.8-Max reports is_free=true with
// a 0.5 factor and the Qoder client still shows "0.50x Credit").
func qoderEntryFree(entry map[string]any) bool {
	// Explicit credits are authoritative for both the displayed text and the
	// routing price. This prevents a zero factor from promoting a positively
	// priced model, and a negative factor from being treated as free.
	if explicit := strings.TrimSpace(stringField(entry, "credits")); explicit != "" {
		return qoderCreditsZero(explicit)
	}
	if qoderEntryLimitedTimeFree(entry) {
		return true
	}
	factor, ok := floatField(entry, "price_factor")
	return ok && factor == 0
}

func qoderCreditsZero(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.TrimPrefix(value, "x")
	if fields := strings.Fields(value); len(fields) > 0 {
		value = strings.TrimSuffix(fields[0], "x")
	}
	factor, err := strconv.ParseFloat(value, 64)
	return err == nil && factor == 0
}

func stringSliceField(entry map[string]any, key string) []string {
	if typed, ok := entry[key].([]string); ok {
		return typed
	}
	raw, ok := entry[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func floatField(entry map[string]any, key string) (float64, bool) {
	switch value := entry[key].(type) {
	case float64:
		return value, true
	case int:
		return float64(value), true
	case json.Number:
		f, err := value.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func (c *Client) Probe(ctx context.Context, accountID string) (providers.AccountHealth, error) {
	// PAT-backed accounts run fully in-process and have no worker URL: probe the
	// Bridge session directly so the console reflects real readiness/identity.
	// Legacy accounts (no PAT payload) fall through to the worker /health probe.
	if b, err := c.bridge(ctx, accountID); err == nil {
		if err := b.EnsureFreshSession(ctx); err != nil {
			return providers.AccountHealth{}, err
		}
		return providers.AccountHealth{Ready: true, Hot: true, UID: b.UID()}, nil
	} else if !errors.Is(err, ErrPATRequired) {
		return providers.AccountHealth{}, err
	}
	workerURL, err := c.lookup(accountID)
	if err != nil {
		// Legacy account with no PAT and no live worker (e.g. mid-start): report
		// not-ready without an error so it shows like a starting worker instead
		// of a hard failure.
		return providers.AccountHealth{}, nil
	}
	c.mu.RLock()
	httpClient := c.healthHTTP
	c.mu.RUnlock()
	health, status, err := WorkerClient{HTTP: httpClient, ProxyAPIKey: c.key()}.Health(ctx, workerURL)
	if err != nil {
		return providers.AccountHealth{}, err
	}
	ready := status < 300 && health.OK && health.Ready
	return providers.AccountHealth{
		Ready:     ready,
		Hot:       health.Hot,
		UID:       health.UID,
		InFlight:  health.InFlight,
		LastError: health.LastError,
	}, nil
}

// WorkerAlive implements providers.WorkerLiveness for the maintenance
// watchdog. ready=false still counts as alive; only transport failure or a
// non-ok /health answer triggers a restart.
func (c *Client) WorkerAlive(ctx context.Context, accountID string) (bool, error) {
	workerURL, err := c.lookup(accountID)
	if err != nil {
		return false, err
	}
	c.mu.RLock()
	httpClient := c.healthHTTP
	c.mu.RUnlock()
	if httpClient == nil {
		httpClient = providers.NewHTTPClient(2 * time.Second)
	}
	health, status, err := WorkerClient{HTTP: httpClient, ProxyAPIKey: c.key()}.Health(ctx, workerURL)
	if err != nil {
		return false, err
	}
	if status >= 300 || !health.OK {
		return false, nil
	}
	return true, nil
}

func (c *Client) Quota(ctx context.Context, accountID string) (*providers.QuotaInfo, error) {
	// The AccountProber surface refreshes on every call so background and
	// manual probes both hit the gateway; a cached snapshot would leave the
	// card showing a number that never moves.
	snapshot, err := c.QuotaSnapshot(ctx, accountID, true)
	if err != nil || snapshot == nil {
		return nil, err
	}
	return &providers.QuotaInfo{
		Used:                     snapshot.Used,
		Total:                    snapshot.Total,
		Remaining:                snapshot.Remaining,
		Percentage:               snapshot.Percentage,
		Unit:                     snapshot.Unit,
		Exceeded:                 snapshot.Exceeded,
		FetchedAt:                snapshot.FetchedAt,
		ProviderID:               "qoder",
		Plan:                     snapshot.Plan,
		HasAddOn:                 snapshot.HasAddOn,
		AddOnUsed:                snapshot.AddOnUsed,
		AddOnTotal:               snapshot.AddOnTotal,
		AddOnRemaining:           snapshot.AddOnRemaining,
		AddOnUnit:                snapshot.AddOnUnit,
		AddOnAvailable:           snapshot.AddOnAvailable,
		HasResourcePackage:       snapshot.HasResourcePackage,
		ResourcePackageUsed:      snapshot.ResourcePackageUsed,
		ResourcePackageTotal:     snapshot.ResourcePackageTotal,
		ResourcePackageRemaining: snapshot.ResourcePackageRemaining,
		ResourcePackageUnit:      snapshot.ResourcePackageUnit,
		ResourcePackageAvailable: snapshot.ResourcePackageAvailable,
	}, nil
}

func (c *Client) QuotaSnapshot(ctx context.Context, accountID string, force bool) (*accounts.QuotaSnapshot, error) {
	// In-process path: PAT-backed accounts resolve quota via the OpenAPI
	// /api/v2/quota/usage endpoint (CN uses the COSY securityOauthToken
	// directly; global uses the separately-issued OpenAPI bearer).
	if b, err := c.bridge(ctx, accountID); err == nil {
		// force re-pulls /user/status + quota/usage so the operator's "refresh
		// credits" action always hits the gateway. A failure surfaces as an
		// error (the console then shows it) instead of silently returning a
		// stale cached number stamped "now".
		if force {
			if _, rerr := b.RefreshAccountStatus(ctx); rerr != nil {
				return nil, rerr
			}
		} else if b.AccountStatus() == nil {
			// Cold bridge with no cached snapshot: the first read must fetch.
			if _, rerr := b.RefreshAccountStatus(ctx); rerr != nil {
				return nil, rerr
			}
		}
		if snap := b.QuotaSnapshot(); snap != nil {
			return snap, nil
		}
		return nil, fmt.Errorf("qoder quota unavailable for account %s", accountID)
	} else if !errors.Is(err, ErrPATRequired) {
		return nil, err
	}
	// Legacy fallback: account has no PAT, talk to the worker.
	workerURL, err := c.lookup(accountID)
	if err != nil {
		return nil, err
	}
	c.mu.RLock()
	httpClient := c.quotaHTTP
	c.mu.RUnlock()
	if httpClient == nil {
		httpClient = providers.NewHTTPClient(5 * time.Second)
	}
	return c.worker(httpClient).Quota(ctx, workerURL, force)
}

func (c *Client) StartLogin(ctx context.Context, accountID string) (providers.LoginSession, error) {
	c.mu.RLock()
	timeout := c.loginTimeout
	interval := c.loginInterval
	adminHTTP := c.adminHTTP
	locate := c.locate
	c.mu.RUnlock()
	workerURL, err := WaitForAuthManager(ctx, func() (string, bool) {
		if locate == nil {
			return "", false
		}
		return locate(accountID)
	}, c.key(), timeout, interval)
	if err != nil {
		return providers.LoginSession{}, err
	}
	status, _, body, err := c.accountWorker(adminHTTP, accountID).Admin(ctx, workerURL, http.MethodPost, "/admin/login/device", "", nil)
	if err != nil {
		return providers.LoginSession{}, err
	}
	if status >= 300 {
		return providers.LoginSession{}, HTTPStatusError{Op: "login", Status: status, Body: strings.TrimSpace(string(body))}
	}
	var parsed struct {
		AuthURL string `json:"authUrl"`
	}
	_ = json.Unmarshal(body, &parsed)
	return providers.LoginSession{AuthURL: parsed.AuthURL}, nil
}

func (c *Client) PollLogin(ctx context.Context, accountID string) (bool, string, error) {
	workerURL, err := c.lookup(accountID)
	if err != nil {
		return false, "", err
	}
	c.mu.RLock()
	adminHTTP := c.adminHTTP
	c.mu.RUnlock()
	status, _, body, err := c.accountWorker(adminHTTP, accountID).Admin(ctx, workerURL, http.MethodGet, "/admin/login/status", "", nil)
	if err != nil {
		return false, "", err
	}
	if status >= 300 {
		return false, "", HTTPStatusError{Op: "login", Status: status, Body: strings.TrimSpace(string(body))}
	}
	var parsed struct {
		Login struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"login"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return false, "", err
	}
	return parsed.Login.Status == "ok", parsed.Login.Message, nil
}

func (c *Client) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	if direct := c.directClient(); direct != nil {
		return direct.ChatNonStream(ctx, accountID, req)
	}
	httpReq, resolved, err := c.newChatRequest(ctx, accountID, req, false)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	c.mu.RLock()
	httpClient := c.chatHTTP
	c.mu.RUnlock()
	if httpClient == nil {
		httpClient = providers.DefaultHTTPClient()
	}
	resp, err := httpClient.Do(httpReq)
	if err != nil {
		return providers.ChatOutcome{}, TransportError{Err: err}
	}
	resp = providers.CollectedBody(resp, c.streamIdleTimeout)
	defer resp.Body.Close()
	// Non-stream completions can legitimately carry a long answer; match the
	// direct COSY path's 16 MiB cap instead of truncating around 1 MiB (which
	// would surface as a JSON decode error on a valid response).
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 300 {
		return providers.ChatOutcome{}, HTTPStatusError{Op: "chat", Status: resp.StatusCode, Body: strings.TrimSpace(string(body))}
	}
	outcome, err := decodeChatOutcome(req.Model, body)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	outcome.ReasoningLevel = resolved.ReasoningLevel
	return outcome, nil
}

func (c *Client) ChatStream(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	if direct := c.directClient(); direct != nil {
		return direct.ChatStream(ctx, accountID, req)
	}
	httpReq, resolved, err := c.newChatRequest(ctx, accountID, req, true)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	c.mu.RLock()
	httpClient := c.chatHTTP
	firstByte := c.firstByteTimeout
	c.mu.RUnlock()
	if httpClient == nil {
		httpClient = providers.DefaultHTTPClient()
	}
	if httpClient.Timeout > 0 {
		cloned := *httpClient
		cloned.Timeout = 0
		httpClient = &cloned
	}
	resp, err := doWithFirstByteTimeout(httpClient, httpReq, firstByte)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	return resp, resolved, nil
}

func (c *Client) newChatRequest(ctx context.Context, accountID string, req translate.ChatRequest, stream bool) (*http.Request, providers.ResolvedChat, error) {
	workerURL, err := c.lookup(accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	payload, err := json.Marshal(BuildChatPayload(req, stream))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	httpReq, err := NewChatRequest(ctx, workerURL, accountID, "", c.key(), payload)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	return httpReq, providers.ResolvedChat{ReasoningLevel: resolvedReasoningLevel(req)}, nil
}

// resolvedReasoningLevel surfaces the reasoning level that qoder forwards to
// the worker. Qoder does not clamp; the worker applies its own model policy,
// so this is the normalized client value (or stored default) only.
func resolvedReasoningLevel(req translate.ChatRequest) string {
	// A nested thinking:{"type":"disabled"} is an explicit off switch. Qoder
	// does not clamp levels, but reporting "none" keeps the request log and the
	// outbound enable_thinking / is_reasoning flags consistent.
	return providers.ParseReasoningIntent(req).Level
}

func BuildChatPayload(req translate.ChatRequest, stream bool) map[string]any {
	payload := map[string]any{
		"model":    req.Model,
		"messages": req.Messages,
		"stream":   stream,
	}
	if len(req.MaxCompletionTokens) > 0 {
		payload["max_tokens"] = req.MaxCompletionTokens
	} else if len(req.MaxTokens) > 0 {
		payload["max_tokens"] = req.MaxTokens
	}
	if len(req.Temperature) > 0 {
		payload["temperature"] = json.RawMessage(req.Temperature)
	}
	if len(req.TopP) > 0 {
		payload["top_p"] = json.RawMessage(req.TopP)
	}
	if len(req.Stop) > 0 {
		payload["stop"] = json.RawMessage(req.Stop)
	}
	if req.ParallelToolCalls != nil {
		payload["parallel_tool_calls"] = *req.ParallelToolCalls
	}
	if len(req.ResponseFormat) > 0 {
		payload["response_format"] = json.RawMessage(req.ResponseFormat)
	}
	if req.IsReasoning != nil {
		payload["is_reasoning"] = *req.IsReasoning
	}
	if req.EnableThinking != nil {
		payload["enable_thinking"] = *req.EnableThinking
	}
	if req.EnableReasoning != nil {
		payload["enable_reasoning"] = *req.EnableReasoning
	}
	if len(req.Thinking) > 0 {
		payload["thinking"] = json.RawMessage(req.Thinking)
	}
	if len(req.ReasoningEffort) > 0 {
		payload["reasoning_effort"] = json.RawMessage(req.ReasoningEffort)
	}
	// Mirror the direct COSY path: an explicit disabled thinking object must
	// reach the worker as a concrete off switch, not just an opaque field.
	if providers.RequestsDisabledThinking(req) {
		payload["enable_thinking"] = false
		payload["thinking"] = json.RawMessage(req.Thinking)
	}
	if len(req.ReasoningBudgetTokens) > 0 {
		payload["reasoning_budget_tokens"] = json.RawMessage(req.ReasoningBudgetTokens)
	}
	if len(req.ContextLength) > 0 {
		payload["context_length"] = json.RawMessage(req.ContextLength)
	}
	if len(req.MaxInputTokens) > 0 {
		payload["max_input_tokens"] = json.RawMessage(req.MaxInputTokens)
	}
	if len(req.Tools) > 0 {
		payload["tools"] = json.RawMessage(req.Tools)
	}
	if len(req.ToolChoice) > 0 {
		payload["tool_choice"] = json.RawMessage(req.ToolChoice)
	}
	return payload
}

func decodeChatOutcome(fallbackModel string, body []byte) (providers.ChatOutcome, error) {
	var parsed struct {
		Model string `json:"model"`
		Usage struct {
			PromptTokens         int      `json:"prompt_tokens"`
			CompletionTokens     int      `json:"completion_tokens"`
			CacheReadTokens      *int     `json:"cache_read_tokens"`
			CacheWriteTokens     *int     `json:"cache_write_tokens"`
			PromptCacheHitTokens *int     `json:"prompt_cache_hit_tokens"`
			Source               string   `json:"source"`
			Credits              *float64 `json:"credits"`
			PromptDetails        struct {
				CachedTokens *int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content          string          `json:"content"`
				Refusal          string          `json:"refusal"`
				ReasoningContent string          `json:"reasoning_content"`
				ToolCalls        json.RawMessage `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return providers.ChatOutcome{}, fmt.Errorf("decode worker response: %w", err)
	}
	cacheRead := parsed.Usage.CacheReadTokens
	if cacheRead == nil {
		cacheRead = parsed.Usage.PromptDetails.CachedTokens
	}
	if cacheRead == nil {
		cacheRead = parsed.Usage.PromptCacheHitTokens
	}
	outcome := providers.ChatOutcome{
		Model:            parsed.Model,
		PromptTokens:     parsed.Usage.PromptTokens,
		CompletionTokens: parsed.Usage.CompletionTokens,
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: parsed.Usage.CacheWriteTokens,
		UsageSource:      parsed.Usage.Source,
		Credits:          parsed.Usage.Credits,
	}
	if outcome.Model == "" {
		outcome.Model = fallbackModel
	}
	// Pass-through: leave UsageSource empty when upstream omitted it rather
	// than inventing "estimate". Gateway already omits empty usage.source.
	if len(parsed.Choices) > 0 {
		outcome.Content = parsed.Choices[0].Message.Content
		outcome.Refusal = parsed.Choices[0].Message.Refusal
		outcome.Reasoning = parsed.Choices[0].Message.ReasoningContent
		outcome.ToolCalls = parsed.Choices[0].Message.ToolCalls
		if parsed.Choices[0].FinishReason != "" {
			outcome.FinishReason = parsed.Choices[0].FinishReason
		} else if len(outcome.ToolCalls) > 0 && string(outcome.ToolCalls) != "null" {
			outcome.FinishReason = "tool_calls"
		}
		// Pass-through: do not invent finish_reason "stop" when upstream omitted it.
	}
	return outcome, nil
}

func stringField(entry map[string]any, keys ...string) string {
	for _, key := range keys {
		value, _ := entry[key].(string)
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func boolField(entry map[string]any, key string) bool {
	value, _ := entry[key].(bool)
	return value
}

// qoderEntryImages maps catalog is_vl onto ModelInfo.Capabilities.Images.
// Only an explicit is_vl=true claims Images; absent or non-bool is_vl stays false.
func qoderEntryImages(entry map[string]any) bool {
	if entry == nil {
		return false
	}
	value, ok := entry["is_vl"].(bool)
	return ok && value
}
