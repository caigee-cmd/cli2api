package opencode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/versionfeed"
)

// CatalogEntry is one model from GET {base}/models.
type CatalogEntry struct {
	ID            string `json:"id"`
	ContextWindow int    `json:"context_window"`
	// Cost is the upstream price block. Prices stay pointers so an absent cost
	// block is not mistaken for a zero (free) price.
	Cost struct {
		Text struct {
			Input struct {
				Price *float64 `json:"price"`
			} `json:"input"`
			Output struct {
				Price *float64 `json:"price"`
			} `json:"output"`
		} `json:"text"`
	} `json:"cost"`
}

type catalogEnvelope struct {
	Data []CatalogEntry `json:"data"`
}

const catalogTTL = 30 * time.Minute

// ParseCatalogJSON maps the upstream model list onto ModelInfo. Public and
// native ids stay equal so a client can request the id OpenCode published.
// Gemini and System One ids are dropped: this adapter does not call those
// endpoints.
func ParseCatalogJSON(raw []byte) ([]providers.ModelInfo, error) {
	var env catalogEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("opencode catalog: %w", err)
	}
	if len(env.Data) == 0 {
		return nil, fmt.Errorf("opencode catalog empty")
	}
	models := make([]providers.ModelInfo, 0, len(env.Data))
	seen := map[string]struct{}{}
	for _, entry := range env.Data {
		id := strings.TrimSpace(entry.ID)
		if id == "" || unsupportedModel(normalizeModel(id)) {
			continue
		}
		key := strings.ToLower(id)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		caps := providers.ModelCapabilities{Tools: true}
		if entry.ContextWindow > 0 {
			caps.ContextWindow = entry.ContextWindow
		}
		if strings.Contains(key, "vision") {
			caps.Images = true
		}
		models = append(models, providers.ModelInfo{
			NativeModel:  id,
			PublicModel:  id,
			DisplayName:  id,
			Free:         entry.isFree(),
			Capabilities: caps,
		})
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("opencode catalog produced no models")
	}
	return models, nil
}

// isFree reports whether the upstream prices a model at zero on both input and
// output. An absent or partial cost block is not free: unknown pricing must not
// be treated as free, or an account with an exhausted quota would be routed a
// paid model.
func (e CatalogEntry) isFree() bool {
	in := e.Cost.Text.Input.Price
	out := e.Cost.Text.Output.Price
	return in != nil && out != nil && *in == 0 && *out == 0
}

func (c *Client) fetchCatalog(ctx context.Context, accountID, region string, credential Credential) ([]providers.ModelInfo, error) {
	base, err := chatBase(region, credential)
	if err != nil {
		return nil, err
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, err
	}
	version, agent, explicit := catalogUserAgent()
	versionfeed.WarmAsync(versionChannel)
	fetchModels := func(requestAgent string) ([]providers.ModelInfo, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, joinEndpoint(base, pathModels), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+credential.APIKey)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", requestAgent)
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 300 {
			return nil, newProviderError(resp.StatusCode, string(body))
		}
		return ParseCatalogJSON(body)
	}

	models, err := fetchModels(agent)
	if err != nil && !explicit && version != ClientVersion {
		fallbackModels, fallbackErr := fetchModels(userAgentForVersion(ClientVersion))
		if fallbackErr == nil {
			versionfeed.ReportCatalogResult(versionChannel, version, false)
			versionfeed.ReportCatalogResult(versionChannel, ClientVersion, true)
			return fallbackModels, nil
		}
		return nil, fallbackErr
	}
	if err == nil && version != "" {
		versionfeed.ReportCatalogResult(versionChannel, version, true)
	}
	return models, err
}

// Models implements providers.ModelCatalogProvider.
func (c *Client) Models(ctx context.Context, accountID string) ([]providers.ModelInfo, error) {
	if models, ok := c.cachedModels(accountID, time.Now()); ok {
		return models, nil
	}
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, err
	}
	account, err := c.account(ctx, accountID)
	if err != nil {
		return nil, err
	}
	models, err := c.fetchCatalog(ctx, accountID, account.ProviderRegion, credential)
	if err != nil {
		return nil, err
	}
	c.rememberModels(accountID, models, time.Now())
	return cloneModels(models), nil
}

// capsFor returns the cached catalog capabilities for one model id. It reads
// only what is already cached: chat never blocks on a catalog refresh to learn
// a ceiling, and a cold or missing entry yields the zero value, which callers
// read as "nothing declared".
func (c *Client) capsFor(accountID, model string) providers.ModelCapabilities {
	key := strings.ToLower(strings.TrimSpace(model))
	if key == "" {
		return providers.ModelCapabilities{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.catalogs[accountID]
	if !ok {
		return providers.ModelCapabilities{}
	}
	for _, info := range entry.models {
		if strings.ToLower(strings.TrimSpace(info.NativeModel)) == key ||
			strings.ToLower(strings.TrimSpace(info.PublicModel)) == key {
			return info.Capabilities
		}
	}
	return providers.ModelCapabilities{}
}

func (c *Client) cachedModels(accountID string, now time.Time) ([]providers.ModelInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.catalogs[accountID]
	if !ok || len(entry.models) == 0 || now.Sub(entry.at) > catalogTTL {
		return nil, false
	}
	return cloneModels(entry.models), true
}

func (c *Client) rememberModels(accountID string, models []providers.ModelInfo, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.catalogs == nil {
		c.catalogs = map[string]catalogCache{}
	}
	c.catalogs[accountID] = catalogCache{models: cloneModels(models), at: at}
}

func cloneModels(in []providers.ModelInfo) []providers.ModelInfo {
	if len(in) == 0 {
		return nil
	}
	out := make([]providers.ModelInfo, len(in))
	copy(out, in)
	return out
}

// joinEndpoint appends an OpenAI-style path without doubling /v1.
func joinEndpoint(base, endpoint string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	endpoint = "/" + strings.TrimLeft(strings.TrimSpace(endpoint), "/")
	relative := strings.TrimPrefix(endpoint, "/v1")
	lower := strings.ToLower(base)
	if strings.HasSuffix(lower, endpoint) || strings.HasSuffix(lower, relative) {
		return base
	}
	if hasVersionSuffix(lower) {
		return base + relative
	}
	return base + endpoint
}

func hasVersionSuffix(base string) bool {
	slash := strings.LastIndex(base, "/")
	if slash < 0 || slash == len(base)-1 {
		return false
	}
	segment := base[slash+1:]
	if len(segment) < 2 || segment[0] != 'v' {
		return false
	}
	for _, r := range segment[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// usageURL is {origin}/v1/usage for both /zen/go/v1 and /zen/v1 bases.
func usageURL(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	base = strings.TrimSuffix(base, "/v1")
	return base + "/v1" + pathUsage
}
