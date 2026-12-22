package deveco

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/transport"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Store is the persistence surface the adapter needs. It matches the SQLite
// store without importing the concrete type.
type Store interface {
	Get(ctx context.Context, id string) (accounts.Account, error)
	LoadCredentialPayload(ctx context.Context, accountID string) (string, []byte, error)
	SaveCredentialPayload(ctx context.Context, accountID, format string, payload []byte) error
	Observe(ctx context.Context, id, remoteUID, status, lastError, lastKind string) error
}

// SecretReader is optional; missing it means no global proxy, not an error.
type SecretReader interface {
	GetSecret(context.Context, string) (string, bool, error)
}

// refreshCall singleflights one access-token refresh per account.
type refreshCall struct {
	done chan struct{}
	cred Credential
	err  error
}

// Client is the in-process DevEco Code adapter. One client serves every
// account; logins, refresh rounds and catalogs stay keyed by account id.
type Client struct {
	store Store
	http  *http.Client

	// baseURL is the DevEco origin; tests replace it with an httptest server.
	baseURL string

	mu       sync.Mutex
	logins   map[string]*pendingLogin
	refresh  map[string]*refreshCall
	catalogs map[string]catalogCache

	gate *accountGate

	// exitTimeout bounds one exitSessionQueue HTTP call (default exitQueueTimeout).
	exitTimeout time.Duration

	// realName caches a real-name verdict per (uid, accessToken) for 30s.
	realName verdictCache
	// streamIdleTimeout bounds silence while ChatNonStream collects a forced
	// SSE stream. Zero resolves CLI2API_STREAM_IDLE_MS at use time.
	streamIdleTimeout time.Duration
}

func NewClient(store Store) *Client {
	return &Client{
		store:   store,
		baseURL: Host,
		http: providers.NewHTTPClientWithRedirect(0, func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}),
		logins:            map[string]*pendingLogin{},
		refresh:           map[string]*refreshCall{},
		catalogs:          map[string]catalogCache{},
		gate:              newAccountGate(gateConfigFromEnv()),
		exitTimeout:       exitQueueTimeout,
		streamIdleTimeout: providers.ResolveStreamIdleTimeout(),
	}
}

// Adapter wires the capability surface. The deveco adapter advertises the
// credential codec, browser login (+pasted callback), chat (both the
// ChatRequest path and NativeChat), models, classifier, import/export and a
// credential-only prober.
func (c *Client) Adapter() providers.Adapter {
	return providers.Adapter{
		ID:              ProviderID,
		Credential:      credentialCodec{},
		Login:           c,
		Chat:            c,
		Models:          c,
		Classifier:      classifier{},
		ImportExport:    importer{},
		Prober:          c,
		NativeChat:      c,
		NativeResponses: nil,
	}
}

type credentialCodec struct{}

func (credentialCodec) Validate(payload []byte) error { return ValidateCredential(payload) }

type classifier struct{}

func (classifier) Classify(status int, body string) providers.ClassifiedError {
	return Classify(status, body)
}

func (c *Client) base() string {
	if c.baseURL != "" {
		return strings.TrimRight(c.baseURL, "/")
	}
	return Host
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

func (c *Client) effectiveProxy(ctx context.Context, account accounts.Account) (string, error) {
	if value := strings.TrimSpace(account.ProxyURL); value != "" {
		return value, nil
	}
	return c.globalProxy(ctx)
}

func (c *Client) httpClientFor(ctx context.Context, account accounts.Account) (*http.Client, error) {
	rawProxy, err := c.effectiveProxy(ctx, account)
	if err != nil {
		return nil, err
	}
	client, err := transport.Default().ClientWithBase(c.http, rawProxy)
	if err != nil {
		return nil, err
	}
	return providers.ApplyCloudDialGuard(client), nil
}

func (c *Client) httpClient(ctx context.Context, accountID string) (*http.Client, error) {
	account, err := c.store.Get(ctx, accountID)
	if err != nil {
		return nil, err
	}
	return c.httpClientFor(ctx, account)
}

// do runs one small metadata request (login / token / catalog). It is not
// used for chat: chat needs first-byte and idle deadlines owned by the caller.
func (c *Client) do(ctx context.Context, accountID, method, rawURL string, body []byte, setHeaders func(http.Header)) ([]byte, int, error) {
	var reader *strings.Reader
	if body != nil {
		reader = strings.NewReader(string(body))
	}
	var req *http.Request
	var err error
	if reader != nil {
		req, err = http.NewRequestWithContext(ctx, method, rawURL, reader)
	} else {
		req, err = http.NewRequestWithContext(ctx, method, rawURL, nil)
	}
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
	payload, err := readLimited(resp.Body, 1<<20)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return payload, resp.StatusCode, nil
}

// loadCredential decodes the stored credential without refreshing it.
func (c *Client) loadCredential(ctx context.Context, accountID string) (Credential, error) {
	_, payload, err := c.store.LoadCredentialPayload(ctx, accountID)
	if err != nil {
		return Credential{}, err
	}
	return DecodeCredential(payload)
}

// credential loads the stored credential and refreshes its access token when
// it is inside the refresh window. Concurrent callers share one round trip
// (the jwtToken pair rotates). A failed refresh falls back to the stored
// credential so a flaky refresh endpoint never blocks a possibly-valid token.
func (c *Client) credential(ctx context.Context, accountID string) (Credential, error) {
	credential, err := c.loadCredential(ctx, accountID)
	if err != nil {
		return Credential{}, err
	}
	if !credential.Ready() {
		return credential, fmt.Errorf("deveco credential incomplete; re-login required")
	}
	if !credential.NeedsRefresh(time.Now()) {
		return credential, nil
	}
	refreshed, err := c.singleFlightRefresh(ctx, accountID, credential, false)
	if err != nil {
		return credential, nil
	}
	return refreshed, nil
}

// singleFlightRefresh runs at most one refresh per account. force=true is the
// 401 retry path: skip the expiry heuristic, but still reuse a peer that
// already rotated access/JWT under the flight.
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

	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestTimeout)
	refreshed, err := c.refreshIfStale(refreshCtx, accountID, credential, force)
	cancel()
	call.cred, call.err = refreshed, err
	close(call.done)
	c.mu.Lock()
	delete(c.refresh, accountID)
	c.mu.Unlock()
	return refreshed, err
}

// refreshIfStale re-reads the store first: a caller that loaded the credential
// before an earlier refresh finished still holds the pre-refresh pair, and
// replaying it would read as an invalid session.
func (c *Client) refreshIfStale(ctx context.Context, accountID string, credential Credential, force bool) (Credential, error) {
	stored, err := c.loadCredential(ctx, accountID)
	if err != nil {
		return credential, err
	}
	if credential.AccessToken != "" && stored.AccessToken != "" && stored.AccessToken != credential.AccessToken {
		return stored, nil
	}
	if credential.JWTToken != "" && stored.JWTToken != "" && stored.JWTToken != credential.JWTToken {
		return stored, nil
	}
	if !force && !stored.NeedsRefresh(time.Now()) {
		return stored, nil
	}
	return c.Refresh(ctx, accountID, stored)
}

func (c *Client) saveCredential(ctx context.Context, accountID string, credential Credential) error {
	encoded, err := credential.Encode()
	if err != nil {
		return err
	}
	return c.store.SaveCredentialPayload(ctx, accountID, CredentialFormat, encoded)
}

// Probe reports whether the stored credential is usable. There is no quota
// endpoint for DevEco, so Probe only looks at credential readiness: a missing
// pair is reported through LastError, a usable pair is Ready+Hot.
func (c *Client) Probe(ctx context.Context, accountID string) (providers.AccountHealth, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return providers.AccountHealth{LastError: err.Error()}, nil
	}
	if !credential.Ready() {
		return providers.AccountHealth{UID: credential.UserID, LastError: "deveco credential incomplete; re-login required"}, nil
	}
	return providers.AccountHealth{Ready: true, Hot: true, UID: credential.UserID}, nil
}

// Quota is not available for DevEco: there is no balance endpoint.
func (c *Client) Quota(ctx context.Context, accountID string) (*providers.QuotaInfo, error) {
	return nil, nil
}

func (c *Client) QuotaSupported() bool { return false }

// readLimited reads at most n bytes from r.
func readLimited(r io.Reader, n int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, n))
}
