package custom

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	proxyutil "github.com/caigee-cmd/cli2api/internal/proxy"
)

const (
	// defaultCustomFirstByteTimeout bounds how long a custom endpoint may take
	// before it sends response headers. Without this a dead relay keeps the
	// request blocked forever because the adapter deliberately disables the
	// http.Client total timeout for streaming.
	defaultCustomFirstByteTimeout = 60 * time.Second
	// defaultCustomStreamIdleTimeout bounds silence inside a stream. It resets
	// on every byte received, so a long thinking response is not cut off; only
	// a body that stops producing data fails over.
	defaultCustomStreamIdleTimeout = 90 * time.Second
	// defaultCustomNonStreamTimeout bounds the whole buffered call. ChatNonStream
	// forces a stream and collects it, so a stuck body needs a separate deadline
	// from the streaming path.
	defaultCustomNonStreamTimeout = 15 * time.Minute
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

	transports proxyutil.TransportCache

	// The three deadlines are resolved once at construction. They are separate
	// because a streamed body must not inherit a total timeout, while a
	// collected body must not be allowed to sit forever after the head.
	firstByteTimeout  time.Duration
	streamIdleTimeout time.Duration
	nonStreamTimeout  time.Duration

	mu       sync.Mutex
	catalogs map[string]catalogCache
}

func NewClient(store Store) *Client {
	return &Client{
		store: store,
		http: &http.Client{
			Timeout: 0,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		firstByteTimeout:  durationFromEnv("CLI2API_CUSTOM_TTFB_MS", defaultCustomFirstByteTimeout, 5*time.Second),
		streamIdleTimeout: durationFromEnv("CLI2API_CUSTOM_STREAM_IDLE_MS", defaultCustomStreamIdleTimeout, 10*time.Second),
		nonStreamTimeout:  durationFromEnv("CLI2API_CUSTOM_NONSTREAM_TIMEOUT_MS", defaultCustomNonStreamTimeout, 30*time.Second),
		catalogs:          map[string]catalogCache{},
	}
}

func durationFromEnv(name string, fallback, floor time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	ms, err := strconv.Atoi(raw)
	if err != nil || ms <= 0 {
		return fallback
	}
	value := time.Duration(ms) * time.Millisecond
	if value < floor {
		return floor
	}
	return value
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
	client := *c.http
	transport, err := c.transports.Get(rawProxy)
	if err != nil {
		return nil, err
	}
	if transport != nil {
		client.Transport = transport
	}
	return &client, nil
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
		NativeChat:               c,
		NativeAnthropic:          c,
		NativeAnthropicNonStream: c,
	}
}

type credentialCodec struct{}

func (credentialCodec) Validate(payload []byte) error { return ValidateCredential(payload) }

type classifier struct{}

func (classifier) Classify(status int, body string) providers.ClassifiedError {
	return Classify(status, body)
}

// doWithFirstByteTimeout sends req and returns once response headers arrive.
// The deadline is cancelled when the head arrives; the body stays under the
// parent request context. If the parent is cancelled first, the original
// cancellation is returned so the executor does not cool a healthy account.
func doWithFirstByteTimeout(client *http.Client, req *http.Request, timeout time.Duration) (*http.Response, error) {
	if timeout <= 0 {
		timeout = defaultCustomFirstByteTimeout
	}
	parent := req.Context()
	ttfbCtx, cancelTTFB := context.WithCancel(parent)
	timer := time.AfterFunc(timeout, cancelTTFB)
	resp, err := client.Do(req.WithContext(ttfbCtx))
	if err == nil {
		timer.Stop()
		resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, cancel: cancelTTFB}
		return resp, nil
	}
	timer.Stop()
	timedOut := parent.Err() == nil && ttfbCtx.Err() != nil
	cancelTTFB()
	if timedOut {
		return nil, fmt.Errorf("%w: custom endpoint sent no response head within %s", providers.ErrFirstByteTimeout, timeout)
	}
	return nil, err
}

type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	if b.cancel != nil {
		b.cancel()
		b.cancel = nil
	}
	return err
}

// idleReadCloser turns a body that stops producing bytes into a first-byte
// timeout. It is deliberately not a whole-stream deadline: a slow model may
// stream for minutes as long as every read makes progress.
type idleReadCloser struct {
	rc       io.ReadCloser
	timeout  time.Duration
	timer    *time.Timer
	timedOut atomic.Bool
}

func newIdleReadCloser(rc io.ReadCloser, timeout time.Duration) io.ReadCloser {
	if rc == nil || timeout <= 0 {
		return rc
	}
	body := &idleReadCloser{rc: rc, timeout: timeout}
	body.timer = time.AfterFunc(timeout, func() {
		body.timedOut.Store(true)
		_ = rc.Close()
	})
	return body
}

func (b *idleReadCloser) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if n > 0 && b.timer != nil {
		b.timer.Reset(b.timeout)
	}
	if err != nil {
		if b.timer != nil {
			b.timer.Stop()
		}
		if b.timedOut.Load() {
			return n, fmt.Errorf("%w: custom endpoint stream was idle for %s", providers.ErrFirstByteTimeout, b.timeout)
		}
	}
	return n, err
}

func (b *idleReadCloser) Close() error {
	if b.timer != nil {
		b.timer.Stop()
	}
	return b.rc.Close()
}
