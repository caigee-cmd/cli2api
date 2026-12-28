package workbuddy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/transport"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
	"github.com/caigee-cmd/cli2api/internal/versionfeed"
)

const (
	versionChannelCN     = "workbuddy-cn"
	versionChannelGlobal = "workbuddy-global"
)

var cliUAVersionPattern = regexp.MustCompile(`(CLI/)[^\s]+`)

func init() {
	source := versionfeed.NPMSource{
		Package: "@tencent-ai/codebuddy-code",
		Client:  providers.NewVersionFeedHTTPClient(),
	}
	versionfeed.Register(versionChannelCN, CLIVersion, source)
	versionfeed.Register(versionChannelGlobal, CLIVersion, source)
}

func catalogVersionChannel(global bool) string {
	if global {
		return versionChannelGlobal
	}
	return versionChannelCN
}

// withCLIVersion replaces only the CLI token in a desktop/daemon User-Agent.
// The desktop build segment and X-Client-Version intentionally stay on the
// tested constants because the catalog can vary by UA channel.
func withCLIVersion(userAgent, version string) string {
	if strings.TrimSpace(version) == "" || !cliUAVersionPattern.MatchString(userAgent) {
		return userAgent
	}
	return cliUAVersionPattern.ReplaceAllString(userAgent, "${1}"+version)
}

// Store is the persistence surface the adapter needs. It matches
// the SQLite store without importing the concrete type.
type Store interface {
	Get(ctx context.Context, id string) (accounts.Account, error)
	LoadCredentialPayload(ctx context.Context, accountID string) (string, []byte, error)
	SaveCredentialPayload(ctx context.Context, accountID, format string, payload []byte) error
	Observe(ctx context.Context, id, remoteUID, status, lastError, lastKind string) error
}

// SecretReader is optional. Missing it means no global proxy, not an error.
type SecretReader interface {
	GetSecret(context.Context, string) (string, bool, error)
}

type Client struct {
	store Store
	http  *http.Client

	mu          sync.Mutex
	loginStates map[string]string
	catalog     map[string]providers.ModelInfo
	// refresh singleflights token refresh by account. WorkBuddy rotates the
	// refresh token; a second exchange with the consumed token reads as
	// session-dead and disables the account.
	refresh map[string]*refreshCall
	// resourceCache collapses the probe read and the quota read that follows
	// it in one refresh. The key includes the access token so a re-login
	// cannot reuse a revoked response.
	resourceCache map[string]userResourceHit
	// resourceGeneration fences an in-flight read started before a successful
	// check-in invalidated the cache. Without it that older response can finish
	// last and resurrect the pre-check-in balance for another TTL.
	resourceGeneration map[string]uint64
	// streamIdleTimeout bounds silence while ChatNonStream collects the
	// forced SSE stream. Zero resolves CLI2API_STREAM_IDLE_MS at use time.
	streamIdleTimeout time.Duration
}

// refreshCall shares one refresh round-trip across concurrent callers.
type refreshCall struct {
	done chan struct{}
	cred Credential
	err  error
}

// userResourceCacheTTL is long enough for quota to reuse the probe's billing
// read and short enough that a later console refresh checks upstream again.
const userResourceCacheTTL = 15 * time.Second

// probeBillingTimeout caps the session check. The shared HTTP client waits
// 120s for chat; a hung billing host must not hold refresh for that long.
// A shorter caller deadline still wins.
var probeBillingTimeout = 15 * time.Second

type userResourceHit struct {
	body   []byte
	status int
	at     time.Time
}

const catalogTimeout = 15 * time.Second

var (
	dailyCheckinRetryDelays           = []time.Duration{time.Second, 3 * time.Second}
	dailyCheckinProcessingRetryDelays = []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second}
)

const (
	refreshMargin  = 2 * time.Minute
	refreshTimeout = 30 * time.Second
)

func NewClient(store Store) *Client {
	return &Client{
		store: store,
		// Catalog and plugin APIs 302 to OIDC HTML when the path is a
		// console page. Following that rewrite turns a 302 into a login
		// document and hides the real status.
		http: providers.NewHTTPClientWithRedirect(120*time.Second, func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}),
		loginStates:       map[string]string{},
		refresh:           map[string]*refreshCall{},
		streamIdleTimeout: providers.ResolveStreamIdleTimeout(),
	}
}

type envelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

func (c *Client) globalProxy(ctx context.Context) (string, error) {
	store, ok := c.store.(SecretReader)
	if !ok {
		return "", nil
	}

	value, found, err := store.GetSecret(ctx, "proxy_url")
	if err != nil {
		return "", fmt.Errorf("load global proxy setting: %w", err)
	}
	if !found {
		return "", nil
	}
	return strings.TrimSpace(value), nil
}

func (c *Client) effectiveProxy(ctx context.Context, accountID string) (string, error) {
	account, err := c.store.Get(ctx, accountID)
	if err != nil {
		return "", err
	}

	if value := strings.TrimSpace(account.ProxyURL); value != "" {
		return value, nil
	}

	return c.globalProxy(ctx)
}

func (c *Client) httpClient(ctx context.Context, accountID string) (*http.Client, error) {
	rawProxy, err := c.effectiveProxy(ctx, accountID)
	if err != nil {
		return nil, err
	}
	client, err := transport.Default().ClientWithBase(c.http, rawProxy)
	if err != nil {
		return nil, err
	}
	return providers.ApplyCloudDialGuard(client), nil
}

func (c *Client) do(ctx context.Context, accountID, method, rawURL string, body []byte, setHeaders func(http.Header)) ([]byte, int, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return nil, 0, err
	}
	if setHeaders != nil {
		setHeaders(req.Header)
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return payload, resp.StatusCode, nil
}

// StartLogin requests a server-issued state and returns the browser URL.
func (c *Client) StartLogin(ctx context.Context, accountID string) (providers.LoginSession, error) {
	base := ChatBaseCN
	if account, err := c.store.Get(ctx, accountID); err == nil && account.ProviderRegion == "global" {
		base = ChatBaseGlobal
	}
	body, status, err := c.do(ctx, accountID, http.MethodPost, base+pathAuthState+"?platform=CLI", []byte("{}"),
		func(h http.Header) { setCommonHeaders(h, base == ChatBaseGlobal) })
	if err != nil {
		return providers.LoginSession{}, err
	}
	if status >= 300 {
		return providers.LoginSession{}, fmt.Errorf("auth state status=%d: %s", status, string(body))
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil || env.Code != 0 {
		return providers.LoginSession{}, fmt.Errorf("auth state failed: code=%d msg=%s", env.Code, env.Msg)
	}
	var data struct {
		State   string `json:"state"`
		AuthURL string `json:"authUrl"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil || data.State == "" {
		return providers.LoginSession{}, fmt.Errorf("auth state response missing state")
	}
	c.mu.Lock()
	c.loginStates[accountID] = data.State
	c.mu.Unlock()
	return providers.LoginSession{AuthURL: data.AuthURL, State: data.State}, nil
}

// PollLogin exchanges the state for tokens and account identity, then stores
// the canonical credential payload.
func (c *Client) PollLogin(ctx context.Context, accountID string) (bool, string, error) {
	c.mu.Lock()
	state := c.loginStates[accountID]
	c.mu.Unlock()
	if state == "" {
		return false, "", fmt.Errorf("login not started for account %s", accountID)
	}
	base := ChatBaseCN
	if account, err := c.store.Get(ctx, accountID); err == nil && account.ProviderRegion == "global" {
		base = ChatBaseGlobal
	}
	tokenBody, status, err := c.do(ctx, accountID, http.MethodGet, base+pathAuthToken+"?state="+url.QueryEscape(state), nil,
		func(h http.Header) { setCommonHeaders(h, base == ChatBaseGlobal) })
	if err != nil {
		return false, "", err
	}
	var tokenEnv envelope
	_ = json.Unmarshal(tokenBody, &tokenEnv)
	if status >= 500 {
		return false, "", fmt.Errorf("token endpoint status=%d", status)
	}
	if status >= 300 || tokenEnv.Code != 0 {
		return false, "waiting for authorization", nil
	}
	var token struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresIn    int64  `json:"expiresIn"`
		Domain       string `json:"domain"`
	}
	if err := json.Unmarshal(tokenEnv.Data, &token); err != nil || token.AccessToken == "" {
		return false, "waiting for authorization", nil
	}
	accountBody, _, err := c.do(ctx, accountID, http.MethodGet, base+pathAuthAccount+"?state="+url.QueryEscape(state), nil,
		func(h http.Header) {
			setCommonHeaders(h, base == ChatBaseGlobal)
			h.Set("Authorization", "Bearer "+token.AccessToken)
		})
	if err != nil {
		return false, "", err
	}
	var accountEnv envelope
	var identity struct {
		UID          string `json:"uid"`
		EnterpriseID string `json:"enterpriseId"`
		Nickname     string `json:"nickname"`
	}
	if json.Unmarshal(accountBody, &accountEnv) == nil && accountEnv.Code == 0 {
		_ = json.Unmarshal(accountEnv.Data, &identity)
	}
	domain := token.Domain
	if domain == "" || (base == ChatBaseGlobal && !strings.Contains(strings.ToLower(domain), DomainGlobal) && !strings.Contains(strings.ToLower(domain), "workbuddy")) {
		if base == ChatBaseGlobal {
			domain = DomainGlobal
		} else if domain == "" {
			domain = DomainCN
		}
	}
	credential := Credential{
		AccessToken:  token.AccessToken,
		RefreshToken: token.RefreshToken,
		ExpiresAt:    time.Now().Add(time.Duration(token.ExpiresIn) * time.Second).Unix(),
		Domain:       domain,
		UID:          identity.UID,
		EnterpriseID: identity.EnterpriseID,
		Nickname:     identity.Nickname,
	}
	payload, err := credential.Encode()
	if err != nil {
		return false, "", err
	}
	if err := c.store.SaveCredentialPayload(ctx, accountID, CredentialFormat, payload); err != nil {
		return false, "", err
	}
	_ = c.store.Observe(ctx, accountID, identity.UID, "ready", "", "")
	c.mu.Lock()
	delete(c.loginStates, accountID)
	c.mu.Unlock()
	return true, "login complete", nil
}

func (c Credential) needsRefresh(now time.Time) bool {
	if strings.TrimSpace(c.AccessToken) == "" {
		return true
	}
	if c.ExpiresAt == 0 {
		return true
	}
	return now.Add(refreshMargin).Unix() >= c.ExpiresAt
}

// credential loads and, when nearly expired, refreshes the stored token.
func (c *Client) credential(ctx context.Context, accountID string) (Credential, error) {
	credential, err := c.loadCredential(ctx, accountID)
	if err != nil {
		return Credential{}, err
	}
	if !credential.needsRefresh(time.Now()) {
		return credential, nil
	}
	refreshed, err := c.singleFlightRefresh(ctx, accountID, credential, false)
	if err != nil {
		// Soft-fail near expiry: keep the still-valid access token so a
		// transient refresh blip does not take the account offline mid-request.
		return credential, nil
	}
	return refreshed, nil
}

func (c *Client) loadCredential(ctx context.Context, accountID string) (Credential, error) {
	_, payload, err := c.store.LoadCredentialPayload(ctx, accountID)
	if err != nil {
		return Credential{}, err
	}
	return DecodeCredential(payload)
}

// singleFlightRefresh runs at most one refresh per account. The leader
// re-reads the store first so a waiter that loaded the old refresh token does
// not replay a consumed one. The exchange uses a detached timeout so one
// cancelled caller cannot fail waiters or drop the rotated pair before save.
// force=true is the 401 / Keepalive path: skip the expiry heuristic, but still
// reuse a peer refresh that already rotated the access token.
func (c *Client) singleFlightRefresh(ctx context.Context, accountID string, credential Credential, force bool) (Credential, error) {
	c.mu.Lock()
	if call, ok := c.refresh[accountID]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.cred, call.err
		case <-ctx.Done():
			return credential, ctx.Err()
		}
	}
	call := &refreshCall{done: make(chan struct{})}
	c.refresh[accountID] = call
	c.mu.Unlock()

	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
	refreshed, err := c.refreshIfNeeded(refreshCtx, accountID, credential, force)
	cancel()
	call.cred, call.err = refreshed, err
	close(call.done)
	c.mu.Lock()
	delete(c.refresh, accountID)
	c.mu.Unlock()
	return refreshed, err
}

func (c *Client) refreshIfNeeded(ctx context.Context, accountID string, credential Credential, force bool) (Credential, error) {
	stored, err := c.loadCredential(ctx, accountID)
	if err != nil {
		return credential, err
	}
	if !force && !stored.needsRefresh(time.Now()) {
		return stored, nil
	}
	if force && stored.AccessToken != "" && stored.AccessToken != credential.AccessToken {
		// Another refresh already landed a new access token.
		return stored, nil
	}
	if stored.RefreshToken != credential.RefreshToken && !force {
		// Peer already rotated the refresh token; use the stored pair.
		return stored, nil
	}
	return c.Refresh(ctx, accountID, stored)
}

func (c *Client) overlayRegion(ctx context.Context, accountID string, credential Credential) Credential {
	account, err := c.store.Get(ctx, accountID)
	if err != nil {
		return credential
	}
	if account.ProviderRegion == "global" && !credential.IsGlobal() {
		credential.Domain = DomainGlobal
	}
	if account.ProviderRegion == "cn" && credential.IsGlobal() {
		credential.Domain = DomainCN
	}
	return credential
}

func (c *Client) resolvedCredential(ctx context.Context, accountID string) (Credential, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return Credential{}, err
	}
	return c.overlayRegion(ctx, accountID, credential), nil
}

// Refresh exchanges the refresh token. Session-dead errors disable the
// account by surfacing the auth taxonomy to the manager.
func (c *Client) Refresh(ctx context.Context, accountID string, credential Credential) (Credential, error) {
	credential = c.overlayRegion(ctx, accountID, credential)
	body, status, err := c.do(ctx, accountID, http.MethodPost, credential.ChatBase()+pathTokenRefresh, []byte("{}"),
		func(h http.Header) { SetRefreshHeaders(h, credential) })
	if err != nil {
		return credential, err
	}
	classified := Classify(status, string(body))
	if classified.Kind == accounts.KindAuth {
		_ = c.store.Observe(ctx, accountID, credential.UID, "login_required", "session dead; re-login required", accounts.KindAuth)
		return credential, fmt.Errorf("workbuddy session dead: re-login required")
	}
	if status >= 300 || classified.Kind != "" {
		return credential, fmt.Errorf("refresh status=%d kind=%s", status, classified.Kind)
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil || env.Code != 0 {
		return credential, fmt.Errorf("refresh envelope code=%d msg=%s", env.Code, env.Msg)
	}
	var data struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresIn    int64  `json:"expiresIn"`
		Domain       string `json:"domain"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil || data.AccessToken == "" {
		return credential, fmt.Errorf("refresh response missing accessToken")
	}
	if data.RefreshToken != "" {
		credential.RefreshToken = data.RefreshToken
	}
	if data.Domain != "" {
		credential.Domain = data.Domain
	}
	if data.ExpiresIn > 0 {
		credential.ExpiresAt = time.Now().Add(time.Duration(data.ExpiresIn) * time.Second).Unix()
	}
	credential.AccessToken = data.AccessToken
	credential = c.overlayRegion(ctx, accountID, credential)
	payload, err := credential.Encode()
	if err != nil {
		return credential, err
	}
	if err := c.store.SaveCredentialPayload(ctx, accountID, CredentialFormat, payload); err != nil {
		return credential, err
	}
	return credential, nil
}

// Models fetches the IDE-parity product config catalog (/v3/config). Failure
// is an explicit error; there is no static fallback list. This intentionally
// mirrors the WorkBuddy desktop dropdown source rather than
// /v2/enterprises/personal/models, which can omit IDE-visible ids.
func (c *Client) fetchProductConfig(ctx context.Context, accountID string, credential Credential, cliVersion string) ([]byte, int, error) {
	requestCtx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	return c.do(requestCtx, accountID, http.MethodGet, credential.ChatBase()+credential.productConfigPath(), nil,
		func(h http.Header) {
			SetCatalogHeaders(h, credential)
			if cliVersion != "" {
				h.Set("User-Agent", withCLIVersion(h.Get("User-Agent"), cliVersion))
			}
		})
}

func (c *Client) Models(ctx context.Context, accountID string) ([]providers.ModelInfo, error) {
	credential, err := c.resolvedCredential(ctx, accountID)
	if err != nil {
		return nil, err
	}
	channel := catalogVersionChannel(credential.IsGlobal())
	version := versionfeed.Get(channel)
	versionfeed.WarmAsync(channel)
	fetchModels := func(cliVersion string) ([]providers.ModelInfo, error) {
		body, status, requestErr := c.fetchProductConfig(ctx, accountID, credential, cliVersion)
		if requestErr != nil {
			return nil, requestErr
		}
		if status >= 300 {
			return nil, fmt.Errorf("models status=%d: %s", status, catalogErrorBody(body))
		}
		return parseProductConfig(body)
	}

	models, err := fetchModels(version)
	explicit := versionfeed.Default.IsExplicit(channel)
	degraded := false
	if err == nil && version != CLIVersion && !explicit && !versionfeed.Default.IsVerified(channel, version) {
		// A mixed desktop/CLI identity can answer 200 with a smaller catalog
		// instead of an error. Compare once against the tested CLI UA and keep
		// the candidate only when it does not drop models the tested identity
		// serves.
		if fallbackModels, fallbackErr := fetchModels(CLIVersion); fallbackErr == nil {
			if catalogDegraded(models, fallbackModels) {
				degraded = true
				models = fallbackModels
			} else {
				versionfeed.MarkVerified(channel, version)
			}
		}
	}
	switch {
	case degraded:
		versionfeed.ReportCatalogResult(channel, version, false)
		versionfeed.ReportCatalogResult(channel, CLIVersion, true)
	case err == nil:
		versionfeed.ReportCatalogResult(channel, version, true)
	case version != CLIVersion && !explicit:
		// Retry the pinned CLI UA once. A fully parsed fallback catalog is the
		// signal that the discovered UA is bad; if both fail (auth, network,
		// account entitlement), do not cool down the candidate release.
		fallbackModels, fallbackErr := fetchModels(CLIVersion)
		if fallbackErr == nil {
			versionfeed.ReportCatalogResult(channel, version, false)
			versionfeed.ReportCatalogResult(channel, CLIVersion, true)
			models, err = fallbackModels, nil
		} else {
			err = fallbackErr
		}
	}
	if err != nil {
		return nil, err
	}
	c.rememberCatalog(models)
	return models, nil
}

// catalogDegraded reports whether a discovered catalog dropped more than a
// fifth of the models the tested identity serves. Comparing ids instead of
// counts catches a same-size catalog that silently lost ids; a candidate that
// only adds models or drops one of ten is treated as a normal rollout.
func catalogDegraded(candidate, fallback []providers.ModelInfo) bool {
	if len(fallback) == 0 {
		return false
	}
	have := make(map[string]struct{}, len(candidate))
	for _, model := range candidate {
		have[strings.ToLower(strings.TrimSpace(model.NativeModel))] = struct{}{}
	}
	missing := 0
	for _, model := range fallback {
		if _, ok := have[strings.ToLower(strings.TrimSpace(model.NativeModel))]; !ok {
			missing++
		}
	}
	return missing*5 > len(fallback)
}

func parseProductConfig(body []byte) ([]providers.ModelInfo, error) {
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Models []catalogModelEntry `json:"models"`
			Agents []struct {
				Name   string   `json:"name"`
				Models []string `json:"models"`
			} `json:"agents"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("models parse: %s", catalogErrorBody(body))
	}
	if env.Code != 0 {
		return nil, fmt.Errorf("models envelope code=%d msg=%s", env.Code, env.Msg)
	}
	if env.Data.Models == nil {
		return nil, fmt.Errorf("workbuddy product config returned no models")
	}
	// IDE dropdown intersects product-config models with the CLI agent
	// allowlist from the same /v3/config payload. If agents are absent,
	// keep every enabled model. Do not invent public aliases.
	cliModels := map[string]struct{}{}
	for _, agent := range env.Data.Agents {
		if !isCLIAgent(agent.Name) {
			continue
		}
		for _, id := range agent.Models {
			cliModels[id] = struct{}{}
		}
	}
	filterCLI := len(cliModels) > 0
	var out []providers.ModelInfo
	for _, model := range env.Data.Models {
		if model.Disabled {
			continue
		}
		if filterCLI {
			if _, ok := cliModels[model.ID]; !ok {
				continue
			}
		}
		out = append(out, catalogModel(model))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("workbuddy product config returned no models")
	}
	return out, nil
}

func (c *Client) chatRequest(ctx context.Context, accountID string, credential Credential, req translate.ChatRequest) (*http.Request, providers.ResolvedChat, error) {
	caps := c.capsFor(req.Model)
	// Warm the live catalog before resolving the upstream model id and
	// reasoning caps. Catalog entries are authoritative; we do not invent
	// aliases when a requested id is missing.
	if (!c.hasCatalogEntry(req.Model) || len(caps.ReasoningOptions) == 0) && accountID != "" {
		_, _ = c.Models(ctx, accountID)
		caps = c.capsFor(req.Model)
	}
	// Typed sanitize + wire map (no Marshal→map). prepareBodyObj mutates the
	// same map; unknown top-level members still need ChatStreamRaw.
	req.Messages = translate.SanitizeChatMessages(req.Messages)
	body, err := chatRequestWireMap(req)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	body["model"] = c.upstreamModelID(req.Model)
	applyMaxOutputLimit(body, req, caps.MaxOutput)
	resolved := providers.ResolvedChat{ReasoningLevel: applyChatReasoning(body, req, "", caps)}
	if err := prepareBodyObj(ctx, body); err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	bridgeAnthropicCacheRetention(body, req)
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		credential.ChatBase()+pathChat, bytes.NewReader(payload))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	SetChatHeaders(httpReq.Header, credential, providers.ConversationFromContext(ctx))
	return httpReq, resolved, nil
}

func (c *Client) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	credential, err := c.resolvedCredential(ctx, accountID)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	httpReq, resolved, err := c.chatRequest(ctx, accountID, credential, req)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	resp, err := c.sendChat(ctx, accountID, credential, req, httpReq, nil)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	resp = providers.CollectedBody(resp, c.streamIdleTimeout)
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if readErr != nil {
		return providers.ChatOutcome{}, fmt.Errorf("read workbuddy stream: %w", readErr)
	}
	aggregate, err := Aggregate(bytes.NewReader(body))
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	outcome, err := outcomeFromAggregate(aggregate)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	outcome.ReasoningLevel = resolved.ReasoningLevel
	return outcome, nil
}

func (c *Client) ChatStream(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	credential, err := c.resolvedCredential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	httpReq, resolved, err := c.chatRequest(ctx, accountID, credential, req)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	resp, err := c.sendChat(ctx, accountID, credential, req, httpReq, nil)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	return rewriteChatStream(resp), resolved, nil
}

// ChatStreamRaw relays the client's OpenAI chat body. WorkBuddy speaks the
// same wire, but its upstream whitelist and WAF require prepareBodyObj
// normalization; that normalization intentionally preserves unknown members,
// so the raw body survives. Only model/stream and the reasoning field are
// replaced for this account.
func (c *Client) ChatStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	credential, err := c.resolvedCredential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	caps := c.capsFor(req.Model)
	if (!c.hasCatalogEntry(req.Model) || len(caps.ReasoningOptions) == 0) && accountID != "" {
		_, _ = c.Models(ctx, accountID)
		caps = c.capsFor(req.Model)
	}
	var body map[string]any
	raw, _ = translate.SanitizeOpenAIChatBody(raw)
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	model := strings.TrimSpace(options.Model)
	if model == "" {
		model = c.upstreamModelID(req.Model)
	}
	body["model"] = model
	body["stream"] = true
	applyMaxOutputLimit(body, req, caps.MaxOutput)
	resolved := providers.ResolvedChat{ReasoningLevel: applyChatReasoning(body, req, "", caps)}
	if err := prepareBodyObj(ctx, body); err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	bridgeAnthropicCacheRetention(body, req)
	prepared, err := json.Marshal(body)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	httpReq, err := c.newChatHTTPRequest(ctx, credential, prepared)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	refreshBuild := func(fresh Credential) (*http.Request, error) {
		return c.newChatHTTPRequest(ctx, fresh, prepared)
	}
	resp, err := c.sendChat(ctx, accountID, credential, req, httpReq, refreshBuild)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	return rewriteChatStream(resp), resolved, nil
}

func (c *Client) newChatHTTPRequest(ctx context.Context, credential Credential, payload []byte) (*http.Request, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		credential.ChatBase()+pathChat, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	SetChatHeaders(httpReq.Header, credential, providers.ConversationFromContext(ctx))
	return httpReq, nil
}

// sendChat performs one chat round trip and returns a 2xx response with an
// unread body. A 401 usually means the access token expired before its JWT
// clock said so: refresh the token once and retry on the same account. When
// refresh itself fails, only a real KindAuth / session-dead failure is
// surfaced as KindAuth (Refresh already Observe(login_required) there);
// transport / 5xx / other non-auth refresh failures return KindUnavailable
// so the pool applies short cooldown + failover without marking the account
// login_required. TLS certificate verification failures are deterministic
// configuration errors and are reported without retry.
func (c *Client) sendChat(ctx context.Context, accountID string, credential Credential, req translate.ChatRequest, httpReq *http.Request, rebuild func(Credential) (*http.Request, error)) (*http.Response, error) {
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, err
	}
	client.Timeout = 0
	refreshed := false
	for {
		// Fail over when the upstream accepts but never sends a response head
		// (see ttfb.go). Kept inside sendChat so the 401 refresh loop still runs.
		resp, err := providers.DoWithFirstByteTimeout(client, httpReq, resolveFirstByteTimeout())
		if err != nil {
			return nil, wrapTransportError(err)
		}
		if resp.StatusCode < 300 {
			return resp, nil
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || refreshed || credential.RefreshToken == "" {
			return nil, classifiedError(resp.StatusCode, body)
		}
		refreshed = true
		fresh, refreshErr := c.singleFlightRefresh(ctx, accountID, credential, true)
		if refreshErr != nil {
			if tlsErr := tlsVerifyError(refreshErr); tlsErr != nil {
				return nil, tlsErr
			}
			if refreshFailureIsAuth(refreshErr) {
				out := classifiedError(resp.StatusCode, body)
				if pe, ok := out.(*providers.Error); ok && pe.Kind == accounts.KindAuth {
					pe.Message = "token refresh after 401 failed; re-login required"
				}
				return nil, out
			}
			// Non-auth refresh failure (transport / 5xx / etc.): keep the
			// account out of login_required; pool short-cools via Unavailable.
			summary := refreshErr.Error()
			_ = c.store.Observe(ctx, accountID, credential.UID, "error", "token refresh after 401: "+summary, accounts.KindUnavailable)
			return nil, &providers.Error{
				Kind:    accounts.KindUnavailable,
				Status:  http.StatusBadGateway,
				Message: "token refresh after 401 unavailable: " + summary,
			}
		}
		credential = fresh
		if rebuild != nil {
			httpReq, err = rebuild(fresh)
		} else {
			httpReq, _, err = c.chatRequest(ctx, accountID, credential, req)
		}
		if err != nil {
			return nil, err
		}
	}
}

// tlsVerifyHint mirrors workbuddy2api-hub #441: certificate failures are a
// local trust-store problem (corporate proxy, HTTPS-decrypting VPN), not an
// account or transient network fault.
const tlsVerifyHint = "TLS certificate verification failed: the upstream certificate chain is not trusted by this host (corporate proxy / HTTPS-decrypting VPN?). Install the issuing root CA into the system trust store or set SSL_CERT_FILE, then retry."

// refreshFailureIsAuth reports whether a Refresh error is a real session-dead
// / KindAuth failure. Reuses Classify and the existing session-dead markers;
// Refresh already Observe(login_required) on that path. Non-auth failures
// (transport, 5xx, envelope) must not be upgraded to KindAuth in sendChat.
func refreshFailureIsAuth(err error) bool {
	if err == nil {
		return false
	}
	var pe *providers.Error
	if errors.As(err, &pe) && pe.Kind == accounts.KindAuth {
		return true
	}
	msg := err.Error()
	// Refresh returns "workbuddy session dead: re-login required" for Classify KindAuth.
	if strings.Contains(strings.ToLower(msg), "session dead") {
		return true
	}
	return Classify(0, msg).Kind == accounts.KindAuth
}

func tlsVerifyError(err error) error {
	if !providers.IsTLSVerifyError(err) {
		return nil
	}
	return &providers.Error{
		Kind:    accounts.KindUnavailable,
		Status:  http.StatusBadGateway,
		Code:    providers.CodeTLSVerifyFailed,
		Message: tlsVerifyHint + " (" + err.Error() + ")",
	}
}

func wrapTransportError(err error) error {
	if tlsErr := tlsVerifyError(err); tlsErr != nil {
		return tlsErr
	}
	return err
}

func outcomeFromAggregate(aggregate chatAggregate) (providers.ChatOutcome, error) {
	out := providers.ChatOutcome{
		Model:        aggregate.Model,
		Content:      aggregate.Content,
		Reasoning:    aggregate.Reasoning,
		ToolCalls:    aggregate.ToolCalls,
		FinishReason: aggregate.FinishReason,
	}
	if out.FinishReason == "" && len(out.ToolCalls) > 0 && string(out.ToolCalls) != "null" {
		out.FinishReason = "tool_calls"
	}
	if !aggregate.HasUsage || len(aggregate.Usage) == 0 {
		return out, nil
	}
	var usage struct {
		PromptTokens         int      `json:"prompt_tokens"`
		CompletionTokens     int      `json:"completion_tokens"`
		CacheReadTokens      *int     `json:"cache_read_tokens"`
		CacheWriteTokens     *int     `json:"cache_write_tokens"`
		PromptCacheHitTokens *int     `json:"prompt_cache_hit_tokens"`
		Credit               *float64 `json:"credit"`
		PromptDetails        struct {
			CachedTokens *int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	}
	if err := json.Unmarshal(aggregate.Usage, &usage); err != nil {
		return out, nil
	}
	// Pass-through: only label usage.source when upstream actually sent usage.
	out.UsageSource = "upstream"
	out.PromptTokens = usage.PromptTokens
	out.CompletionTokens = usage.CompletionTokens
	out.CacheReadTokens = usage.CacheReadTokens
	if out.CacheReadTokens == nil {
		out.CacheReadTokens = usage.PromptDetails.CachedTokens
	}
	if out.CacheReadTokens == nil {
		out.CacheReadTokens = usage.PromptCacheHitTokens
	}
	out.CacheWriteTokens = usage.CacheWriteTokens
	out.Credits = usage.Credit
	return out, nil
}

func classifiedError(status int, body []byte) error {
	classified := Classify(status, string(body))
	out := &providers.Error{Kind: classified.Kind, Status: classified.Status, Message: classified.Message}
	var env envelope
	if json.Unmarshal(body, &env) == nil && env.Code != 0 {
		out.Code = strconv.Itoa(env.Code)
	}
	if classified.Kind == accounts.KindRateLimit {
		if reset := parseQuotaReset(string(body), time.Now()); reset > 0 {
			out.RetryAfter = reset
		}
	}
	return out
}

var quotaResetPattern = regexp.MustCompile(`(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2}):(\d{2})`)

// parseQuotaReset extracts the absolute reset time WorkBuddy embeds in its
// usage-limit message, e.g.
//
//	{"code":6004,"msg":"您的使用量已超出频率限制，将在 2026-09-01 13:56:47 UTC+8 重置"}
//
// The timestamp is wall-clock local time (UTC+8 for the CN deployment), so it
// is interpreted in that fixed zone and converted to a remaining duration.
// Returns 0 when no reset time is present, leaving the caller's fallback.
func parseQuotaReset(body string, now time.Time) time.Duration {
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil || env.Code != rateLimitCode {
		return 0
	}
	match := quotaResetPattern.FindStringSubmatch(env.Msg)
	if match == nil {
		return 0
	}
	atoi := func(s string) int {
		n, err := strconv.Atoi(s)
		if err != nil {
			return -1
		}
		return n
	}
	year, month, day := atoi(match[1]), atoi(match[2]), atoi(match[3])
	hour, minute, second := atoi(match[4]), atoi(match[5]), atoi(match[6])
	// time.Date normalizes out-of-range values (month 13 becomes January of
	// the next year), so reject them explicitly instead of trusting the parse.
	if year < 0 || month < 1 || month > 12 || day < 1 || day > 31 {
		return 0
	}
	if hour > 23 || minute > 59 || second > 59 {
		return 0
	}
	resetAt := time.Date(year, time.Month(month), day, hour, minute, second, 0, quotaResetLocation)
	if resetAt.Day() != day || int(resetAt.Month()) != month || resetAt.Year() != year {
		return 0
	}
	remaining := resetAt.Sub(now)
	if remaining <= 0 {
		return 0
	}
	return remaining
}

// ClassifiedError is the historical WorkBuddy alias for providers.Error.
type ClassifiedError = providers.Error

// Classify maps WorkBuddy HTTP/error bodies onto the internal taxonomy.
func Classify(status int, body string) providers.ClassifiedError {
	body = providers.RedactUpstreamBody(body, 500)
	text := strings.ToLower(body)
	var env envelope
	hasEnvelope := json.Unmarshal([]byte(body), &env) == nil && env.Code != 0
	if hasEnvelope {
		if classified, ok := classifyEnvelopeError(status, env, body); ok {
			return classified
		}
	}
	modelTextMatches := strings.Contains(text, "service info not found") ||
		strings.Contains(text, "model unavailable. please switch models") ||
		strings.Contains(text, "当前模型不可用，请切换模型")
	if modelTextMatches {
		return providers.ClassifiedError{
			Kind: accounts.KindModelNotAvailable, Status: firstNonEmptyStatus(status, 400), Message: body,
		}
	}
	if accounts.IsPromptLimitText(body) {
		return providers.ClassifiedError{Kind: accounts.KindInvalidRequest, Status: 400, Message: body}
	}
	switch {
	case status == 402 || strings.Contains(text, "insufficient credit") ||
		strings.Contains(text, "quota exceeded") || strings.Contains(text, "积分不足") ||
		strings.Contains(text, "余额不足"):
		return providers.ClassifiedError{Kind: accounts.KindQuota, Status: 402, Message: body}
	case status == 401 || strings.Contains(text, sessionDeadText) ||
		strings.Contains(text, "session dead") ||
		strings.Contains(text, "invalid_grant") ||
		strings.Contains(text, "refresh token revoked") ||
		strings.Contains(text, "token is not valid") ||
		strings.Contains(text, fmt.Sprintf("%d", sessionDeadCode)):
		return providers.ClassifiedError{Kind: accounts.KindAuth, Status: 401, Message: "session dead; re-login required"}
	case status == 429 || strings.Contains(text, "soft_rate"):
		return providers.ClassifiedError{Kind: accounts.KindRateLimit, Status: 429, Message: body}
	case status == 404:
		return providers.ClassifiedError{Kind: accounts.KindUnavailable, Status: 404, Message: body}
	case status == 400 || accounts.IsPromptLimitText(body) || accounts.IsInvalidRequestText(body) || isMissingSystemPrompt(body) || isBrokenToolSequence(body):
		// Request-level rejection (content screening, malformed fields,
		// missing leading system message): retrying on another account
		// cannot help and the account is healthy.
		return providers.ClassifiedError{Kind: accounts.KindInvalidRequest, Status: firstNonEmptyStatus(status, 400), Message: body}
	case status >= 500:
		return providers.ClassifiedError{Kind: accounts.KindUnavailable, Status: status, Message: body}
	}
	if hasEnvelope {
		if env.Code == sessionDeadCode || strings.Contains(strings.ToLower(env.Msg), sessionDeadText) {
			return providers.ClassifiedError{Kind: accounts.KindAuth, Status: 401, Message: "session dead; re-login required"}
		}
		safeMsg := providers.RedactUpstreamBody(env.Msg, 500)
		if accounts.IsPromptLimitText(env.Msg) || accounts.IsInvalidRequestText(env.Msg) || isMissingSystemPrompt(env.Msg) || isBrokenToolSequence(env.Msg) || env.Code == missingSystemPromptCode || env.Code == toolCallSequenceCode {
			return providers.ClassifiedError{Kind: accounts.KindInvalidRequest, Status: firstNonEmptyStatus(status, 400), Message: safeMsg}
		}
		return providers.ClassifiedError{Kind: accounts.KindUnavailable, Status: 502, Message: safeMsg}
	}
	return providers.ClassifiedError{}
}

func classifyEnvelopeError(status int, env envelope, body string) (providers.ClassifiedError, bool) {
	message := providers.RedactUpstreamBody(env.Msg, 500)
	if strings.TrimSpace(message) == "" {
		message = body
	}
	switch env.Code {
	case modelUnavailableCode:
		return providers.ClassifiedError{
			Kind: accounts.KindModelNotAvailable, Status: firstNonEmptyStatus(status, 400), Message: message,
		}, true
	case sessionDeadCode:
		return providers.ClassifiedError{
			Kind: accounts.KindAuth, Status: http.StatusUnauthorized, Message: message,
		}, true
	case rateLimitCode:
		return providers.ClassifiedError{
			Kind: accounts.KindRateLimit, Status: http.StatusTooManyRequests, Message: message,
		}, true
	case genericBadRequestCode, missingSystemPromptCode, toolCallSequenceCode, sensitiveContentCodeCN, sensitiveContentCodeEN:
		return providers.ClassifiedError{
			Kind: accounts.KindInvalidRequest, Status: firstNonEmptyStatus(status, http.StatusBadRequest), Message: message,
		}, true
	default:
		return providers.ClassifiedError{}, false
	}
}

func firstNonEmptyStatus(status, fallback int) int {
	if status >= 400 {
		return status
	}
	return fallback
}

func isMissingSystemPrompt(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, missingSystemPromptText) ||
		strings.Contains(lower, fmt.Sprintf("%d", missingSystemPromptCode))
}

func isBrokenToolSequence(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, toolCallSequenceText) ||
		strings.Contains(lower, "tool_call_sequence_broken") ||
		strings.Contains(lower, fmt.Sprintf("%d", toolCallSequenceCode))
}

func catalogErrorBody(body []byte) string {
	text := strings.TrimSpace(string(body))
	if text == "" {
		return ""
	}
	if strings.Contains(strings.ToLower(text), "<html") || strings.Contains(strings.ToLower(text), "<!doctype") {
		lower := strings.ToLower(text)
		switch {
		case strings.Contains(lower, "502"), strings.Contains(lower, "bad gateway"):
			return "upstream html error page (bad gateway)"
		case strings.Contains(lower, "500"), strings.Contains(lower, "internal server error"):
			return "upstream html error page (internal server error)"
		case strings.Contains(lower, "openid-connect"), strings.Contains(lower, "auth/realms"):
			return "upstream html login redirect"
		default:
			return "upstream html error page"
		}
	}
	if len(text) > 240 {
		return text[:240]
	}
	return text
}

// Probe reports whether the stored credential is usable. There is no WASM hot
// state; Hot mirrors Ready so the accounts console can treat signed-in accounts
// as available without probing a child-process /health URL.
//
// Local expiry cannot see an upstream revocation, so a credential that still
// looks ready is checked with the billing read Quota already uses. Probe does
// not refresh: a refresh rotates the refresh token. Boot and console refresh
// are the callers, not the 30s worker tick, so each call is one read.
// A finished non-auth failure stays ready. A billing blip must not demand
// re-login. A read that does not finish returns ErrProbeIncomplete so refresh
// does not clear login_required. LastError on a dead session is the auth message
// Classify maps back to KindAuth, which refresh persists as login_required.
func (c *Client) Probe(ctx context.Context, accountID string) (providers.AccountHealth, error) {
	credential, err := c.resolvedCredential(ctx, accountID)
	if err != nil {
		return providers.AccountHealth{LastError: err.Error()}, nil
	}
	if !credential.Ready() {
		msg := "workbuddy credential incomplete; re-login required"
		return providers.AccountHealth{UID: credential.UID, LastError: msg}, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, probeBillingTimeout)
	defer cancel()
	body, status, err := c.fetchUserResource(readCtx, accountID, credential)
	if err != nil {
		// A deadline or cancel did not check the session. Reporting ready
		// would clear a login_required the previous check stored.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return providers.AccountHealth{UID: credential.UID}, providers.ErrProbeIncomplete
		}
		return providers.AccountHealth{Ready: true, Hot: true, UID: credential.UID}, nil
	}
	if sessionRevoked(status, body) {
		return providers.AccountHealth{UID: credential.UID, LastError: "session dead; re-login required"}, nil
	}
	return providers.AccountHealth{
		Ready: true,
		Hot:   true,
		UID:   credential.UID,
	}, nil
}

// sessionRevoked reports an upstream auth failure. A 2xx body is judged by its
// envelope code and message, not by scanning the whole JSON: a live balance
// can contain the session-dead code as digits.
func sessionRevoked(status int, body []byte) bool {
	if status >= 300 {
		return Classify(status, string(body)).Kind == accounts.KindAuth
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return false
	}
	if env.Code == sessionDeadCode {
		return true
	}
	msg := strings.ToLower(strings.TrimSpace(env.Msg))
	return strings.Contains(msg, strings.ToLower(sessionDeadText)) ||
		strings.Contains(msg, "session dead") ||
		strings.Contains(msg, "invalid_grant") ||
		strings.Contains(msg, "refresh token revoked") ||
		strings.Contains(msg, "token is not valid")
}

// Quota fetches remaining credits from the billing meter API.
// Failures return an error for the caller to ignore without flipping readiness.
func (c *Client) Quota(ctx context.Context, accountID string) (*providers.QuotaInfo, error) {
	credential, err := c.resolvedCredential(ctx, accountID)
	if err != nil {
		return nil, err
	}
	remain, used, total, packages, err := c.UserResource(ctx, accountID, credential)
	if err != nil {
		return nil, err
	}
	// Remain/used/total come from the billing packs. A pack that reports a
	// size but no used count fills used from size-remain, and an account
	// TotalDosage larger than the pack sum raises the total. An empty pack
	// list stays zero: inventing a total there would mark the account
	// exceeded and pull it out of paid routing.
	percentage := 0.0
	if total > 0 {
		percentage = (float64(used) / float64(total)) * 100
		if percentage < 0 {
			percentage = 0
		}
		if percentage > 100 {
			percentage = 100
		}
	}
	expiresAt, expiringRemain := soonestExpiry(packages)
	return &providers.QuotaInfo{
		Used:           float64(used),
		Total:          float64(total),
		Remaining:      float64(remain),
		Percentage:     percentage,
		Unit:           "credits",
		Exceeded:       total > 0 && remain <= 0,
		FetchedAt:      time.Now().UTC().Format(time.RFC3339),
		ProviderID:     "workbuddy",
		ExpiresAt:      expiresAt,
		ExpiringRemain: expiringRemain,
		Packages:       packages,
	}, nil
}

// AlreadyCheckedInError is a check-in-only miss. Callers should still refresh
// credits and must not write chat cooldown.
type AlreadyCheckedInError struct {
	Msg string
}

func (e AlreadyCheckedInError) Error() string {
	if strings.TrimSpace(e.Msg) == "" {
		return "workbuddy already checked in"
	}
	return e.Msg
}

func (AlreadyCheckedInError) AlreadyCheckedIn() bool { return true }

// DailyCheckin claims the upstream daily credit grant. Body is literal {}.
// Business "already checked in" returns AlreadyCheckedInError; session-dead is
// logged only here and does not Observe(auth) — keepalive owns that path.
func (c *Client) DailyCheckin(ctx context.Context, accountID string) (string, error) {
	credential, err := c.resolvedCredential(ctx, accountID)
	if err != nil {
		return "", err
	}
	var body []byte
	var status int
	for attempt := 0; ; attempt++ {
		body, status, err = c.do(ctx, accountID, http.MethodPost, credential.BillingBase()+pathDailyCheckin, []byte("{}"),
			func(h http.Header) { SetBillingHeaders(h, credential) })
		if !retryDailyCheckin(ctx, err, status, body, attempt) {
			break
		}
	}
	text := strings.TrimSpace(string(body))
	classified := Classify(status, text)
	if classified.Kind == accounts.KindAuth {
		return "", fmt.Errorf("workbuddy checkin session dead: re-login required")
	}
	if msg, ok := alreadyCheckedInMessage(status, body); ok {
		return msg, AlreadyCheckedInError{Msg: msg}
	}
	if status >= 300 {
		return "", fmt.Errorf("checkin status=%d: %s", status, text)
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return "", fmt.Errorf("checkin parse: %w", err)
	}
	msg := strings.TrimSpace(env.Msg)
	if env.Code != 0 {
		if msg == "" {
			msg = fmt.Sprintf("checkin code=%d", env.Code)
		}
		return msg, fmt.Errorf("checkin code=%d msg=%s", env.Code, msg)
	}
	if msg == "" {
		msg = "ok"
	}
	return msg, nil
}

func alreadyCheckedInMessage(status int, body []byte) (string, bool) {
	var env envelope
	msg := ""
	if json.Unmarshal(body, &env) == nil {
		msg = strings.TrimSpace(env.Msg)
		if env.Code == 0 && status < 300 {
			return "", false
		}
	}
	if msg == "" {
		msg = strings.TrimSpace(string(body))
	}
	lower := strings.ToLower(msg)
	if strings.Contains(msg, "已签到") || (strings.Contains(lower, "already") && strings.Contains(lower, "check")) {
		return msg, true
	}
	return "", false
}

func retryDailyCheckin(ctx context.Context, err error, status int, body []byte, attempt int) bool {
	requestProcessing := status == http.StatusTooManyRequests && checkinRequestProcessing(body)
	delays := dailyCheckinRetryDelays
	if requestProcessing {
		delays = dailyCheckinProcessingRetryDelays
	}
	if attempt >= len(delays) || ctx.Err() != nil {
		return false
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return false
		}
	} else if status < http.StatusInternalServerError && !requestProcessing {
		return false
	}
	timer := time.NewTimer(delays[attempt])
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func checkinRequestProcessing(body []byte) bool {
	var env envelope
	message := strings.TrimSpace(string(body))
	if json.Unmarshal(body, &env) == nil && strings.TrimSpace(env.Msg) != "" {
		message = strings.TrimSpace(env.Msg)
	}
	lower := strings.ToLower(message)
	return strings.Contains(message, "请求处理中") ||
		strings.Contains(lower, "request is being processed") ||
		strings.Contains(lower, "request processing")
}

// Keepalive forces a token refresh for the account. Session-dead uses the
// existing Refresh Observe(auth) path.
func (c *Client) Keepalive(ctx context.Context, accountID string) error {
	credential, err := c.loadCredential(ctx, accountID)
	if err != nil {
		return err
	}
	_, err = c.singleFlightRefresh(ctx, accountID, credential, true)
	return err
}

// UserResource aggregates package remain/used/total from get-user-resource.
// packages carries the per-pack expiry detail parsed from CycleEndTime.
func (c *Client) UserResource(ctx context.Context, accountID string, credential Credential) (remain, used, total int64, packages []providers.QuotaPackage, err error) {
	body, status, err := c.fetchUserResource(ctx, accountID, credential)
	if err != nil {
		return 0, 0, 0, nil, err
	}
	if status >= 300 {
		return 0, 0, 0, nil, fmt.Errorf("user-resource status=%d: %s", status, strings.TrimSpace(string(body)))
	}
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Response struct {
				Data struct {
					TotalDosage int64             `json:"TotalDosage"`
					Accounts    []resourcePackage `json:"Accounts"`
				} `json:"Data"`
			} `json:"Response"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return 0, 0, 0, nil, fmt.Errorf("user-resource parse: %w", err)
	}
	if env.Code != 0 {
		return 0, 0, 0, nil, fmt.Errorf("user-resource code=%d msg=%s", env.Code, env.Msg)
	}
	remain, used, total = aggregateUserResource(env.Data.Response.Data.Accounts, env.Data.Response.Data.TotalDosage)
	packages = quotaPackages(env.Data.Response.Data.Accounts)
	// These packs are account-wide only for a personal identity. Enterprise
	// resources may belong to a shared pool or an unselected payer, and a full
	// page may hide additional packs; either case leaves FEFO scope unknown.
	if credential.EnterpriseID != "" || len(env.Data.Response.Data.Accounts) >= 100 {
		for i := range packages {
			packages[i].Scope = ""
		}
	}
	return remain, used, total, packages, nil
}

// fetchUserResource is the authenticated billing read shared by Quota and Probe.
func (c *Client) fetchUserResource(ctx context.Context, accountID string, credential Credential) ([]byte, int, error) {
	if body, status, ok := c.cachedUserResource(accountID, credential.AccessToken); ok {
		return body, status, nil
	}
	generation := c.userResourceGeneration(accountID, credential.AccessToken)
	now := time.Now().In(cycleEndTimeZone)
	payload, err := json.Marshal(map[string]any{
		"PageNumber":               1,
		"PageSize":                 100,
		"ProductCode":              "p_tcaca",
		"Status":                   []int{0, 3},
		"PackageEndTimeRangeBegin": now.Format("2006-01-02 15:04:05"),
		"PackageEndTimeRangeEnd":   now.Add(365 * 101 * 24 * time.Hour).Format("2006-01-02 15:04:05"),
	})
	if err != nil {
		return nil, 0, err
	}
	body, status, err := c.do(ctx, accountID, http.MethodPost, credential.BillingBase()+pathUserResource, payload,
		func(h http.Header) { SetBillingHeaders(h, credential) })
	if err != nil {
		return nil, status, err
	}
	// Keep error responses out of the cache so a short upstream blip does not
	// stick to the next quota read.
	if status < http.StatusMultipleChoices {
		c.rememberUserResourceAtGeneration(accountID, credential.AccessToken, body, status, generation)
	}
	return body, status, nil
}

func userResourceCacheKey(accountID, accessToken string) string {
	return accountID + "\x00" + accessToken
}

func (c *Client) cachedUserResource(accountID, accessToken string) ([]byte, int, bool) {
	if c == nil {
		return nil, 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := userResourceCacheKey(accountID, accessToken)
	hit, ok := c.resourceCache[key]
	if !ok {
		return nil, 0, false
	}
	if time.Since(hit.at) >= userResourceCacheTTL {
		delete(c.resourceCache, key)
		return nil, 0, false
	}
	return append([]byte(nil), hit.body...), hit.status, true
}

func (c *Client) invalidateUserResource(accountID, accessToken string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	key := userResourceCacheKey(accountID, accessToken)
	delete(c.resourceCache, key)
	if c.resourceGeneration == nil {
		c.resourceGeneration = map[string]uint64{}
	}
	c.resourceGeneration[key]++
	c.mu.Unlock()
}

func (c *Client) rememberUserResource(accountID, accessToken string, body []byte, status int) {
	c.rememberUserResourceAtGeneration(accountID, accessToken, body, status, c.userResourceGeneration(accountID, accessToken))
}

func (c *Client) userResourceGeneration(accountID, accessToken string) uint64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.resourceGeneration[userResourceCacheKey(accountID, accessToken)]
}

func (c *Client) rememberUserResourceAtGeneration(accountID, accessToken string, body []byte, status int, generation uint64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := userResourceCacheKey(accountID, accessToken)
	if c.resourceGeneration[key] != generation {
		return
	}
	if c.resourceCache == nil {
		c.resourceCache = map[string]userResourceHit{}
	}
	now := time.Now()
	// Tokens rotate on login. Clear every expired key on write so a
	// long-running process does not keep one dead body per rotated token.
	for key, hit := range c.resourceCache {
		if now.Sub(hit.at) >= userResourceCacheTTL {
			delete(c.resourceCache, key)
		}
	}
	c.resourceCache[key] = userResourceHit{
		body:   append([]byte(nil), body...),
		status: status,
		at:     now,
	}
}

type resourcePackage struct {
	CapacityRemain      int64  `json:"CapacityRemain"`
	CapacityUsed        int64  `json:"CapacityUsed"`
	CapacitySize        int64  `json:"CapacitySize"`
	CycleCapacityRemain int64  `json:"CycleCapacityRemain"`
	CycleCapacityUsed   int64  `json:"CycleCapacityUsed"`
	CycleCapacitySize   int64  `json:"CycleCapacitySize"`
	CycleEndTime        string `json:"CycleEndTime"`
}

// cycleEndTimeZone is the UTC+8 wall clock the upstream billing API uses for
// CycleEndTime ("2006-01-02 15:04:05").
var cycleEndTimeZone = time.FixedZone("UTC+8", 8*60*60)

// quotaPackages converts raw packs into per-pack expiry detail for the
// console. A pack with no parseable CycleEndTime keeps EndsAt zero.
//
// The request above filters ProductCode=p_tcaca and live statuses, so every
// returned pack is a personal credit pack. The scope declaration is cleared by
// UserResource for enterprise identities and incomplete pages.
func quotaPackages(packages []resourcePackage) []providers.QuotaPackage {
	out := make([]providers.QuotaPackage, 0, len(packages))
	for _, pkg := range packages {
		remain, used, size := packageRemainUsed(pkg)
		entry := providers.QuotaPackage{
			Remain: float64(remain),
			Used:   float64(used),
			Size:   float64(size),
			Unit:   "credits",
			Scope:  accounts.QuotaPackageScopeAccountFEFO,
		}
		if trimmed := strings.TrimSpace(pkg.CycleEndTime); trimmed != "" {
			if parsed, err := time.ParseInLocation("2006-01-02 15:04:05", trimmed, cycleEndTimeZone); err == nil {
				entry.EndsAt = parsed.Unix()
				entry.EndTime = trimmed
			}
		}
		out = append(out, entry)
	}
	return out
}

// soonestExpiry returns the earliest future expiry of a positive balance and
// the remaining amount that expires at that time. Depleted and already-expired
// packages must not keep advertising a stale date after the cached snapshot has
// outlived the package.
func soonestExpiry(packages []providers.QuotaPackage) (expiresAt int64, expiringRemain float64) {
	return soonestExpiryAt(packages, time.Now().Unix())
}

func soonestExpiryAt(packages []providers.QuotaPackage, nowUnix int64) (expiresAt int64, expiringRemain float64) {
	for _, pkg := range packages {
		if pkg.EndsAt <= 0 || pkg.EndsAt <= nowUnix || !(pkg.Remain > 0) {
			continue
		}
		if expiresAt == 0 || pkg.EndsAt < expiresAt {
			expiresAt = pkg.EndsAt
			expiringRemain = pkg.Remain
		} else if pkg.EndsAt == expiresAt {
			expiringRemain += pkg.Remain
		}
	}
	return expiresAt, expiringRemain
}

func packageRemainUsed(pkg resourcePackage) (remain, used, size int64) {
	if pkg.CycleCapacitySize > 0 {
		remain = pkg.CycleCapacityRemain
		size = pkg.CycleCapacitySize
		if remain < 0 {
			remain = 0
		}
		if remain > size {
			remain = size
		}
		used = size - remain
		if pkg.CycleCapacityUsed > used {
			used = pkg.CycleCapacityUsed
			if size >= used {
				remain = size - used
			}
		}
		return remain, used, size
	}
	if pkg.CycleCapacityRemain > 0 || pkg.CycleCapacityUsed > 0 {
		remain = pkg.CycleCapacityRemain
		used = pkg.CycleCapacityUsed
		size = pkg.CycleCapacitySize
		if remain < 0 {
			remain = 0
		}
		return remain, used, size
	}
	remain = pkg.CapacityRemain
	used = pkg.CapacityUsed
	size = pkg.CapacitySize
	if remain < 0 {
		remain = 0
	}
	if used == 0 && size > remain {
		used = size - remain
	}
	return remain, used, size
}

// aggregateUserResource reduces the upstream pack list into the account-wide
// remain/used/size. A sized pack with no used count fills used from
// size-remain. When the account-level TotalDosage is larger than the pack
// sum, it raises the total and the used count follows. An empty pack list
// stays zero: a total with nothing behind it would mark the account exceeded.
func aggregateUserResource(packages []resourcePackage, totalDosage int64) (remain, used, size int64) {
	for _, pkg := range packages {
		r, u, s := packageRemainUsed(pkg)
		remain += r
		used += u
		size += s
	}
	if size <= 0 {
		// No sized pack came back. Raising the total from TotalDosage alone
		// would persist a zero balance and pull the account out of paid routing.
		return 0, 0, 0
	}
	if derived := size - remain; derived > used {
		used = derived
	}
	if totalDosage > size {
		size = totalDosage
		if derived := size - remain; derived > used {
			used = derived
		}
	}
	return remain, used, size
}

// Adapter returns the provider capability bundle for registration.
func (c *Client) Adapter() providers.Adapter {
	return providers.Adapter{
		ID:              "workbuddy",
		Credential:      credentialCodec{},
		Login:           c,
		Chat:            c,
		Models:          c,
		Classifier:      classifier{},
		Prober:          c,
		Checkin:         c,
		CheckinStatus:   c,
		UpstreamDialect: providers.DialectOpenAIChat,
		NativeEntries:   []providers.NativeEntry{providers.NativeEntryChat},
		NativeChat:      c,
	}
}

type credentialCodec struct{}

func (credentialCodec) Validate(payload []byte) error { return ValidateCredential(payload) }

type classifier struct{}

func (classifier) Classify(status int, body string) providers.ClassifiedError {
	return Classify(status, body)
}

func (c *Client) hasCatalogEntry(model string) bool {
	model = strings.TrimSpace(model)
	if model == "" || c == nil {
		return false
	}
	canonical := accounts.CanonicalModelID(model)
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.catalog[model]; ok {
		return true
	}
	_, ok := c.catalog[canonical]
	return ok
}

// upstreamModelID returns the catalog NativeModel when the request model is a
// known catalog entry; otherwise it sends the request model unchanged. There
// is no hardcoded id rewrite table.
func (c *Client) upstreamModelID(model string) string {
	canonical := accounts.CanonicalModelID(model)
	if c != nil {
		c.mu.Lock()
		info, ok := c.catalog[model]
		if !ok {
			info, ok = c.catalog[canonical]
		}
		c.mu.Unlock()
		if ok && strings.TrimSpace(info.NativeModel) != "" {
			return info.NativeModel
		}
	}
	return model
}
