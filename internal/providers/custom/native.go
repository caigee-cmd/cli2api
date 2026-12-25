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

// SupportsNativeEntry reports whether this account's credential speaks the wire
// behind entry. The custom adapter exposes every native slot, but each account
// pins one protocol (openai, anthropic, responses, or auto where the model
// prefix selects the wire), and the native methods return ErrUnsupported for
// accounts on another wire. Route hints consult this so an account on another
// wire takes the translated chat path instead of a native-only path that can
// only fail.
func (c *Client) SupportsNativeEntry(ctx context.Context, accountID string, entry providers.NativeEntry, model string) bool {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return false
	}
	protocol, _, err := resolveRoute(credential, model)
	if err != nil {
		return false
	}
	switch entry {
	case providers.NativeEntryChat:
		return protocol == translate.UpstreamOpenAI
	case providers.NativeEntryMessages:
		return protocol == translate.UpstreamAnthropic
	case providers.NativeEntryResponses:
		return protocol == translate.UpstreamResponses
	default:
		return false
	}
}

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
	body, err := buildNativeResponsesBody(req, upstreamModel)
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

func buildNativeResponsesBody(req *translate.NativeResponsesRequest, model string) ([]byte, error) {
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
	return json.Marshal(fields)
}
