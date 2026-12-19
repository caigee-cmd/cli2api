package meta

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func (c *Client) chatRequest(ctx context.Context, credential Credential, req translate.ChatRequest, accountID string) (*http.Request, providers.ResolvedChat, error) {
	model := strings.TrimSpace(req.Model)
	caps := capsFor(model)
	if len(req.ReasoningEffort) == 0 {
		if locked := providers.LockedReasoningDefault(caps); locked != "" {
			req.ReasoningEffort = []byte(`"` + locked + `"`)
		}
	}
	body, resolved, err := buildBody(ctx, accountID, req, caps)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	base := credential.ChatBaseURL()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+ResponsesPath, bytes.NewReader(body))
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	setChatHeaders(httpReq.Header, credential.Bearer())
	return httpReq, resolved, nil
}

func (c *Client) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	client.Timeout = 0
	authRetried := false
	for {
		httpReq, resolved, err := c.chatRequest(ctx, credential, req, accountID)
		if err != nil {
			return providers.ChatOutcome{}, err
		}
		resp, err := client.Do(httpReq)
		if err != nil {
			return providers.ChatOutcome{}, err
		}
		if isAuthStatus(resp.StatusCode) && !authRetried && canRemint(credential) {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			fresh, remintErr := c.forceRemint(ctx, accountID, credential.Bearer())
			if remintErr == nil {
				credential = fresh
				authRetried = true
				continue
			}
			return providers.ChatOutcome{}, classifiedError(resp.StatusCode, body)
		}
		if resp.StatusCode >= 300 {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			return providers.ChatOutcome{}, classifiedError(resp.StatusCode, body)
		}
		resp = providers.CollectedBody(resp, c.streamIdleTimeout)
		defer resp.Body.Close()
		outcome, err := aggregate(resp.Body, req.Model)
		if err != nil {
			return providers.ChatOutcome{}, err
		}
		outcome.ReasoningLevel = resolved.ReasoningLevel
		return outcome, nil
	}
}

func (c *Client) ChatStream(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	client.Timeout = 0
	authRetried := false
	for {
		httpReq, resolved, err := c.chatRequest(ctx, credential, req, accountID)
		if err != nil {
			return nil, providers.ResolvedChat{}, err
		}
		resp, err := client.Do(httpReq)
		if err != nil {
			return nil, providers.ResolvedChat{}, err
		}
		if isAuthStatus(resp.StatusCode) && !authRetried && canRemint(credential) {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			fresh, remintErr := c.forceRemint(ctx, accountID, credential.Bearer())
			if remintErr == nil {
				credential = fresh
				authRetried = true
				continue
			}
			return nil, providers.ResolvedChat{}, classifiedError(resp.StatusCode, body)
		}
		if resp.StatusCode >= 300 {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			return nil, providers.ResolvedChat{}, classifiedError(resp.StatusCode, body)
		}
		stream, err := rewriteStream(resp.Body, req.Model)
		if err != nil {
			resp.Body.Close()
			return nil, providers.ResolvedChat{}, err
		}
		resp.Body = &responseBody{Reader: stream.Reader, closer: resp.Body}
		return resp, resolved, nil
	}
}
