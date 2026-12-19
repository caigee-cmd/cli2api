package custom

import (
	"context"
	"fmt"
	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/transport"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Store is the persistence surface this adapter needs. It never imports
// internal/store.
type Store interface {
	Get(ctx context.Context, id string) (accounts.Account, error)
	LoadCredentialPayload(ctx context.Context, accountID string) (string, []byte, error)
	SaveCredentialPayload(ctx context.Context, accountID, format string, payload []byte) error
	Observe(ctx context.Context, id, remoteUID, status, lastError, lastKind string) error
}

// SecretReader is optional. Missing it means no global proxy.
type SecretReader interface {
	GetSecret(context.Context, string) (string, bool, error)
}

type catalogCache struct {
	models []providers.ModelInfo
	at     time.Time
}

// Client is the in-process generic endpoint adapter. One client serves every
// account; credentials and catalogs stay keyed by account id, because each
// account is its own base URL and key.
type Client struct {
	store Store
	http  *http.Client

	// The three deadlines are resolved once at construction. They are separate
	// because a streamed body must not inherit a total timeout, while a
	// collected body must not be allowed to sit forever after the head.
	firstByteTimeout  time.Duration
	streamIdleTimeout time.Duration
	nonStreamTimeout  time.Duration

	mu       sync.Mutex
	catalogs map[string]catalogCache
	// clients caches the dial-guarded client per effective proxy setting so
	// production chat/catalog calls reuse keep-alive connections instead of
	// cloning a transport per request.
	clients map[string]*http.Client
}

func NewClient(store Store) *Client {
	return &Client{
		store: store,
		http: providers.NewHTTPClientWithRedirect(0, func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}),
		firstByteTimeout:  providers.ResolveStreamFirstByteTimeoutOverride("CLI2API_CUSTOM_TTFB_MS"),
		streamIdleTimeout: providers.ResolveStreamIdleTimeoutOverride("CLI2API_CUSTOM_STREAM_IDLE_MS"),
		nonStreamTimeout:  providers.ResolveNonStreamTimeoutOverride("CLI2API_CUSTOM_NONSTREAM_TIMEOUT_MS"),
		catalogs:          map[string]catalogCache{},
		clients:           map[string]*http.Client{},
	}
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
	key := strings.TrimSpace(rawProxy)
	c.mu.Lock()
	if cached := c.clients[key]; cached != nil {
		c.mu.Unlock()
		return cached, nil
	}
	c.mu.Unlock()
	client, err := transport.Default().ClientWithBase(c.http, key)
	if err != nil {
		return nil, err
	}
	// Always install the dial / CONNECT pin guard. Direct and SOCKS check the
	// concrete dialed IP; HTTP(S) proxies IP-pin each request so CONNECT cannot
	// DNS-rebind to link-local metadata. RFC1918 and loopback stay allowed for
	// admin LAN gateways. BaseURLValue still blocks literal metadata hosts at
	// credential save time.
	guarded := withCustomBaseDialGuard(client)
	c.mu.Lock()
	if c.clients == nil {
		c.clients = map[string]*http.Client{}
	}
	if existing := c.clients[key]; existing != nil {
		c.mu.Unlock()
		if closer, ok := providers.UnwrapTransport(guarded.Transport).(interface{ CloseIdleConnections() }); ok {
			closer.CloseIdleConnections()
		}
		return existing, nil
	}
	if len(c.clients) >= 16 {
		for oldKey, old := range c.clients {
			delete(c.clients, oldKey)
			if closer, ok := providers.UnwrapTransport(old.Transport).(interface{ CloseIdleConnections() }); ok {
				closer.CloseIdleConnections()
			}
			break
		}
	}
	c.clients[key] = guarded
	c.mu.Unlock()
	return guarded, nil
}

func (c *Client) credential(ctx context.Context, accountID string) (Credential, error) {
	_, payload, err := c.store.LoadCredentialPayload(ctx, accountID)
	if err != nil {
		return Credential{}, err
	}
	cred, err := DecodeCredential(payload)
	if err != nil {
		return Credential{}, err
	}
	if !cred.Ready() {
		return cred, fmt.Errorf("custom credential incomplete; paste a base url")
	}
	return cred, nil
}

// Probe checks that the endpoint answers. A manual catalog makes the account
// independent of /models: a 401/403 there (many gateways protect only the
// model list), or a 404/405, is not evidence that chat is down.
func (c *Client) Probe(ctx context.Context, accountID string) (providers.AccountHealth, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return providers.AccountHealth{LastError: err.Error()}, nil
	}
	if _, err := c.fetchCatalog(ctx, accountID, credential); err != nil {
		if len(NormalizeModels(credential.Models)) > 0 && catalogUnusable(err) {
			_ = c.store.Observe(ctx, accountID, "", "ready", "", "")
			return providers.AccountHealth{Ready: true, Hot: true}, nil
		}
		if providerErr, ok := err.(*providers.Error); ok {
			return providers.AccountHealth{LastError: providerErr.Message}, nil
		}
		return providers.AccountHealth{LastError: err.Error()}, nil
	}
	_ = c.store.Observe(ctx, accountID, "", "ready", "", "")
	return providers.AccountHealth{Ready: true, Hot: true}, nil
}

// catalogUnusable reports that /models is unusable while chat may still work:
// the operator already supplied the model list, so a protected or missing
// model route says nothing about the account's health.
func catalogUnusable(err error) bool {
	providerErr, ok := err.(*providers.Error)
	if !ok {
		return false
	}
	switch providerErr.Status {
	case http.StatusUnauthorized, http.StatusForbidden,
		http.StatusNotFound, http.StatusMethodNotAllowed:
		return true
	}
	return false
}

// Adapter wires the capability surface. Login is absent: the only auth is a
// pasted base URL and key, exposed through the PAT tab.
func (c *Client) Adapter() providers.Adapter {
	return providers.Adapter{
		ID:                       ProviderID,
		Credential:               credentialCodec{},
		Chat:                     c,
		Models:                   c,
		Classifier:               classifier{},
		ImportExport:             importer{},
		Prober:                   c,
		UpstreamDialect:          providers.DialectOpenAIChat,
		NativeEntries:            []providers.NativeEntry{providers.NativeEntryChat, providers.NativeEntryMessages, providers.NativeEntryResponses},
		NativeChat:               c,
		NativeChatNonStream:      c,
		NativeAnthropic:          c,
		NativeAnthropicNonStream: c,
		NativeResponses:          c,
	}
}

type credentialCodec struct{}

func (credentialCodec) Validate(payload []byte) error { return ValidateCredential(payload) }

type classifier struct{}

func (classifier) Classify(status int, body string) providers.ClassifiedError {
	return Classify(status, body)
}
