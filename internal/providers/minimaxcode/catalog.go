package minimaxcode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func (c *Client) Models(ctx context.Context, accountID string) ([]providers.ModelInfo, error) {
	c.mu.Lock()
	cached, ok := c.catalogs[accountID]
	c.mu.Unlock()
	if ok && c.now().Sub(cached.at) < catalogTTL && len(cached.models) > 0 {
		return cached.models, nil
	}
	models, err := c.fetchCatalogModels(ctx, accountID)
	if err != nil || len(models) == 0 {
		models = staticModels()
		err = nil
	}
	c.mu.Lock()
	c.catalogs[accountID] = catalogCache{models: models, at: c.now()}
	c.mu.Unlock()
	return models, err
}

func (c *Client) fetchCatalogModels(ctx context.Context, accountID string) ([]providers.ModelInfo, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, err
	}
	raw, status, err := c.catalogRequest(ctx, accountID, credential)
	if err != nil {
		return nil, err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		// The catalog is also the probe endpoint. A rotated/revoked bearer must
		// recover here instead of leaving the account marked unhealthy until a
		// chat or check-in happens to refresh it.
		refreshed, refreshErr := c.forceRefresh(ctx, accountID, credential.AccessToken)
		if refreshErr != nil {
			return nil, refreshErr
		}
		raw, status, err = c.catalogRequest(ctx, accountID, refreshed)
		if err != nil {
			return nil, err
		}
	}
	if status >= 300 {
		return nil, fmt.Errorf("minimaxcode model catalog failed (HTTP %d): %s", status, truncate(string(raw), 200))
	}
	return parseModels(raw)
}

func (c *Client) catalogRequest(ctx context.Context, accountID string, credential Credential) ([]byte, int, error) {
	endpoint := credential.agentBase() + modelsPath + "?region=" + urlQueryEscape(credential.region()) + "&buildEnv=prod"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+credential.AccessToken)
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("X-Mavis-Agent-Id", AgentID)
	req.Header.Set("Accept", "application/json")
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return raw, resp.StatusCode, nil
}

func parseModels(raw []byte) ([]providers.ModelInfo, error) {
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil {
		return nil, fmt.Errorf("minimaxcode model catalog is not valid json")
	}
	type modelEntry struct {
		id      string
		payload map[string]any
	}
	var entries []modelEntry
	addEntry := func(id string, value any) {
		model, ok := value.(map[string]any)
		if !ok {
			return
		}
		id = strings.TrimSpace(first(id, jsonStr(model, "model"), jsonStr(model, "id"), jsonStr(model, "model_name")))
		if id == "" {
			return
		}
		entries = append(entries, modelEntry{id: id, payload: model})
	}
	addModelList := func(value any) {
		switch models := value.(type) {
		case []any:
			for _, rawModel := range models {
				addEntry("", rawModel)
			}
		case map[string]any:
			// The live MiniMax Code catalog returns config.models as an object
			// keyed by model id, not as an array. Walk keys in a stable order so
			// the console does not reshuffle on every refresh.
			keys := make([]string, 0, len(models))
			for id := range models {
				keys = append(keys, id)
			}
			sort.Strings(keys)
			for _, id := range keys {
				addEntry(id, models[id])
			}
		}
	}

	if providersList, ok := payload["providers"].([]any); ok {
		for _, rawProvider := range providersList {
			provider, _ := rawProvider.(map[string]any)
			config, _ := provider["config"].(map[string]any)
			addModelList(config["models"])
			addModelList(provider["models"])
		}
	}
	if len(entries) == 0 {
		addModelList(payload["models"])
	}
	if len(entries) == 0 {
		addModelList(payload["data"])
	}

	models := make([]providers.ModelInfo, 0, len(entries))
	for _, entry := range entries {
		model := entry.payload
		capabilities := parseModelCapabilities(model)
		name := first(jsonStr(model, "display_name"), jsonStr(model, "name"), entry.id)
		models = append(models, providers.ModelInfo{
			NativeModel: entry.id, PublicModel: entry.id, DisplayName: name, Capabilities: capabilities,
		})
	}
	return models, nil
}

func parseModelCapabilities(model map[string]any) providers.ModelCapabilities {
	capabilities := providers.ModelCapabilities{Tools: true}
	if tool, ok := model["tool_call"].(bool); ok {
		capabilities.Tools = tool
	}
	if attachment, ok := model["attachment"].(bool); ok && attachment {
		capabilities.Images = true
	}
	if modalities, ok := model["modalities"].(map[string]any); ok {
		for _, raw := range anyList(modalities["input"]) {
			switch strings.ToLower(raw) {
			case "image", "video":
				capabilities.Images = true
			}
		}
	}
	if limit, ok := model["limit"].(map[string]any); ok {
		capabilities.ContextWindow = intValue(limit["context"])
		capabilities.MaxOutput = intValue(limit["output"])
	}
	if reasoning, ok := model["reasoning"].(bool); ok {
		capabilities.Reasoning = reasoning
	}
	applyThinkingCapabilities(&capabilities, model)
	return capabilities
}

// applyThinkingCapabilities translates the product catalog's thinking_config
// into the gateway's neutral reasoning vocabulary. MiniMax has two distinct
// modes:
//   - switchable (MiniMax-M3): thinking defaults off and can be turned on with
//     {"type":"adaptive"} or off with {"type":"disabled"}.
//   - forced_on (MiniMax-M3.1-Flash): thinking is always on and its depth is
//     selected through output_config.effort; a disabled request is rejected by
//     the upstream.
//
// Do not expose a depth ladder for a switchable model: the upstream treats
// every non-none effort as plain adaptive thinking, so advertising high or max
// would promise a depth the model does not provide.
func applyThinkingCapabilities(capabilities *providers.ModelCapabilities, model map[string]any) {
	config, _ := model["thinking_config"].(map[string]any)
	mode := strings.ToLower(jsonStr(config, "mode"))
	switch mode {
	case "switchable":
		capabilities.Reasoning = true
		capabilities.CanDisableThinking = true
		capabilities.ReasoningOptions = []string{"none", "medium"}
		capabilities.ReasoningDefault = "none"
		capabilities.ReasoningType = "toggle"
		capabilities.ReasoningWire = providers.ReasoningWireThinking
	case "forced_on":
		capabilities.Reasoning = true
		capabilities.CanDisableThinking = false
		capabilities.ReasoningOptions = []string{"low", "medium", "high", "xhigh", "max"}
		capabilities.ReasoningDefault = "max"
		capabilities.ReasoningType = "effort"
		capabilities.ReasoningWire = providers.ReasoningWireNested
	case "disabled":
		capabilities.Reasoning = false
	default:
		// Older catalog entries may omit thinking_config. Keep the explicit
		// reasoning flag from the payload, but do not invent a depth ladder.
		if capabilities.Reasoning {
			capabilities.ReasoningOptions = []string{"medium"}
			capabilities.ReasoningDefault = "medium"
			capabilities.ReasoningType = "toggle"
			capabilities.ReasoningWire = providers.ReasoningWireThinking
		}
	}
}

func anyList(raw any) []string {
	switch value := raw.(type) {
	case []any:
		out := make([]string, 0, len(value))
		for _, item := range value {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	case []string:
		return value
	default:
		return nil
	}
}

func intValue(raw any) int {
	switch value := raw.(type) {
	case float64:
		return int(value)
	case int:
		return value
	case int64:
		return int(value)
	case json.Number:
		n, _ := value.Int64()
		return int(n)
	default:
		return 0
	}
}

func staticModels() []providers.ModelInfo {
	models := make([]providers.ModelInfo, 0, len(knownModels))
	for _, id := range knownModels {
		models = append(models, providers.ModelInfo{
			NativeModel: id, PublicModel: id, DisplayName: staticDisplayName(id),
			Capabilities: staticModelCapabilities(id),
		})
	}
	return models
}

func staticDisplayName(id string) string {
	switch id {
	case "MiniMax-M3":
		return "M3"
	case "MiniMax-M3.1-Flash":
		return "M3.1-Flash"
	default:
		return id
	}
}

func staticModelCapabilities(id string) providers.ModelCapabilities {
	caps := providers.ModelCapabilities{
		Tools: true, Images: true, ContextWindow: 512000, MaxOutput: 128000,
	}
	switch id {
	case "MiniMax-M3":
		caps.Reasoning = true
		caps.CanDisableThinking = true
		caps.ReasoningOptions = []string{"none", "medium"}
		caps.ReasoningDefault = "none"
		caps.ReasoningType = "toggle"
		caps.ReasoningWire = providers.ReasoningWireThinking
	case "MiniMax-M3.1-Flash":
		caps.Reasoning = true
		caps.ReasoningOptions = []string{"low", "medium", "high", "xhigh", "max"}
		caps.ReasoningDefault = "max"
		caps.ReasoningType = "effort"
		caps.ReasoningWire = providers.ReasoningWireNested
	}
	return caps
}

func normalizedModelInfo(snapshot []providers.ModelInfo, requested string) (providers.ModelInfo, bool) {
	want := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(requested), ProviderID+"/"))
	if want == "" {
		return providers.ModelInfo{}, false
	}
	for _, info := range snapshot {
		if strings.ToLower(info.NativeModel) == want || strings.ToLower(info.PublicModel) == want {
			return info, true
		}
	}
	return providers.ModelInfo{}, false
}

func jsonStr(payload map[string]any, key string) string {
	value, _ := payload[key].(string)
	return strings.TrimSpace(value)
}

func urlQueryEscape(value string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, " ", "%20"), "/", "%2F")
}

var _ = time.Second
