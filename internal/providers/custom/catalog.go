package custom

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// CatalogEntry is one model from GET {base}/models. OpenAI, Anthropic, and most
// compatible gateways share the standard data[].id envelope.
type CatalogEntry struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Object      string `json:"object"`

	// Declared limits. OpenAI-compatible relays spell these differently, so
	// every common spelling is read and the first positive value wins. A relay
	// that declares none leaves them at zero, which stays "nothing declared":
	// the gateway must not invent a window a generic endpoint never published.
	ContextWindow   int `json:"context_window"`
	ContextLength   int `json:"context_length"`
	MaxInputTokens  int `json:"max_input_tokens"`
	MaxOutputTokens int `json:"max_output_tokens"`
	MaxTokens       int `json:"max_tokens"`
}

// declaredCapabilities maps the limits an upstream catalog published onto the
// capability surface. Nothing is invented: an absent or non-positive field
// leaves the capability unset so clients see "unknown" rather than a guess.
func declaredCapabilities(entry CatalogEntry) providers.ModelCapabilities {
	caps := modelCapabilities()
	caps.ContextWindow = firstPositive(entry.ContextWindow, entry.ContextLength)
	caps.MaxOutput = firstPositive(entry.MaxOutputTokens, entry.MaxTokens)
	caps.PromptMaxTokens = firstPositive(entry.MaxInputTokens)
	return caps
}

func firstPositive(values ...int) int {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

type catalogEnvelope struct {
	Data []CatalogEntry `json:"data"`
}

const catalogTTL = 30 * time.Minute

// ParseCatalogJSON maps the upstream model list onto ModelInfo. Public and
// native ids stay equal; the control plane adds the custom/ route prefix.
func ParseCatalogJSON(raw []byte) ([]providers.ModelInfo, error) {
	raw = providers.NormalizeJSONBody(raw)
	var entries []CatalogEntry
	var envelope catalogEnvelope
	if err := json.Unmarshal(raw, &envelope); err == nil && len(envelope.Data) > 0 {
		entries = envelope.Data
	} else {
		var bare []CatalogEntry
		if err := json.Unmarshal(raw, &bare); err != nil {
			// Many OpenAI-compatible relays return a structured error object
			// instead of a catalog. Preserve its code/message as a typed
			// provider error so the runtime reports the real outage and the
			// executor can fail over instead of treating it as malformed JSON.
			if code, message := errorFields(string(raw)); code != "" || message != "" {
				return nil, newProviderError(http.StatusServiceUnavailable, string(raw))
			}
			return nil, fmt.Errorf("custom catalog: %w", err)
		}
		entries = bare
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("custom catalog empty")
	}
	models := make([]providers.ModelInfo, 0, len(entries))
	seen := map[string]struct{}{}
	for _, entry := range entries {
		id := strings.TrimSpace(entry.ID)
		if id == "" {
			continue
		}
		if _, dup := seen[strings.ToLower(id)]; dup {
			continue
		}
		seen[strings.ToLower(id)] = struct{}{}
		display := strings.TrimSpace(entry.DisplayName)
		if display == "" {
			display = id
		}
		models = append(models, providers.ModelInfo{
			NativeModel:  id,
			PublicModel:  id,
			DisplayName:  display,
			Capabilities: declaredCapabilities(entry),
		})
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("custom catalog produced no models")
	}
	return models, nil
}

// modelCapabilities declares only what a generic endpoint certainly supports
// once it serves chat: tools and image parts ride the same request body. The
// endpoint's reasoning dialect is unknown, so no effort levels are invented.
func modelCapabilities() providers.ModelCapabilities {
	return providers.ModelCapabilities{Tools: true, Images: true}
}

func manualModels(credential Credential) []providers.ModelInfo {
	models := make([]providers.ModelInfo, 0, len(credential.Models))
	for _, id := range NormalizeModels(credential.Models) {
		models = append(models, providers.ModelInfo{
			NativeModel:  id,
			PublicModel:  id,
			DisplayName:  id,
			Capabilities: modelCapabilities(),
		})
	}
	return models
}

// catalogWire picks the auth dialect for GET /models. Anthropic's route expects
// x-api-key and anthropic-version, not a Bearer token, so a protocol-explicit
// account must not be probed with OpenAI headers. Auto stays OpenAI: it is a
// per-model routing mode and the catalog endpoint is shared.
func catalogWire(credential Credential) translate.UpstreamProtocol {
	if protocol, err := NormalizeProtocol(credential.Protocol); err == nil && protocol == ProtocolAnthropic {
		return translate.UpstreamAnthropic
	}
	return translate.UpstreamOpenAI
}

func (c *Client) fetchCatalog(ctx context.Context, accountID string, credential Credential) ([]providers.ModelInfo, error) {
	base, err := credential.BaseURLValue()
	if err != nil {
		return nil, err
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, joinEndpoint(base, pathModels), nil)
	if err != nil {
		return nil, err
	}
	applyAuthHeaders(req.Header, credential, catalogWire(credential))
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	body = providers.NormalizeJSONBody(body)
	if resp.StatusCode >= 300 {
		return nil, newProviderError(resp.StatusCode, string(body))
	}
	return ParseCatalogJSON(body)
}

// Models implements providers.ModelCatalogProvider. A non-empty manual list is
// authoritative and skips the upstream call, so an endpoint without /models
// still serves a stable catalog. It is rebuilt on every call so an edited
// credential is visible immediately.
func (c *Client) Models(ctx context.Context, accountID string) ([]providers.ModelInfo, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if manual := manualModels(credential); len(manual) > 0 {
		return manual, nil
	}
	if models, ok := c.cachedModels(accountID, time.Now()); ok {
		return models, nil
	}
	models, err := c.fetchCatalog(ctx, accountID, credential)
	if err != nil {
		return nil, err
	}
	c.rememberModels(accountID, models, time.Now())
	return cloneModels(models), nil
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

func cloneModels(in []providers.ModelInfo) []providers.ModelInfo {
	if len(in) == 0 {
		return nil
	}
	out := make([]providers.ModelInfo, len(in))
	copy(out, in)
	return out
}

// joinEndpoint appends an OpenAI-style path without doubling a version
// segment. A base ending in /v1 (or /v1beta, /v4) gets the bare path; a bare
// origin gets the /v1 form. A base that already ends in the path is returned
// unchanged.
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
	digits := segment[1:]
	// Accept v1, v4, and pre-release spellings such as v1beta or v2alpha.
	if cut := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }); cut >= 0 {
		suffix := strings.ToLower(digits[cut:])
		if suffix != "beta" && suffix != "alpha" {
			return false
		}
		digits = digits[:cut]
	}
	if digits == "" {
		return false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
