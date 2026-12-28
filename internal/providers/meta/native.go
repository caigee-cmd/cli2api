package meta

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/policy"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// ResponsesStream sends the client's original Responses body to api.meta.ai
// after encrypted_content shape validation/passthrough.
func (c *Client) ResponsesStream(ctx context.Context, accountID string, req *translate.NativeResponsesRequest, options providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	model := strings.TrimSpace(options.Model)
	if model == "" {
		model = req.Model()
	}
	body, resolved, err := buildNativeBody(ctx, accountID, req, options, capsFor(model))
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
		base := credential.ChatBaseURL()
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+ResponsesPath, bytes.NewReader(body))
		if err != nil {
			return nil, providers.ResolvedChat{}, err
		}
		setChatHeaders(httpReq.Header, credential.Bearer())
		resp, err := client.Do(httpReq)
		if err != nil {
			return nil, providers.ResolvedChat{}, err
		}
		if isAuthStatus(resp.StatusCode) && !authRetried && canRemint(credential) {
			errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			fresh, remintErr := c.forceRemint(ctx, accountID, credential.Bearer())
			if remintErr == nil {
				credential = fresh
				authRetried = true
				continue
			}
			return nil, providers.ResolvedChat{}, classifiedError(resp.StatusCode, errBody)
		}
		if resp.StatusCode >= 300 {
			errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			return nil, providers.ResolvedChat{}, classifiedError(resp.StatusCode, errBody)
		}
		return resp, resolved, nil
	}
}

func buildNativeBody(ctx context.Context, accountID string, req *translate.NativeResponsesRequest, options providers.RequestOptions, caps providers.ModelCapabilities) ([]byte, providers.ResolvedChat, error) {
	fields := req.Fields()
	model := strings.TrimSpace(options.Model)
	if model == "" {
		model = req.Model()
	}
	if model != "" {
		encoded, _ := json.Marshal(model)
		fields["model"] = encoded
	}
	outputRequest := translate.ChatRequest{MaxCompletionTokens: fields["max_output_tokens"]}
	if limit := providers.ResolveMaxOutputTokens(outputRequest, caps.MaxOutput, 0); limit > 0 {
		fields["max_output_tokens"], _ = json.Marshal(limit)
	}
	resolved := providers.ResolvedChat{}
	if level := providers.ResolveReasoningLevel(req.RequestedReasoningEffort(), caps); level != "" {
		reasoning, err := withReasoningEffort(fields["reasoning"], level)
		if err != nil {
			return nil, providers.ResolvedChat{}, err
		}
		fields["reasoning"] = reasoning
		resolved.ReasoningLevel = level
	}
	ensurePromptCacheKey(fields, ctx, accountID)
	// Protocol: Responses relay always streams. Omit silent; false → override.
	policy.ForceStreamTrueRaw("meta", fields)
	body, err := json.Marshal(fields)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	return sanitizeEncryptedContent(body), resolved, nil
}

// ensurePromptCacheKey keeps a caller prompt_cache_key and otherwise fills a
// stable conversation-scoped (else account-scoped) key so multi-turn Muse
// prefixes stay on one cache lane — same contract as Codex.
func ensurePromptCacheKey(fields map[string]json.RawMessage, ctx context.Context, accountID string) {
	if fields == nil {
		return
	}
	if raw, ok := fields["prompt_cache_key"]; ok {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 && string(trimmed) != "null" && string(trimmed) != `""` {
			return
		}
	}
	id := sessionIDFor(ctx, accountID)
	if id == "" {
		return
	}
	encoded, err := json.Marshal(id)
	if err != nil {
		return
	}
	fields["prompt_cache_key"] = encoded
}

// sessionIDFor mirrors Codex: conversation key when sticky/prepare set one,
// otherwise a stable account-scoped id for one-shot traffic.
func sessionIDFor(ctx context.Context, accountID string) string {
	accountID = strings.TrimSpace(accountID)
	if conv := strings.TrimSpace(providers.ConversationFromContext(ctx)); conv != "" {
		sum := sha256.Sum256([]byte("cli2api:meta:" + accountID + "|" + conv))
		return uuidFromSum(sum[:])
	}
	if accountID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("cli2api:meta:" + accountID))
	return uuidFromSum(sum[:])
}

func uuidFromSum(sum []byte) string {
	if len(sum) < 16 {
		sum = append(sum, make([]byte, 16-len(sum))...)
	}
	hexSum := hex.EncodeToString(sum[:16])
	return fmt.Sprintf("%s-%s-%s-%s-%s", hexSum[0:8], hexSum[8:12], hexSum[12:16], hexSum[16:20], hexSum[20:32])
}

func withReasoningEffort(raw json.RawMessage, level string) (json.RawMessage, error) {
	obj := map[string]any{}
	if len(raw) > 0 && string(raw) != "null" {
		_ = json.Unmarshal(raw, &obj)
	}
	obj["effort"] = level
	return json.Marshal(obj)
}
