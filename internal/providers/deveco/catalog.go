package deveco

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

type catalogCache struct {
	models   []providers.ModelInfo
	at       time.Time
	failedAt time.Time
	hasGood  bool
}

// Models returns the deveco model list. It reads the live /codeGenie/modelConfig
// catalog (cached for an hour); a failed refresh keeps the last successful
// catalog and cools down 30s after the attempt. The static fallback is used
// only when nothing has ever been fetched.
func (c *Client) Models(ctx context.Context, accountID string) ([]providers.ModelInfo, error) {
	if models, ok := c.cachedCatalog(accountID); ok {
		return models, nil
	}
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, err
	}
	models, err := c.fetchCatalog(ctx, accountID, credential)
	if err != nil {
		if fallback, ok := c.lastGoodCatalog(accountID); ok {
			return fallback, nil
		}
		return c.staticFallback(), nil
	}
	c.storeCatalog(accountID, models)
	return models, nil
}

func (c *Client) cachedCatalog(accountID string) ([]providers.ModelInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cache := c.catalogs[accountID]
	if cache.hasGood && time.Since(cache.at) < catalogTTL {
		return append([]providers.ModelInfo(nil), cache.models...), true
	}
	if !cache.hasGood && !cache.failedAt.IsZero() && time.Since(cache.failedAt) < catalogRetryCooldown {
		return nil, false
	}
	return nil, false
}

func (c *Client) lastGoodCatalog(accountID string) ([]providers.ModelInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cache := c.catalogs[accountID]
	if cache.hasGood {
		return append([]providers.ModelInfo(nil), cache.models...), true
	}
	return nil, false
}

func (c *Client) storeCatalog(accountID string, models []providers.ModelInfo) {
	c.mu.Lock()
	c.catalogs[accountID] = catalogCache{models: append([]providers.ModelInfo(nil), models...), at: time.Now(), hasGood: true}
	c.mu.Unlock()
}

func (c *Client) markCatalogFailed(accountID string) {
	c.mu.Lock()
	cache := c.catalogs[accountID]
	cache.failedAt = time.Now()
	c.catalogs[accountID] = cache
	c.mu.Unlock()
}

// staticFallback is the cold-start model list before any modelConfig fetch.
func (c *Client) staticFallback() []providers.ModelInfo {
	out := make([]providers.ModelInfo, 0, len(staticModels))
	for _, seed := range staticModels {
		capability := providers.ModelCapabilities{
			ContextWindow: seed.Context,
			MaxOutput:     seed.Output,
			Tools:         true,
			Images:        seed.Images,
			Reasoning:     seed.Reasoning,
		}
		if seed.Reasoning && len(seed.Levels) > 0 {
			capability.ReasoningOptions = append([]string(nil), seed.Levels...)
			capability.ReasoningOptionValues = append([]string(nil), seed.Levels...)
			capability.ReasoningDefault = seed.Default
			capability.ReasoningWire = providers.ReasoningWireFlatEffort
		}
		out = append(out, providers.ModelInfo{
			NativeModel:  seed.ID,
			PublicModel:  seed.ID,
			DisplayName:  seed.ID,
			Capabilities: capability,
		})
	}
	return out
}

// modelConfigResponse is the subset of /codeGenie/modelConfig we read.
type modelConfigResponse struct {
	Code int `json:"code"`
	Body struct {
		InnerModels []struct {
			TaskDefaultModelMap struct {
				Blacklist string `json:"blacklist"`
			} `json:"task_default_model_map"`
			ModelConfigs []modelConfigRaw `json:"model_configs"`
		} `json:"inner_models"`
	} `json:"body"`
}

type modelConfigRaw struct {
	ModelID       string          `json:"model_id"`
	ThinkingMode  string          `json:"thinking_mode"`
	InputModal    []string        `json:"input_modalities"`
	ContextWindow int             `json:"context_window"`
	Output        json.RawMessage `json:"output"`
	ToolCallMode  string          `json:"tool_call_mode"`
	Reasoning     json.RawMessage `json:"reasoning_effort"`
}

func (c *Client) fetchCatalog(ctx context.Context, accountID string, credential Credential) ([]providers.ModelInfo, error) {
	url := c.base() + modelConfigPath + fmt.Sprintf("?localVersion=0&pluginVersion=CLI.%s", clientVersion)
	raw, status, err := c.do(ctx, accountID, http.MethodGet, url, nil, func(h http.Header) {
		h.Set("Authorization", "Bearer "+credential.AccessToken)
		h.Set("Content-Type", "application/json")
	})
	if err != nil {
		c.markCatalogFailed(accountID)
		return nil, err
	}
	if status >= 300 {
		c.markCatalogFailed(accountID)
		return nil, fmt.Errorf("deveco modelConfig: HTTP %d", status)
	}
	var parsed modelConfigResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		c.markCatalogFailed(accountID)
		return nil, fmt.Errorf("deveco modelConfig: invalid json")
	}
	if parsed.Code != 200 {
		c.markCatalogFailed(accountID)
		return nil, fmt.Errorf("deveco modelConfig: code %d", parsed.Code)
	}
	blacklist := map[string]bool{}
	for _, group := range parsed.Body.InnerModels {
		for _, id := range strings.Split(group.TaskDefaultModelMap.Blacklist, ",") {
			if id = strings.TrimSpace(id); id != "" {
				blacklist[id] = true
			}
		}
	}
	out := make([]providers.ModelInfo, 0)
	for _, group := range parsed.Body.InnerModels {
		for _, config := range group.ModelConfigs {
			if blacklist[config.ModelID] {
				continue
			}
			out = append(out, modelInfoFromConfig(config))
		}
	}
	if len(out) == 0 {
		c.markCatalogFailed(accountID)
		return nil, fmt.Errorf("deveco modelConfig returned no models")
	}
	return out, nil
}

func modelInfoFromConfig(config modelConfigRaw) providers.ModelInfo {
	capability := providers.ModelCapabilities{
		ContextWindow: config.ContextWindow,
		MaxOutput:     parseOutputLimit(config.Output),
		Tools:         config.ToolCallMode == "tool_calls",
		Images:        hasModality(config.InputModal, "image"),
		Reasoning:     config.ThinkingMode == "on",
	}
	if capability.Reasoning {
		levels, defaultLevel := parseReasoningEfforts(config.Reasoning)
		if len(levels) > 0 {
			capability.ReasoningOptions = append([]string(nil), levels...)
			capability.ReasoningOptionValues = append([]string(nil), levels...)
			capability.ReasoningDefault = defaultLevel
			capability.ReasoningWire = providers.ReasoningWireFlatEffort
		}
	}
	return providers.ModelInfo{
		NativeModel:  config.ModelID,
		PublicModel:  config.ModelID,
		DisplayName:  config.ModelID,
		Capabilities: capability,
	}
}

func hasModality(values []string, want string) bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), want) {
			return true
		}
	}
	return false
}

func parseOutputLimit(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return n
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		s = strings.TrimSpace(s)
		var parsed int
		_, err := fmt.Sscanf(s, "%d", &parsed)
		if err == nil {
			return parsed
		}
	}
	return 0
}

// parseReasoningEfforts accepts the cloud's reasoning_effort JSON: the current
// {level:[...],default:"..."} object and the rollout-era plain array.
func parseReasoningEfforts(raw json.RawMessage) (levels []string, defaultLevel string) {
	if len(raw) == 0 {
		return nil, ""
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		// Some payloads may already be an object, not a JSON string.
		text = string(raw)
	}
	text = strings.TrimSpace(text)
	if text == "" || text == "null" {
		return nil, ""
	}
	var plain []string
	if json.Unmarshal([]byte(text), &plain) == nil {
		return cleanLevels(plain), ""
	}
	var obj struct {
		Level   []string `json:"level"`
		Default string   `json:"default"`
	}
	if json.Unmarshal([]byte(text), &obj) == nil {
		levels = cleanLevels(obj.Level)
		for _, level := range levels {
			if level == obj.Default {
				defaultLevel = level
				break
			}
		}
		return levels, defaultLevel
	}
	return nil, ""
}

func cleanLevels(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			out = append(out, value)
		}
	}
	return out
}
