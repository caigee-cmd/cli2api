package workbuddy

import (
	"context"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/versionfeed"
)

type catalogReasoning struct {
	Effort             string   `json:"effort"`
	DefaultEffort      string   `json:"defaultEffort"`
	SupportedEfforts   []string `json:"supportedEfforts"`
	CanDisableThinking *bool    `json:"canDisableThinking"`
	Summary            string   `json:"summary"`
}

type catalogContextWindow struct {
	DefaultLength    int   `json:"defaultLength"`
	SupportedLengths []int `json:"supportedLengths"`
}

type catalogModelEntry struct {
	ID                string               `json:"id"`
	Name              string               `json:"name"`
	Credits           string               `json:"credits"`
	MaxInputTokens    int                  `json:"maxInputTokens"`
	MaxOutputTokens   int                  `json:"maxOutputTokens"`
	Disabled          bool                 `json:"disabled"`
	OnlyReasoning     bool                 `json:"onlyReasoning"`
	SupportsReasoning bool                 `json:"supportsReasoning"`
	SupportsImages    bool                 `json:"supportsImages"`
	SupportsToolCall  bool                 `json:"supportsToolCall"`
	ContextWindow     catalogContextWindow `json:"contextWindow"`
	Reasoning         catalogReasoning     `json:"reasoning"`
}

func catalogModel(model catalogModelEntry) providers.ModelInfo {
	options := providers.UniqueReasoningOptions(model.Reasoning.SupportedEfforts)
	defaultLevel := providers.NormalizeReasoningLevel(model.Reasoning.DefaultEffort)
	if defaultLevel == "" {
		defaultLevel = providers.NormalizeReasoningLevel(model.Reasoning.Effort)
	}
	if len(options) == 0 && defaultLevel != "" {
		options = []string{defaultLevel}
	}
	if defaultLevel == "" && len(options) > 0 {
		defaultLevel = options[0]
	} else if defaultLevel != "" && !containsLevel(options, defaultLevel) {
		options = append([]string{defaultLevel}, options...)
	}
	canDisable := !model.OnlyReasoning
	if model.Reasoning.CanDisableThinking != nil {
		canDisable = *model.Reasoning.CanDisableThinking && !model.OnlyReasoning
	}
	if canDisable && (len(options) > 0 || model.SupportsReasoning) && !containsLevel(options, "none") {
		options = append([]string{"none"}, options...)
	}
	window, windowMax := contextWindows(model)
	credits := strings.TrimSpace(model.Credits)
	return providers.ModelInfo{
		NativeModel: model.ID,
		PublicModel: model.ID,
		DisplayName: model.Name,
		Credits:     credits,
		Free:        catalogCreditsFree(credits),
		Capabilities: providers.ModelCapabilities{
			ContextWindow:         window,
			ContextWindowMax:      windowMax,
			PromptMaxTokens:       model.MaxInputTokens,
			MaxOutput:             model.MaxOutputTokens,
			Tools:                 true,
			Images:                model.SupportsImages,
			Reasoning:             model.SupportsReasoning || len(options) > 0 || defaultLevel != "",
			ReasoningOptions:      options,
			ReasoningOptionValues: providers.UniqueReasoningOptionValues(model.Reasoning.SupportedEfforts),
			ReasoningDefault:      defaultLevel,
			ReasoningWire:         workbuddyReasoningWire(model.ID),
			CanDisableThinking:    canDisable,
		},
	}
}

// catalogCreditsFree reports whether the official credits text means free.
// Empty / unparseable strings stay non-free so Auto-style blanks are not
// inventively marked.
func catalogCreditsFree(credits string) bool {
	credits = strings.TrimSpace(credits)
	if credits == "" {
		return false
	}
	start := -1
	end := -1
	for i, r := range credits {
		if start < 0 {
			if r == '.' || unicode.IsDigit(r) {
				start = i
				end = i + 1
			}
			continue
		}
		if r == '.' || unicode.IsDigit(r) {
			end = i + 1
			continue
		}
		break
	}
	if start < 0 || end <= start {
		return false
	}
	value, err := strconv.ParseFloat(credits[start:end], 64)
	if err != nil {
		return false
	}
	return value == 0
}

func contextWindows(model catalogModelEntry) (int, int) {
	cap := model.MaxInputTokens
	seen := map[int]struct{}{}
	var lengths []int
	for _, value := range model.ContextWindow.SupportedLengths {
		if value <= 0 || (cap > 0 && value > cap) {
			continue
		}
		if _, dup := seen[value]; dup {
			continue
		}
		seen[value] = struct{}{}
		lengths = append(lengths, value)
	}
	for i := 0; i < len(lengths); i++ {
		for j := i + 1; j < len(lengths); j++ {
			if lengths[j] < lengths[i] {
				lengths[i], lengths[j] = lengths[j], lengths[i]
			}
		}
	}
	dev := model.ContextWindow.DefaultLength
	if dev <= 0 || (cap > 0 && dev > cap) || (len(lengths) > 0 && !containsWindow(lengths, dev)) {
		if len(lengths) > 0 {
			dev = lengths[0]
		} else {
			// maxInputTokens is an upper bound. It is not a safe default when
			// the catalog omitted the model's default/selectable window data.
			// Leave the default unknown so the control catalog can apply its
			// conservative model fallback instead of advertising the ceiling.
			dev = 0
		}
	}
	max := cap
	if len(lengths) > 0 {
		max = lengths[len(lengths)-1]
	}
	if max == dev {
		max = 0
	}
	return dev, max
}

func containsWindow(values []int, want int) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func containsLevel(options []string, level string) bool {
	for _, option := range options {
		if option == level {
			return true
		}
	}
	return false
}

const catalogTTL = 30 * time.Minute

type accountCatalog struct {
	started time.Time
	uid     string
	domain  string
	models  map[string]providers.ModelInfo
}

type catalogCallKey struct {
	accountID string
	uid       string
	domain    string
	version   string
}

type catalogCall struct {
	done   chan struct{}
	models []providers.ModelInfo
	err    error
}

func (c *Client) refreshCatalog(ctx context.Context, accountID string, credential Credential, started time.Time, reuseFresh bool) ([]providers.ModelInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	channel := catalogVersionChannel(credential.IsGlobal())
	key := catalogCallKey{
		accountID: accountID, uid: credential.UID, domain: credential.Domain,
		version: versionfeed.Get(channel),
	}
	c.mu.Lock()
	call := c.catalogCalls[key]
	if call == nil {
		if reuseFresh && c.catalogs[accountID].isFresh(credential) {
			c.mu.Unlock()
			return nil, nil
		}
		call = &catalogCall{done: make(chan struct{})}
		if c.catalogCalls == nil {
			c.catalogCalls = make(map[catalogCallKey]*catalogCall)
		}
		c.catalogCalls[key] = call
		// One canceled waiter must not interrupt another request's catalog
		// lookup. The budget allows both the current and fallback CLI version.
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*catalogTimeout)
		go func() {
			defer cancel()
			call.models, call.err = c.fetchModels(fetchCtx, accountID, credential, channel, key.version)
			if call.err == nil {
				c.rememberCatalog(accountID, credential, started, call.models)
			}
			c.mu.Lock()
			delete(c.catalogCalls, key)
			close(call.done)
			c.mu.Unlock()
		}()
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-call.done:
		return call.models, call.err
	}
}

func (c *Client) rememberCatalog(accountID string, credential Credential, started time.Time, models []providers.ModelInfo) {
	index := make(map[string]providers.ModelInfo, len(models)*2)
	for _, model := range models {
		for _, key := range []string{model.NativeModel, model.PublicModel} {
			if strings.TrimSpace(key) == "" {
				continue
			}
			index[key] = model
			index[strings.ToLower(key)] = model
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.catalogs == nil {
		c.catalogs = make(map[string]accountCatalog)
	}
	if c.catalogs[accountID].started.After(started) {
		return
	}
	cutoff := time.Now().Add(-catalogTTL)
	for id, catalog := range c.catalogs {
		if catalog.started.Before(cutoff) {
			delete(c.catalogs, id)
		}
	}
	c.catalogs[accountID] = accountCatalog{started: started, uid: credential.UID, domain: credential.Domain, models: index}
}

func (catalog accountCatalog) isFresh(credential Credential) bool {
	return catalog.uid == credential.UID && catalog.domain == credential.Domain && time.Since(catalog.started) < catalogTTL
}

func (c *Client) freshCatalog(accountID string, credential Credential) map[string]providers.ModelInfo {
	c.mu.Lock()
	catalog := c.catalogs[accountID]
	c.mu.Unlock()
	if catalog.isFresh(credential) {
		return catalog.models
	}
	return nil
}

func (c *Client) chatModel(ctx context.Context, accountID string, credential Credential, model string) providers.ModelInfo {
	catalog := c.freshCatalog(accountID, credential)
	if catalog == nil && accountID != "" {
		_, _ = c.refreshCatalog(ctx, accountID, credential, time.Now(), true)
		catalog = c.freshCatalog(accountID, credential)
	}
	// The published index is immutable, so the lookup stays outside the lock.
	key := strings.TrimSpace(model)
	info, ok := catalog[key]
	if !ok {
		info = catalog[accounts.CanonicalModelID(key)]
	}
	if strings.TrimSpace(info.NativeModel) == "" {
		info.NativeModel = model
	}
	return info
}
