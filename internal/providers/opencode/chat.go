package opencode

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func (c *Client) ChatStream(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	upstream, protocol, model, err := c.doChat(ctx, accountID, req)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	if protocol == protoChat {
		normalized, err := ensureChatSSE(upstream, model)
		if err != nil {
			return nil, providers.ResolvedChat{}, err
		}
		return normalized, providers.ResolvedChat{}, nil
	}
	pr, pw := io.Pipe()
	go func() {
		defer upstream.Body.Close()
		defer pw.Close()
		if err := translateStream(pw, upstream.Body, protocol, model); err != nil {
			_ = pw.CloseWithError(err)
		}
	}()
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "Cache-Control": []string{"no-cache"}},
		Body:       pr,
		Request:    upstream.Request,
	}, providers.ResolvedChat{}, nil
}

func (c *Client) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	upstream, protocol, model, err := c.doChat(ctx, accountID, req)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	upstream = providers.CollectedBody(upstream, c.streamIdleTimeout)
	var reader io.Reader
	if protocol == protoChat {
		normalized, err := ensureChatSSE(upstream, model)
		if err != nil {
			return providers.ChatOutcome{}, err
		}
		defer normalized.Body.Close()
		reader = normalized.Body
	} else {
		defer upstream.Body.Close()
		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			if err := translateStream(pw, upstream.Body, protocol, model); err != nil {
				_ = pw.CloseWithError(err)
			}
		}()
		defer pr.Close()
		reader = pr
	}
	return collectChatSSE(reader, model)
}

func (c *Client) doChat(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, string, string, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, "", "", err
	}
	account, err := c.account(ctx, accountID)
	if err != nil {
		return nil, "", "", err
	}
	model := modelID(req.Model)
	protocol, err := routeProtocol(account.ProviderRegion, model)
	if err != nil {
		return nil, "", "", err
	}
	payload, err := buildPayload(protocol, req, model, providers.DeclaredOutputCeiling(c.capsFor(accountID, model)))
	if err != nil {
		return nil, "", "", err
	}
	payload = applyEnginePrepare(ctx, payload)
	base, err := chatBase(account.ProviderRegion, credential)
	if err != nil {
		return nil, "", "", err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, joinEndpoint(base, pathForProtocol(protocol)), bytes.NewReader(payload))
	if err != nil {
		return nil, "", "", err
	}
	httpReq.Header.Set("Authorization", "Bearer "+credential.APIKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream, application/json")
	httpReq.Header.Set("User-Agent", userAgent())
	httpReq.Header.Set(headerSession, sessionID(ctx, accountID, &req))
	if protocol == protoAnthropic {
		httpReq.Header.Set(headerAPIKey, credential.APIKey)
		httpReq.Header.Set(headerAnthropicVersion, anthropicVersion)
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, "", "", err
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, "", "", &providers.Error{Kind: accounts.KindUnavailable, Status: http.StatusBadGateway, Message: err.Error()}
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return nil, "", "", newProviderError(resp.StatusCode, string(body))
	}
	return resp, protocol, model, nil
}

// ensureChatSSE turns a non-streaming Chat Completions JSON body into the
// SSE dialect the gateway relays. An upstream event stream is returned as-is.
func ensureChatSSE(resp *http.Response, model string) (*http.Response, error) {
	if resp == nil {
		return nil, errModelRequired()
	}
	ctype := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ctype, "text/event-stream") {
		return resp, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "data:") {
		resp.Body = io.NopCloser(strings.NewReader(trimmed + "\n"))
		resp.Header.Set("Content-Type", "text/event-stream")
		return resp, nil
	}
	sse, err := jsonCompletionToSSE(raw, model)
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(sse))
	resp.Header.Set("Content-Type", "text/event-stream")
	resp.ContentLength = -1
	return resp, nil
}
