package freemilk

import (
	"context"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

const catalogTTL = 10 * time.Minute

type catalogCache struct {
	mu        sync.Mutex
	accountID string
	fetchedAt time.Time
	models    []hostedModel
}

func (c *Client) Models(ctx context.Context, accountID string) ([]providers.ModelInfo, error) {
	models, err := c.catalog(ctx, accountID)
	if err != nil {
		return nil, err
	}
	out := make([]providers.ModelInfo, 0, len(models))
	for _, model := range models {
		if model.Format != "chat_completions" {
			continue
		}
		info := providers.ModelInfo{
			NativeModel: model.ID,
			PublicModel: model.ID,
			DisplayName: model.Name,
			Free:        model.Free,
			Capabilities: providers.ModelCapabilities{
				ContextWindow: model.ContextWindow,
				Tools:         true,
				Images:        model.Images,
				Reasoning:     model.Reasoning,
			},
		}
		if model.Reasoning {
			levels := []string{"low", "medium", "high"}
			info.Capabilities.ReasoningOptions = levels
			info.Capabilities.ReasoningOptionValues = append([]string(nil), levels...)
			info.Capabilities.ReasoningDefault = "high"
			info.Capabilities.ReasoningWire = providers.ReasoningWireFlatEffort
			info.Capabilities.CanDisableThinking = true
		}
		out = append(out, info)
	}
	return out, nil
}

func (c *Client) catalog(ctx context.Context, accountID string) ([]hostedModel, error) {
	c.catalogs.mu.Lock()
	cached := c.catalogs.accountID == accountID && time.Since(c.catalogs.fetchedAt) < catalogTTL && len(c.catalogs.models) > 0
	models := append([]hostedModel(nil), c.catalogs.models...)
	c.catalogs.mu.Unlock()
	if cached {
		return models, nil
	}
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, err
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, err
	}
	models, err = c.hostedCatalog(ctx, client, credential)
	if err != nil {
		return nil, err
	}
	c.catalogs.mu.Lock()
	c.catalogs.accountID = accountID
	c.catalogs.fetchedAt = time.Now()
	c.catalogs.models = append([]hostedModel(nil), models...)
	c.catalogs.mu.Unlock()
	return models, nil
}

func (c *Client) modeForAccount(ctx context.Context, accountID, model string) (string, bool) {
	models, err := c.catalog(ctx, accountID)
	if err != nil {
		return "", false
	}
	for _, hosted := range models {
		if hosted.ID == model && hosted.Mode != "" && hosted.Format == "chat_completions" {
			return hosted.Mode, true
		}
	}
	return "", false
}

func (c *Client) cachedModel(model string) (hostedModel, bool) {
	c.catalogs.mu.Lock()
	defer c.catalogs.mu.Unlock()
	for _, hosted := range c.catalogs.models {
		if hosted.ID == model {
			return hosted, true
		}
	}
	return hostedModel{}, false
}
