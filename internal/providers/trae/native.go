package trae

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// ChatStreamRaw rebuilds Solo from the client's OpenAI chat JSON map so
// top_p/stop/unknown members survive. PreferNativeChat stays false for
// DialectSolo; the executor calls this on the proprietary raw-ish path when a
// raw body is present. Empty/invalid raw returns ErrUnsupported so the slim
// ChatStream path remains the fallback.
func (c *Client) ChatStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	raw, _ = translate.SanitizeOpenAIChatBody(raw)
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	model := strings.TrimSpace(options.Model)
	if model == "" {
		model = strings.TrimSpace(req.Model)
	}
	if model != "" {
		obj["model"] = model
		req.Model = model
	}
	httpReq, resolved, err := c.soloChatHTTPRequest(ctx, credential, obj, req, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	client.Timeout = 0
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return nil, providers.ResolvedChat{}, classifiedError(resp.StatusCode, body)
	}
	streamResp, err := rewriteSoloStream(resp.Body, req.Model, c.newSessionUsageEnricher(ctx, client, credential, accountID))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	return streamResp, resolved, nil
}

// resolveMaxMode determines whether to send is_max_mode=1 for this request.
//
// Priority (highest first):
//  1. Explicit client request via req.IsMaxMode — the caller says yes or no.
//  2. Console-saved setting read through ModelSettingReader (canonical key).
//  3. Legacy ModelMaxModeReader fallback for stores that only implement the
//     older single-purpose interface.
//
// caps.MaxMode is a capability gate: if none of the above sources requests
// max mode, the field is not sent even when the model supports it.
func (c *Client) resolveMaxMode(ctx context.Context, accountID, model string, req translate.ChatRequest, caps providers.ModelCapabilities) bool {
	// 1. Explicit client request.
	if req.IsMaxMode != nil {
		return *req.IsMaxMode && caps.MaxMode
	}
	// 2. Console-saved setting via ModelSettingReader (canonical key).
	if sr, ok := c.store.(ModelSettingReader); ok {
		canonical := accounts.CanonicalModelID(model)
		if setting, err := sr.GetProviderModelSetting(ctx, "trae", canonical); err == nil && setting.MaxMode {
			return caps.MaxMode
		}
		return false
	}
	// 3. Legacy fallback: store implements only the older ModelMaxModeReader.
	if mr, ok := c.store.(ModelMaxModeReader); ok {
		canonical := accounts.CanonicalModelID(model)
		if on, err := mr.GetProviderModelMaxMode(ctx, "trae", canonical); err == nil && on {
			return caps.MaxMode
		}
	}
	return false
}

// soloChatHTTPRequest applies Solo prepareBodyObj + applySoloChatFields on a
// JSON map (raw-ish or rebuilt from ChatRequest) and marshals once.
func (c *Client) soloChatHTTPRequest(ctx context.Context, credential Credential, obj map[string]any, req translate.ChatRequest, accountID string) (*http.Request, providers.ResolvedChat, error) {
	if obj == nil {
		obj = map[string]any{}
	}
	model, _ := obj["model"].(string)
	model = strings.TrimSpace(model)
	if model == "" {
		model = strings.TrimSpace(req.Model)
	}
	if model != "" {
		obj["model"] = model
	}
	if err := prepareBodyObj(ctx, obj, c.sceneFor(model)); err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	resolved := providers.ResolvedChat{}
	caps := c.capsFor(model)
	if len(caps.ReasoningOptions) == 0 && !caps.MaxMode && accountID != "" {
		_, _ = c.Models(ctx, accountID)
		caps = c.capsFor(model)
	}
	maxMode := c.resolveMaxMode(ctx, accountID, model, req, caps)
	if !maxMode && req.IsMaxMode != nil && *req.IsMaxMode {
		log.Printf("trae model %q: max mode requested but catalog says unsupported; sending default context window", model)
	}
	applySoloChatFields(obj, req, maxMode, "", caps, credential.UID, providers.ConversationFromContext(ctx))
	resolved.ReasoningLevel = resolvedReasoningLevel(req, "", caps)
	rewritten, err := json.Marshal(obj)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		credential.ChatBase()+pathChat, bytes.NewReader(rewritten))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	SetChatHeaders(httpReq.Header, credential)
	return httpReq, resolved, nil
}
