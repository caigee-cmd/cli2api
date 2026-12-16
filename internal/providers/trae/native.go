package trae

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"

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
	if options.DropSystemPrompt {
		dropRawSystemMessages(obj)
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
	streamResp, err := rewriteSoloStream(resp.Body, req.Model)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	return streamResp, resolved, nil
}

func dropRawSystemMessages(body map[string]any) {
	messages, ok := body["messages"].([]any)
	if !ok {
		return
	}
	kept := make([]any, 0, len(messages))
	for _, item := range messages {
		message, ok := item.(map[string]any)
		if !ok {
			kept = append(kept, item)
			continue
		}
		role, _ := message["role"].(string)
		if strings.EqualFold(strings.TrimSpace(role), "system") || strings.EqualFold(strings.TrimSpace(role), "developer") {
			continue
		}
		kept = append(kept, item)
	}
	body["messages"] = kept
}

// soloChatHTTPRequest applies Solo PrepareBody + applySoloChatFields on a JSON
// map (raw-ish or rebuilt from ChatRequest) and returns the upstream request.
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
	payload, err := json.Marshal(obj)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	rewritten := PrepareBody(payload, c.sceneFor(model))
	resolved := providers.ResolvedChat{}
	var prepared map[string]any
	if err := json.Unmarshal(rewritten, &prepared); err == nil {
		maxMode := false
		storedLevel := ""
		if req.IsMaxMode != nil {
			maxMode = *req.IsMaxMode
		}
		caps := c.capsFor(model)
		if setter, ok := c.store.(ModelSettingReader); ok {
			if stored, err := setter.GetProviderModelSetting(ctx, "trae", settingModelKey(model)); err == nil {
				if req.IsMaxMode == nil {
					maxMode = stored.MaxMode
				}
				storedLevel = stored.ReasoningEffort
			}
		} else if req.IsMaxMode == nil {
			if maxSetter, ok := c.store.(ModelMaxModeReader); ok {
				if stored, err := maxSetter.GetProviderModelMaxMode(ctx, "trae", settingModelKey(model)); err == nil {
					maxMode = stored
				}
			}
		}
		if len(caps.ReasoningOptions) == 0 && !caps.MaxMode && accountID != "" {
			_, _ = c.Models(ctx, accountID)
			caps = c.capsFor(model)
		}
		if maxMode && !caps.MaxMode {
			log.Printf("trae model %q: max mode requested but catalog says unsupported; sending default context window", model)
		}
		applySoloChatFields(prepared, req, maxMode, storedLevel, caps, credential.UID, providers.ConversationFromContext(ctx))
		resolved.ReasoningLevel = resolvedReasoningLevel(req, storedLevel, caps)
		if encoded, err := json.Marshal(prepared); err == nil {
			rewritten = encoded
		}
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		credential.ChatBase()+pathChat, bytes.NewReader(rewritten))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	SetChatHeaders(httpReq.Header, credential)
	return httpReq, resolved, nil
}
