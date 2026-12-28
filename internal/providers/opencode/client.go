package opencode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/transport"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
	"github.com/caigee-cmd/cli2api/internal/versionfeed"
)

const versionChannel = "opencode"

func init() {
	versionfeed.Register(versionChannel, ClientVersion, versionfeed.NPMSource{
		Package: "opencode-ai",
		Client:  providers.NewVersionFeedHTTPClient(),
	})
}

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

// Client is the in-process OpenCode adapter. One client serves every account.
type Client struct {
	store Store
	http  *http.Client

	mu       sync.Mutex
	catalogs map[string]catalogCache
	// streamIdleTimeout bounds silence while ChatNonStream collects a forced
	// SSE stream. Zero resolves CLI2API_STREAM_IDLE_MS at use time.
	streamIdleTimeout time.Duration
}

func NewClient(store Store) *Client {
	return &Client{
		store: store,
		http: providers.NewHTTPClientWithRedirect(0, func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}),
		catalogs:          map[string]catalogCache{},
		streamIdleTimeout: providers.ResolveStreamIdleTimeout(),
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
	client, err := transport.Default().ClientWithBase(c.http, rawProxy)
	if err != nil {
		return nil, err
	}
	return providers.ApplyCloudDialGuard(client), nil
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
		return cred, fmt.Errorf("opencode credential incomplete; paste an API key")
	}
	return cred, nil
}

func (c *Client) account(ctx context.Context, accountID string) (accounts.Account, error) {
	return c.store.Get(ctx, accountID)
}

// chatBase returns the official origin for the account region, unless the
// credential names an explicit https base.
func chatBase(region string, credential Credential) (string, error) {
	if base, ok, err := credential.explicitBase(); err != nil || ok {
		return base, err
	}
	switch strings.ToLower(strings.TrimSpace(region)) {
	case RegionZen:
		return ZenBaseURL, nil
	default:
		return GoBaseURL, nil
	}
}

// Probe checks that the key can read its model list. A quota failure is not
// a readiness failure.
func (c *Client) Probe(ctx context.Context, accountID string) (providers.AccountHealth, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return providers.AccountHealth{LastError: err.Error()}, nil
	}
	account, err := c.account(ctx, accountID)
	if err != nil {
		return providers.AccountHealth{LastError: err.Error()}, nil
	}
	if _, err := c.fetchCatalog(ctx, accountID, account.ProviderRegion, credential); err != nil {
		if providerErr, ok := err.(*providers.Error); ok {
			return providers.AccountHealth{LastError: providerErr.Message}, nil
		}
		return providers.AccountHealth{LastError: err.Error()}, nil
	}
	_ = c.store.Observe(ctx, accountID, "", "ready", "", "")
	return providers.AccountHealth{Ready: true, Hot: true}, nil
}

// Adapter wires the capability surface. Login is absent: the only auth is a
// pasted API key, exposed through the PAT tab.
func (c *Client) Adapter() providers.Adapter {
	return providers.Adapter{
		ID:              ProviderID,
		Credential:      credentialCodec{},
		Chat:            c,
		Models:          c,
		Classifier:      classifier{},
		ImportExport:    importer{},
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

func userAgentForVersion(version string) string {
	version = strings.TrimSpace(version)
	if version == "" {
		return UserAgent
	}
	if strings.HasPrefix(strings.ToLower(version), "opencode/") {
		return version
	}
	return "opencode/" + version
}

func userAgent() string {
	override := strings.TrimSpace(os.Getenv(UserAgentVersionEnv))
	if override == "" {
		return userAgentForVersion(ClientVersion)
	}
	return userAgentForVersion(override)
}

// catalogUserAgent resolves the catalog-only UA. The legacy OPENCODE_* pin and
// versionfeed explicit pins are treated as operator intent and never rejected.
func catalogUserAgent() (version, agent string, explicit bool) {
	if strings.TrimSpace(os.Getenv(UserAgentVersionEnv)) != "" {
		return "", userAgent(), true
	}
	version = versionfeed.Get(versionChannel)
	return version, userAgentForVersion(version), versionfeed.Default.IsExplicit(versionChannel)
}

// sessionID is stable for one account and one transcript so upstream prompt
// cache can stick to the conversation. It anchors on the gateway conversation
// key (header/body session id); when the client sends none it falls back to a
// stable content seed (model + tools + system prefix + first user turn).
// Hashing the whole history here would rotate the id on every appended turn
// and split the cache lane, which is what this replaces.
func sessionID(ctx context.Context, accountID string, req *translate.ChatRequest) string {
	owner := strings.TrimSpace(accountID)
	if conv := strings.TrimSpace(providers.ConversationFromContext(ctx)); conv != "" {
		return hashSession(owner, conv)
	}
	seed := ""
	if req != nil {
		seed = translate.ContentSessionSeed(*req)
	}
	if seed == "" {
		return hashSession(owner, owner)
	}
	return hashSession(owner, seed)
}

func hashSession(owner, seed string) string {
	sum := sha256.Sum256([]byte("opencode-session|" + owner + "|" + seed))
	return hex.EncodeToString(sum[:])[:32]
}
