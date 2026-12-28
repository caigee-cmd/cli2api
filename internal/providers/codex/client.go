package codex

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/core/transport"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// Store is the persistence surface the adapter needs.
type Store interface {
	Get(ctx context.Context, id string) (accounts.Account, error)
	LoadCredentialPayload(ctx context.Context, accountID string) (string, []byte, error)
	SaveCredentialPayload(ctx context.Context, accountID, format string, payload []byte) error
	Observe(ctx context.Context, id, remoteUID, status, lastError, lastKind string) error
}

// SecretReader is optional; missing it means no global proxy and the Codex
// login method stays on the CLI OAuth path.
type SecretReader interface {
	GetSecret(context.Context, string) (string, bool, error)
}

type loginPending struct {
	state        string
	codeVerifier string
	nonce        string
	deviceID     string
	method       string
	createdAt    time.Time
	done         bool
	failed       bool
	message      string
	credential   Credential
}

func codexLoginMethodSecret(accountID string) string {
	return "codex_login_method:" + strings.TrimSpace(accountID)
}

type Client struct {
	store Store
	http  *http.Client

	mu            sync.Mutex
	pending       map[string]*loginPending
	pendingStates map[string]string // oauth state → accountID
	listener      net.Listener
	refresh       map[string]*refreshCall
	quotaCache    map[string]*providers.QuotaInfo
	// streamIdleTimeout bounds silence while ChatNonStream collects the
	// Responses stream. Zero resolves CLI2API_STREAM_IDLE_MS at use time.
	streamIdleTimeout time.Duration
}

// refreshCall singleflights token refresh by account so concurrent requests
// share one round-trip (OpenAI rotates refresh tokens; a second exchange with
// the same token returns refresh_token_reused).
type refreshCall struct {
	done chan struct{}
	cred Credential
	err  error
}

func NewClient(store Store) *Client {
	return &Client{
		store: store,
		http: providers.NewHTTPClientWithRedirect(120*time.Second, func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}),
		pending:           map[string]*loginPending{},
		pendingStates:     map[string]string{},
		refresh:           map[string]*refreshCall{},
		streamIdleTimeout: providers.ResolveStreamIdleTimeout(),
	}
}

func (c *Client) loginMethod(ctx context.Context, accountID string) string {
	store, ok := c.store.(SecretReader)
	if !ok {
		return AuthMethodCLI
	}
	value, found, err := store.GetSecret(ctx, codexLoginMethodSecret(accountID))
	if err != nil || !found {
		return AuthMethodCLI
	}
	return normalizeAuthMethod(value)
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

// ---------------------------------------------------------------------------
// Login
// ---------------------------------------------------------------------------

func (c *Client) StartLogin(ctx context.Context, accountID string) (providers.LoginSession, error) {
	if err := c.ensureCallback(); err != nil {
		return providers.LoginSession{}, err
	}
	return c.startLogin(ctx, accountID)
}

func (c *Client) startLogin(ctx context.Context, accountID string) (providers.LoginSession, error) {
	method := c.loginMethod(ctx, accountID)
	state := randomHex(16)
	verifier, challenge, err := pkcePair()
	if err != nil {
		return providers.LoginSession{}, err
	}
	pending := &loginPending{
		state:        state,
		codeVerifier: verifier,
		method:       method,
		createdAt:    time.Now(),
	}
	authURL := AuthURL
	params := url.Values{
		"client_id":                  {ClientID},
		"response_type":              {"code"},
		"redirect_uri":               {redirectURI},
		"scope":                      {Scope},
		"state":                      {state},
		"code_challenge":             {challenge},
		"code_challenge_method":      {"S256"},
		"prompt":                     {"login"},
		"id_token_add_organizations": {"true"},
		"codex_cli_simplified_flow":  {"true"},
	}
	if method == AuthMethodChatGPT {
		pending.nonce = randomHex(16)
		pending.deviceID = randomUUID()
		authURL = SIWCAuthorizeURL
		params = url.Values{
			"client_id":             {SIWCDynamicClient},
			"agent_name_hint":       {SIWCAgentName},
			"ext_agent_host_id":     {"urn:uuid:" + pending.deviceID},
			"response_type":         {"code"},
			"redirect_uri":          {SIWCRedirectURI},
			"resource":              {SIWCResource},
			"scope":                 {SIWCScope},
			"state":                 {state},
			"code_challenge":        {challenge},
			"code_challenge_method": {"S256"},
			"nonce":                 {pending.nonce},
		}
	}
	c.mu.Lock()
	c.pending[accountID] = pending
	c.pendingStates[state] = accountID
	c.mu.Unlock()
	return providers.LoginSession{
		AuthURL: authURL + "?" + params.Encode(),
		State:   state,
	}, nil
}

func (c *Client) PollLogin(ctx context.Context, accountID string) (bool, string, error) {
	c.mu.Lock()
	pending := c.pending[accountID]
	c.mu.Unlock()
	if pending == nil {
		return false, "", fmt.Errorf("login not started for account %s", accountID)
	}
	if time.Since(pending.createdAt) > loginPendingTTL {
		c.mu.Lock()
		delete(c.pending, accountID)
		delete(c.pendingStates, pending.state)
		c.mu.Unlock()
		return false, "", fmt.Errorf("login expired; start again")
	}
	c.mu.Lock()
	done, failed, message := pending.done, pending.failed, pending.message
	credential := pending.credential
	state := pending.state
	c.mu.Unlock()
	if failed {
		return false, "", fmt.Errorf("%s", firstNonEmpty(message, "login failed"))
	}
	if !done {
		return false, firstNonEmpty(message, "waiting for authorization"), nil
	}
	payload, err := credential.Encode()
	if err != nil {
		return false, "", err
	}
	if err := c.store.SaveCredentialPayload(ctx, accountID, CredentialFormat, payload); err != nil {
		return false, "", err
	}
	_ = c.store.Observe(ctx, accountID, credential.AccountID, "ready", "", "")
	c.mu.Lock()
	delete(c.pending, accountID)
	delete(c.pendingStates, state)
	c.mu.Unlock()
	return true, "login complete", nil
}

// CompleteLogin handles a callback URL pasted by the user when the automatic
// loopback cannot reach this process.
func (c *Client) CompleteLogin(ctx context.Context, accountID, callbackURL string) error {
	parsed, err := url.Parse(strings.TrimSpace(callbackURL))
	if err != nil {
		return fmt.Errorf("parse callback url: %w", err)
	}
	query := parsed.Query()
	code := query.Get("code")
	if code == "" {
		return fmt.Errorf("callback url missing code")
	}
	state := query.Get("state")
	c.mu.Lock()
	// Prefer the pending entry whose verifier minted this code: when the
	// callback carries a state, the account slot may have been replaced by a
	// newer login, so look the entry up by state instead of by accountID.
	var pending *loginPending
	pendingAccount := accountID
	if state != "" {
		if owner, ok := c.pendingStates[state]; ok {
			pending = c.pending[owner]
			pendingAccount = owner
		}
	}
	if pending == nil {
		pending = c.pending[accountID]
	}
	c.mu.Unlock()
	verifier := ""
	if pending != nil {
		verifier = pending.codeVerifier
	}
	credential, err := c.exchangeCode(ctx, accountID, code, verifier, query.Get("client_id"), pending)
	if err != nil {
		return err
	}
	return c.persistCredential(ctx, pendingAccount, credential, state)
}

// ensureCallback binds the fixed loopback listener OpenAI's OAuth client
// redirects to. The port is part of the registered redirect_uri and cannot
// change; a second listener on it would fail, so it is created once.
func (c *Client) ensureCallback() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.listener != nil {
		return nil
	}
	ln, err := net.Listen("tcp", LoopbackAddr)
	if err != nil {
		return fmt.Errorf("codex callback listen %s: %w", LoopbackAddr, err)
	}
	c.listener = ln
	auth.ServeLoopback(ln, pathCallback, "Codex", c.acceptCallback)
	return nil
}

func (c *Client) acceptCallback(ctx context.Context, rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	query := parsed.Query()
	if errText := query.Get("error"); errText != "" {
		desc := query.Get("error_description")
		c.markPendingFailed(query.Get("state"), firstNonEmpty(desc, errText))
		return fmt.Errorf("%s", firstNonEmpty(desc, errText))
	}
	code := query.Get("code")
	state := query.Get("state")
	if code == "" {
		return fmt.Errorf("callback missing code")
	}
	c.mu.Lock()
	accountID := c.pendingStates[state]
	pending := c.pending[accountID]
	c.mu.Unlock()
	if pending == nil {
		return fmt.Errorf("no pending login for state")
	}
	credential, err := c.exchangeCode(ctx, accountID, code, pending.codeVerifier, query.Get("client_id"), pending)
	if err != nil {
		c.markPendingFailed(state, err.Error())
		return err
	}
	c.mu.Lock()
	pending.credential = credential
	pending.done = true
	pending.message = "authorization received"
	c.mu.Unlock()
	return nil
}

func (c *Client) markPendingFailed(state, message string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if accountID, ok := c.pendingStates[state]; ok {
		if pending := c.pending[accountID]; pending != nil {
			pending.failed = true
			pending.message = message
		}
	}
}

func (c *Client) persistCredential(ctx context.Context, accountID string, credential Credential, state string) error {
	payload, err := credential.Encode()
	if err != nil {
		return err
	}
	if err := c.store.SaveCredentialPayload(ctx, accountID, CredentialFormat, payload); err != nil {
		return err
	}
	_ = c.store.Observe(ctx, accountID, credential.AccountID, "ready", "", "")
	c.mu.Lock()
	delete(c.pending, accountID)
	if state != "" {
		delete(c.pendingStates, state)
	}
	c.mu.Unlock()
	return nil
}

// exchangeCode swaps the authorization code for tokens. Sign in with ChatGPT
// uses the client id the callback just issued; the CLI flow keeps the
// registered public client.
func (c *Client) exchangeCode(ctx context.Context, accountID, code, verifier, issuedClientID string, pending *loginPending) (Credential, error) {
	method := AuthMethodCLI
	deviceID := ""
	if pending != nil {
		method = normalizeAuthMethod(pending.method)
		deviceID = pending.deviceID
	}
	tokenURL := TokenURL
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {ClientID},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	}
	if method == AuthMethodChatGPT {
		issuedClientID = strings.TrimSpace(issuedClientID)
		if issuedClientID == "" {
			return Credential{}, fmt.Errorf("chatgpt login callback missing issued client_id")
		}
		tokenURL = SIWCTokenURL
		form = url.Values{
			"grant_type":    {"authorization_code"},
			"client_id":     {issuedClientID},
			"code":          {code},
			"code_verifier": {verifier},
			"redirect_uri":  {SIWCRedirectURI},
			"resource":      {SIWCResource},
		}
	}
	payload, status, err := c.do(ctx, accountID, http.MethodPost, tokenURL, []byte(form.Encode()), func(h http.Header) {
		h.Set("Content-Type", "application/x-www-form-urlencoded")
		h.Set("Accept", "application/json")
	})
	if err != nil {
		return Credential{}, err
	}
	if status != http.StatusOK {
		return Credential{}, fmt.Errorf("token exchange failed with status %d: %s", status, strings.TrimSpace(string(payload)))
	}
	credential, err := parseTokenResponse(payload)
	if err != nil {
		return Credential{}, err
	}
	credential.AuthMethod = method
	if method == AuthMethodChatGPT {
		if err := requireSIWCGrant(payload); err != nil {
			return Credential{}, err
		}
		credential.ClientID = strings.TrimSpace(issuedClientID)
		credential.DeviceID = deviceID
	}
	return credential, nil
}

// parseTokenResponse decodes the OAuth token endpoint response and pulls
// account_id/email out of the id_token JWT.
func parseTokenResponse(payload []byte) (Credential, error) {
	var tok struct {
		IDToken      string `json:"id_token"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(payload, &tok); err != nil {
		return Credential{}, fmt.Errorf("token response parse: %w", err)
	}
	if tok.AccessToken == "" {
		return Credential{}, fmt.Errorf("token response missing access_token")
	}
	credential := Credential{
		IDToken:      tok.IDToken,
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		LastRefresh:  time.Now().UTC().Format(time.RFC3339),
	}
	if tok.ExpiresIn > 0 {
		credential.ExpiresAt = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second).Unix()
	}
	applyJWTIdentity(&credential, tok.IDToken)
	return credential, nil
}

func requireSIWCGrant(payload []byte) error {
	var token struct {
		Scope string `json:"scope"`
	}
	if json.Unmarshal(payload, &token) != nil {
		return fmt.Errorf("chatgpt token response is not json")
	}
	if !slices.Contains(strings.Fields(token.Scope), SIWCDirectScope) {
		return fmt.Errorf("chatgpt login did not grant %s", SIWCDirectScope)
	}
	return nil
}

func randomUUID() string {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(raw)
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}

// applyJWTIdentity fills AccountID and Email from an id_token. OpenAI puts
// the ChatGPT account id under https://api.openai.com/auth.chatgpt_account_id,
// not a top-level account_id. Free accounts only carry the nested claim, so
// reading the top-level field alone leaves AccountID empty and the console
// treats a usable login as incomplete.
func applyJWTIdentity(credential *Credential, token string) {
	if credential == nil {
		return
	}
	claims := parseJWTClaims(token)
	if claims == nil {
		return
	}
	if accountID := firstNonEmpty(claims.ChatGPTAccountID, claims.AccountID); accountID != "" {
		credential.AccountID = accountID
	}
	if claims.Email != "" {
		credential.Email = claims.Email
	}
}

type jwtClaims struct {
	AccountID        string `json:"account_id"`
	ChatGPTAccountID string `json:"chatgpt_account_id"`
	Email            string `json:"email"`
}

func parseJWTClaims(token string) *jwtClaims {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var claims jwtClaims
	if json.Unmarshal(payload, &claims) != nil {
		return nil
	}
	// OpenAI nests the ChatGPT identity under https://api.openai.com/auth.
	// A free account has chatgpt_account_id there and no top-level account_id.
	var raw map[string]json.RawMessage
	if json.Unmarshal(payload, &raw) != nil {
		return &claims
	}
	for key, value := range raw {
		if !strings.HasSuffix(key, "/auth") && !strings.HasSuffix(key, "auth") {
			continue
		}
		var nested struct {
			AccountID        string `json:"account_id"`
			ChatGPTAccountID string `json:"chatgpt_account_id"`
			Email            string `json:"email"`
		}
		if json.Unmarshal(value, &nested) != nil {
			continue
		}
		if claims.ChatGPTAccountID == "" {
			claims.ChatGPTAccountID = nested.ChatGPTAccountID
		}
		if claims.AccountID == "" {
			claims.AccountID = firstNonEmpty(nested.AccountID, nested.ChatGPTAccountID)
		}
		if claims.Email == "" {
			claims.Email = nested.Email
		}
	}
	return &claims
}

// ---------------------------------------------------------------------------
// Token refresh
// ---------------------------------------------------------------------------

// credential loads and refreshes the account credential when needed.
// The inbound User-Agent selects SIWC vs outer OAuth on dual use_siwc credentials.
func (c *Client) credential(ctx context.Context, accountID string) (Credential, error) {
	_, payload, err := c.store.LoadCredentialPayload(ctx, accountID)
	if err != nil {
		return Credential{}, err
	}
	credential, err := DecodeCredential(payload)
	if err != nil {
		return Credential{}, err
	}
	// Logins that missed the nested chatgpt_account_id stored a usable token
	// with an empty AccountID. Probe then reported login failure even though
	// chat still works. Recover the id from the stored id_token and persist it.
	if strings.TrimSpace(credential.AccountID) == "" && strings.TrimSpace(credential.IDToken) != "" {
		applyJWTIdentity(&credential, credential.IDToken)
		if strings.TrimSpace(credential.AccountID) != "" {
			if encoded, encErr := credential.Encode(); encErr == nil {
				_ = c.store.SaveCredentialPayload(ctx, accountID, CredentialFormat, encoded)
			}
		}
	}
	ua := ClientUserAgentFromContext(ctx)
	effective, err := credential.EffectiveForRequest(ua)
	if err != nil {
		return Credential{}, err
	}
	if !effective.needsRefresh(time.Now()) {
		return effective, nil
	}
	refreshedStored, err := c.refreshCredential(ctx, accountID, credential, effective)
	if err != nil {
		return Credential{}, err
	}
	return refreshedStored.EffectiveForRequest(ua)
}

func (c *Client) refreshCredential(ctx context.Context, accountID string, stored, effective Credential) (Credential, error) {
	flightKey := accountID
	if effective.refreshingOuter() {
		flightKey = accountID + ":outer"
	}
	c.mu.Lock()
	if call, ok := c.refresh[flightKey]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.cred, call.err
		case <-ctx.Done():
			return stored, ctx.Err()
		}
	}
	call := &refreshCall{done: make(chan struct{})}
	c.refresh[flightKey] = call
	c.mu.Unlock()

	cred, err := c.leadRefreshCredential(ctx, accountID, stored, effective)
	call.cred, call.err = cred, err
	close(call.done)
	c.mu.Lock()
	delete(c.refresh, flightKey)
	c.mu.Unlock()
	return cred, err
}

// leadRefreshCredential is the singleflight leader path: reload before exchange
// so a peer that already rotated this partition does not burn the refresh token,
// merge the other partition on save so SIWC/Outer flights cannot clobber each
// other, and only mark login_required on real auth denials.
func (c *Client) leadRefreshCredential(ctx context.Context, accountID string, stored, effective Credential) (Credential, error) {
	latest, err := c.loadStoredCredential(ctx, accountID)
	if err != nil {
		latest = stored
	}
	if partitionAlreadyRotated(latest, effective) {
		return latest, nil
	}
	refreshed, err := c.refreshTokens(ctx, accountID, latest, effective)
	if err != nil {
		if isRefreshAuthDenial(err) {
			_ = c.store.Observe(ctx, accountID, latest.AccountID, "login_required", err.Error(), accounts.KindAuth)
		}
		return latest, err
	}
	merged, err := c.mergeRefreshedCredential(ctx, accountID, refreshed, effective.refreshingOuter())
	if err != nil {
		return latest, err
	}
	return merged, nil
}

func (c *Client) loadStoredCredential(ctx context.Context, accountID string) (Credential, error) {
	_, payload, err := c.store.LoadCredentialPayload(ctx, accountID)
	if err != nil {
		return Credential{}, err
	}
	return DecodeCredential(payload)
}

// partitionAlreadyRotated reports that the store already moved past the
// refresh/access pair the caller intended to exchange.
func partitionAlreadyRotated(latest, effective Credential) bool {
	if effective.refreshingOuter() {
		if latest.Outer == nil {
			return false
		}
		if effective.AccessToken != "" && latest.Outer.AccessToken != "" && latest.Outer.AccessToken != effective.AccessToken {
			return true
		}
		if effective.RefreshToken != "" && latest.Outer.RefreshToken != "" && latest.Outer.RefreshToken != effective.RefreshToken {
			return true
		}
		return false
	}
	if effective.AccessToken != "" && latest.AccessToken != "" && latest.AccessToken != effective.AccessToken {
		return true
	}
	if effective.RefreshToken != "" && latest.RefreshToken != "" && latest.RefreshToken != effective.RefreshToken {
		return true
	}
	return false
}

// mergeRefreshedCredential reloads before save so a concurrent SIWC/Outer flight
// cannot overwrite the other partition's rotated tokens.
func (c *Client) mergeRefreshedCredential(ctx context.Context, accountID string, refreshed Credential, outer bool) (Credential, error) {
	current, err := c.loadStoredCredential(ctx, accountID)
	if err != nil {
		current = refreshed
	}
	var out Credential
	if outer {
		out = current
		if refreshed.Outer != nil {
			out.Outer = refreshed.Outer
		}
	} else {
		out = refreshed
		if current.UseSIWC || refreshed.UseSIWC {
			out.UseSIWC = true
			out.Outer = current.Outer
		}
	}
	encoded, err := out.Encode()
	if err != nil {
		return current, fmt.Errorf("encode refreshed codex credential: %w", err)
	}
	if err := c.store.SaveCredentialPayload(ctx, accountID, CredentialFormat, encoded); err != nil {
		return current, fmt.Errorf("persist refreshed codex credential: %w", err)
	}
	return out, nil
}

func isRefreshAuthDenial(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "refresh_token_reused"),
		strings.Contains(msg, "invalid_grant"),
		strings.Contains(msg, "login_required"),
		strings.Contains(msg, "no refresh_token"),
		strings.Contains(msg, "token refresh failed with status 400"),
		strings.Contains(msg, "token refresh failed with status 401"),
		strings.Contains(msg, "token refresh failed with status 403"):
		return true
	default:
		return false
	}
}

func (c *Client) refreshTokens(ctx context.Context, accountID string, stored, effective Credential) (Credential, error) {
	if strings.TrimSpace(effective.RefreshToken) == "" {
		return stored, fmt.Errorf("no refresh_token; re-login required")
	}
	tokenURL := TokenURL
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {ClientID},
		"refresh_token": {effective.RefreshToken},
		"scope":         {AuthScope},
	}
	if effective.UsesChatGPT() {
		if strings.TrimSpace(effective.ClientID) == "" {
			return stored, fmt.Errorf("chatgpt login is missing its issued client_id; sign in again")
		}
		tokenURL = SIWCTokenURL
		form = url.Values{
			"grant_type":    {"refresh_token"},
			"client_id":     {effective.ClientID},
			"refresh_token": {effective.RefreshToken},
			"resource":      {SIWCResource},
		}
	}
	payload, status, err := c.do(ctx, accountID, http.MethodPost, tokenURL, []byte(form.Encode()), func(h http.Header) {
		h.Set("Content-Type", "application/x-www-form-urlencoded")
		h.Set("Accept", "application/json")
	})
	if err != nil {
		return stored, err
	}
	if status != http.StatusOK {
		return stored, fmt.Errorf("token refresh failed with status %d: %s", status, strings.TrimSpace(string(payload)))
	}
	refreshed, err := parseTokenResponse(payload)
	if err != nil {
		return stored, err
	}
	if refreshed.RefreshToken == "" {
		refreshed.RefreshToken = effective.RefreshToken
	}
	if refreshed.AccountID == "" {
		refreshed.AccountID = stored.AccountID
	}
	if refreshed.Email == "" {
		refreshed.Email = stored.Email
	}
	// Codex-client path on a dual credential: only mutate Outer; keep SIWC.
	if effective.refreshingOuter() {
		out := stored
		out.Outer = &OuterPartition{
			IDToken:      refreshed.IDToken,
			AccessToken:  refreshed.AccessToken,
			RefreshToken: refreshed.RefreshToken,
			ExpiresAt:    refreshed.ExpiresAt,
			LastRefresh:  refreshed.LastRefresh,
		}
		return out, nil
	}
	refreshed.AuthMethod = effective.AuthMethod
	refreshed.ClientID = effective.ClientID
	refreshed.DeviceID = effective.DeviceID
	if effective.UsesChatGPT() {
		if err := requireSIWCGrant(payload); err != nil {
			return stored, err
		}
	}
	if stored.UseSIWC {
		refreshed.UseSIWC = true
		refreshed.Outer = stored.Outer
	}
	return refreshed, nil
}

// ---------------------------------------------------------------------------
// Chat
// ---------------------------------------------------------------------------

func (c *Client) chatRequest(ctx context.Context, credential Credential, req translate.ChatRequest, accountID string) (*http.Request, providers.ResolvedChat, error) {
	// prompt_cache_key / Session-Id: prefer the gateway conversation key so
	// multi-turn Codex harness prefixes stay warm on one cache lane; fall back
	// to a stable account-scoped id when the request has no conversation.
	sessionID := sessionIDFor(ctx, accountID)
	if credential.UsesChatGPT() {
		sessionID = ""
	}
	body, resolved, err := buildBody(req, reasoningCaps(req.Model), sessionID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if credential.UsesChatGPT() {
		body = applyChatGPTBody(body)
	} else {
		body = ensureCodexInstructions(body)
	}
	base := ChatBase
	if credential.UsesChatGPT() {
		base = SIWCBaseURL
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+pathResponses, bytes.NewReader(body))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	SetChatHeaders(httpReq.Header, credential, sessionID, true)
	if !credential.UsesChatGPT() {
		applyCodexRequestHeaders(httpReq.Header, req.Model, usesResponsesLite(req.Model), body)
		applyCodexPassthroughHeaders(httpReq.Header, providers.CodexClientHeadersFromContext(ctx))
	}
	return httpReq, resolved, nil
}

// sessionIDFor derives a deterministic UUID-shaped session id for Codex
// prompt_cache_key / Session-Id. Conversation-scoped when the gateway has a
// sticky key; otherwise account-scoped so one-shot traffic still caches.
func sessionIDFor(ctx context.Context, accountID string) string {
	accountID = strings.TrimSpace(accountID)
	if conv := strings.TrimSpace(providers.ConversationFromContext(ctx)); conv != "" {
		sum := sha256.Sum256([]byte("cli2api:codex:" + accountID + "|" + conv))
		return uuidFromSum(sum[:])
	}
	sum := sha256.Sum256([]byte("cli2api:codex:" + accountID))
	return uuidFromSum(sum[:])
}

func uuidFromSum(sum []byte) string {
	if len(sum) < 16 {
		sum = append(sum, make([]byte, 16-len(sum))...)
	}
	hexSum := hex.EncodeToString(sum[:16])
	return fmt.Sprintf("%s-%s-%s-%s-%s", hexSum[0:8], hexSum[8:12], hexSum[12:16], hexSum[16:20], hexSum[20:32])
}

func (c *Client) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	httpReq, resolved, err := c.chatRequest(ctx, credential, req, accountID)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	client.Timeout = 0
	resp, err := client.Do(httpReq)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	defer resp.Body.Close()
	c.observeQuotaHeaders(accountID, resp.Header)
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return providers.ChatOutcome{}, classifiedError(resp.StatusCode, body)
	}
	resp = providers.CollectedBody(resp, c.streamIdleTimeout)
	outcome, err := aggregate(resp.Body, req.Model)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	outcome.ReasoningLevel = resolved.ReasoningLevel
	return outcome, nil
}

func (c *Client) ChatStream(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	httpReq, resolved, err := c.chatRequest(ctx, credential, req, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	client.Timeout = 0
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	c.observeQuotaHeaders(accountID, resp.Header)
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return nil, providers.ResolvedChat{}, classifiedError(resp.StatusCode, body)
	}
	stream, err := rewriteStream(resp.Body, req.Model)
	if err != nil {
		resp.Body.Close()
		return nil, providers.ResolvedChat{}, err
	}
	resp.Body = &responseBody{Reader: stream.Reader, closer: resp.Body}
	return resp, resolved, nil
}

// ---------------------------------------------------------------------------
// Models / Probe / Quota
// ---------------------------------------------------------------------------

func (c *Client) Models(ctx context.Context, accountID string) ([]providers.ModelInfo, error) {
	return catalogModelInfos(), nil
}

func (c *Client) Probe(ctx context.Context, accountID string) (providers.AccountHealth, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return providers.AccountHealth{LastError: err.Error()}, nil
	}
	if !credential.Ready() {
		return providers.AccountHealth{UID: credential.AccountID, LastError: "codex credential incomplete; re-login required"}, nil
	}
	return providers.AccountHealth{Ready: true, Hot: true, UID: firstNonEmpty(credential.Email, credential.AccountID)}, nil
}

// observeQuotaHeaders snapshots the x-codex-* rate-limit headers every
// response carries, so the console can show the 5h/7d windows without a
// separate probe endpoint.
func (c *Client) observeQuotaHeaders(accountID string, header http.Header) {
	c.rememberQuota(accountID, quotaFromHeaders(header))
}

func (c *Client) Quota(ctx context.Context, accountID string) (*providers.QuotaInfo, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if credential.UsesChatGPT() {
		// Sign in with ChatGPT tokens address api.openai.com and the
		// backend-api probe rejects them. There is no live quota to read,
		// so return nothing rather than replaying a stale cached window.
		return nil, nil
	}
	body, status, err := c.do(ctx, accountID, http.MethodGet, UsageBase+pathWhamUsage, nil, func(header http.Header) {
		SetChatHeaders(header, credential, "", false)
	})
	if err != nil {
		return c.quotaFallback(accountID, err)
	}
	if status >= 300 {
		return c.quotaFallback(accountID, fmt.Errorf("codex usage probe: http %d", status))
	}
	if info := quotaFromUsage(body); info != nil {
		c.rememberQuota(accountID, info)
		return info, nil
	}
	// A probe that did not carry windows is not a zero balance. Keep the last
	// windows observed from a chat response rather than saving an empty snapshot.
	return c.quotaFallback(accountID, fmt.Errorf("codex usage probe returned no rate-limit windows"))
}

// quotaFallback keeps the last windows a chat response reported when the
// live probe fails. Dropping them would blank the card on one failed read.
// A probe that never succeeded still returns the error.
func (c *Client) quotaFallback(accountID string, probeErr error) (*providers.QuotaInfo, error) {
	if cached := c.cachedQuota(accountID); cached != nil {
		return cached, nil
	}
	return nil, probeErr
}

func (c *Client) rememberQuota(accountID string, info *providers.QuotaInfo) {
	if info == nil {
		return
	}
	c.mu.Lock()
	if c.quotaCache == nil {
		c.quotaCache = map[string]*providers.QuotaInfo{}
	}
	c.quotaCache[accountID] = info
	c.mu.Unlock()
}

func (c *Client) cachedQuota(accountID string) *providers.QuotaInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.quotaCache[accountID]
}

func classifiedError(status int, body []byte) error {
	return &providers.Error{
		Kind:    Classify(status, string(body)).Kind,
		Status:  Classify(status, string(body)).Status,
		Message: Classify(status, string(body)).Message,
	}
}

func (c *Client) Adapter() providers.Adapter {
	return providers.Adapter{
		ID:              "codex",
		Credential:      credentialCodec{},
		Login:           c,
		Chat:            c,
		Models:          c,
		Classifier:      classifier{},
		ImportExport:    importer{},
		Prober:          c,
		StreamFormat:    providers.StreamFormatResponses,
		UpstreamDialect: providers.DialectOpenAIResponses,
		NativeEntries:   []providers.NativeEntry{providers.NativeEntryResponses},
		NativeResponses: c,
	}
}

type credentialCodec struct{}

func (credentialCodec) Validate(payload []byte) error { return ValidateCredential(payload) }

type classifier struct{}

func (classifier) Classify(status int, body string) providers.ClassifiedError {
	return Classify(status, body)
}

type importer struct{}

func (importer) ValidateImport(payload []byte) error { return ValidateCredential(payload) }

func (importer) Export(ctx context.Context, accountID string) (map[string]any, error) {
	return nil, providers.ErrUnsupported
}

// randomHex returns n random bytes as lowercase hex.
func randomHex(n int) string {
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(raw)
}
