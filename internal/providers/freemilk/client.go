package freemilk

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/transport"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Store is the persistence surface the adapter needs.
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

// Client is one FreeMilk adapter. Pending logins are keyed by account id.
type Client struct {
	store    Store
	http     *http.Client
	apiBase  string
	chatBase string
	pending  map[string]*loginPending
	mu       sync.Mutex
	catalogs catalogCache
	// refreshFlights singleflights token refresh by account. milq may rotate
	// the refresh token; concurrent exchanges with the same token can
	// auth-kill the account the same way WorkBuddy / QwenWork already guard
	// against. Named apart from the refresh() method on Client.
	refreshFlights map[string]*refreshCall
	// streamIdleTimeout bounds silence while ChatNonStream collects a forced
	// SSE stream. Zero resolves CLI2API_STREAM_IDLE_MS at use time.
	streamIdleTimeout time.Duration
}

// refreshCall shares one refresh round-trip across concurrent callers.
type refreshCall struct {
	done chan struct{}
	cred Credential
	err  error
}

func NewClient(store Store) *Client {
	return &Client{
		store: store,
		// Redirects must not become SSRF: a 302 to link-local would otherwise
		// be followed and treated as a successful upstream body.
		http: providers.NewHTTPClientWithRedirect(30*time.Second, func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}),
		apiBase:           APIBase,
		chatBase:          ChatBase,
		pending:           map[string]*loginPending{},
		refreshFlights:    map[string]*refreshCall{},
		streamIdleTimeout: providers.ResolveStreamIdleTimeout(),
	}
}

func (c *Client) Adapter() providers.Adapter {
	return providers.Adapter{
		ID:              ProviderID,
		Credential:      credentialCodec{},
		Login:           c,
		Chat:            c,
		Models:          c,
		Classifier:      classifier{},
		ImportExport:    c,
		Prober:          c,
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
	if strings.TrimSpace(accountID) == "" {
		return c.globalProxy(ctx)
	}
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

func (c *Client) credential(ctx context.Context, accountID string) (Credential, error) {
	credential, err := c.loadCredential(ctx, accountID)
	if err != nil {
		return Credential{}, err
	}
	if !credential.Ready() {
		return credential, fmt.Errorf("freemilk credential incomplete; re-login required")
	}
	if !credential.NeedsRefresh(time.Now()) {
		return credential, nil
	}
	return c.singleFlightRefresh(ctx, accountID, credential, false)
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
// force=true is the 401 path: skip the expiry heuristic, but still reuse a
// peer that already rotated the access token.
func (c *Client) singleFlightRefresh(ctx context.Context, accountID string, credential Credential, force bool) (Credential, error) {
	c.mu.Lock()
	if call, ok := c.refreshFlights[accountID]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.cred, call.err
		case <-ctx.Done():
			return credential, ctx.Err()
		}
	}
	call := &refreshCall{done: make(chan struct{})}
	c.refreshFlights[accountID] = call
	c.mu.Unlock()

	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
	refreshed, err := c.refreshIfNeeded(refreshCtx, accountID, credential, force)
	cancel()
	call.cred, call.err = refreshed, err
	close(call.done)
	c.mu.Lock()
	delete(c.refreshFlights, accountID)
	c.mu.Unlock()
	return refreshed, err
}

func (c *Client) refreshIfNeeded(ctx context.Context, accountID string, credential Credential, force bool) (Credential, error) {
	stored, err := c.loadCredential(ctx, accountID)
	if err != nil {
		return credential, err
	}
	if force && stored.AccessToken != "" && stored.AccessToken != credential.AccessToken {
		return stored, nil
	}
	if !force && !stored.NeedsRefresh(time.Now()) {
		return stored, nil
	}
	if stored.RefreshToken != credential.RefreshToken && !force {
		return stored, nil
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return credential, err
	}
	refreshed, err := c.refresh(ctx, client, stored)
	if err != nil {
		return credential, err
	}
	if err := c.saveCredential(ctx, accountID, refreshed); err != nil {
		return credential, err
	}
	return refreshed, nil
}

func (c *Client) finishCredential(ctx context.Context, accountID string, credential Credential) error {
	if strings.TrimSpace(credential.AccessToken) == "" {
		return fmt.Errorf("freemilk login returned no access token")
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return err
	}
	if profile, err := c.profile(ctx, client, credential); err == nil {
		if profile.ID != "" {
			credential.UserID = profile.ID
		}
		if profile.Email != "" {
			credential.Email = profile.Email
		}
		if profile.Name != "" {
			credential.Name = profile.Name
		}
	}
	if err := c.saveCredential(ctx, accountID, credential); err != nil {
		return err
	}
	_ = c.store.Observe(ctx, accountID, credential.UserID, "ready", "", "")
	return nil
}

func (c *Client) saveCredential(ctx context.Context, accountID string, credential Credential) error {
	payload, err := credential.Encode()
	if err != nil {
		return err
	}
	return c.store.SaveCredentialPayload(ctx, accountID, CredentialFormat, payload)
}

func (c *Client) Probe(ctx context.Context, accountID string) (providers.AccountHealth, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return providers.AccountHealth{LastError: err.Error()}, nil
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return providers.AccountHealth{UID: credential.UserID, LastError: err.Error()}, nil
	}
	profile, err := c.profile(ctx, client, credential)
	if err != nil {
		return providers.AccountHealth{UID: credential.UserID, LastError: err.Error()}, nil
	}
	uid := firstNonEmpty(profile.ID, credential.UserID)
	return providers.AccountHealth{Ready: true, Hot: true, UID: uid}, nil
}

func (c *Client) Quota(ctx context.Context, accountID string) (*providers.QuotaInfo, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, err
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, err
	}
	balance, err := c.balance(ctx, client, credential)
	if err != nil {
		return nil, err
	}
	remaining := balance.PeriodicFreeBalance + balance.SubscriptionBalance + balance.PurchasedBalance + balance.InitialFreeBalance
	total := balance.DailyAllowance
	if total < remaining {
		total = remaining
	}
	used := total - remaining
	if used < 0 {
		used = 0
	}
	info := &providers.QuotaInfo{
		ProviderID: ProviderID,
		Used:       used,
		Total:      total,
		Remaining:  remaining,
		Unit:       "sips",
		FetchedAt:  time.Now().UTC().Format(time.RFC3339),
		Exceeded:   remaining <= 0 && total > 0,
	}
	if total > 0 {
		info.Percentage = used / total * 100
	}
	return info, nil
}

// ValidateImport accepts a stored credential or a bare access token.
func (c *Client) ValidateImport(payload []byte) error {
	return ValidateCredential(payload)
}

// Export returns the stored credential without the raw tokens. The console
// export path is for moving an account, so the tokens stay in the blob the
// operator already has; this map is the readable summary.
func (c *Client) Export(ctx context.Context, accountID string) (map[string]any, error) {
	_, payload, err := c.store.LoadCredentialPayload(ctx, accountID)
	if err != nil {
		return nil, err
	}
	credential, err := DecodeCredential(payload)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"format":  CredentialFormat,
		"user_id": credential.UserID,
		"email":   credential.Email,
		"name":    credential.Name,
	}, nil
}
