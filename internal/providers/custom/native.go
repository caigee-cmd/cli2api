package custom

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/policy"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// ResponsesStream relays the client's original Responses body when this account
// speaks the Responses wire (explicit protocol=responses, or auto that resolves
// to responses/). Only model and stream are rewritten. Other protocols return
// ErrUnsupported so the executor can fall back to the translated chat path.
func (c *Client) ResponsesStream(ctx context.Context, accountID string, req *translate.NativeResponsesRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	if req == nil {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	model := strings.TrimSpace(options.Model)
	if model == "" {
		model = req.Model()
	}
	protocol, upstreamModel, err := resolveRoute(credential, model)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if protocol != translate.UpstreamResponses {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	body, err := buildNativeResponsesBody(req, upstreamModel, options.DropSystemPrompt)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	base, err := credential.BaseURLValue()
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, joinEndpoint(base, pathResponses), bytes.NewReader(body))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	applyAuthHeaders(httpReq.Header, credential, translate.UpstreamResponses)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream, application/json")
	httpReq.Header.Set("User-Agent", UserAgent)
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	resp, err := providers.DoWithFirstByteTimeout(client, httpReq, c.firstByteTimeout)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return nil, providers.ResolvedChat{}, newProviderError(resp.StatusCode, string(errBody))
	}
	resp.Body = providers.NewIdleBody(resp.Body, c.streamIdleTimeout)
	return resp, providers.ResolvedChat{}, nil
}

func buildNativeResponsesBody(req *translate.NativeResponsesRequest, model string, dropSystem bool) ([]byte, error) {
	fields := req.Fields()
	if strings.TrimSpace(model) != "" {
		encoded, err := json.Marshal(model)
		if err != nil {
			return nil, err
		}
		fields["model"] = encoded
	}
	// Protocol: native Responses relay always streams. Omit silent; false → override.
	policy.ForceStreamTrueRaw("custom", fields)
	if dropSystem {
		// Pass-through: omit instructions rather than inventing "".
		delete(fields, "instructions")
		input, err := dropNativeSystemInput(fields["input"])
		if err != nil {
			return nil, err
		}
		fields["input"] = input
	}
	return json.Marshal(fields)
}

func dropNativeSystemInput(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return raw, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, err
	}
	kept := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		var probe struct {
			Type string `json:"type"`
			Role string `json:"role"`
		}
		if json.Unmarshal(item, &probe) == nil && (probe.Type == "" || probe.Type == "message") {
			role := strings.ToLower(strings.TrimSpace(probe.Role))
			if role == "system" || role == "developer" {
				continue
			}
		}
		kept = append(kept, item)
	}
	return json.Marshal(kept)
}
