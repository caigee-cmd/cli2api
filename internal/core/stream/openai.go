package stream

import (
	"bytes"
	"encoding/json"
	"strings"
)

// DeltaFinishReason parses finish_reason from an OpenAI chat SSE data line.
func DeltaFinishReason(line string) string {
	payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	if payload == "" || payload == "[DONE]" {
		return ""
	}
	var parsed struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal([]byte(payload), &parsed) != nil || len(parsed.Choices) == 0 {
		return ""
	}
	// Multiple choices can finish in one frame; a non-empty reason on any
	// choice is the turn's terminal signal for relay accounting.
	for _, choice := range parsed.Choices {
		if choice.FinishReason != "" {
			return choice.FinishReason
		}
	}
	return ""
}

// DeltaHasToken reports whether an OpenAI chat SSE data line carries visible
// content, reasoning, or tool_calls tokens.
func DeltaHasToken(line string) bool {
	payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	if payload == "" || payload == "[DONE]" {
		return false
	}
	var parsed struct {
		Choices []struct {
			Delta struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent json.RawMessage `json:"reasoning_content"`
				Refusal          json.RawMessage `json:"refusal"`
				ToolCalls        json.RawMessage `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if json.Unmarshal([]byte(payload), &parsed) != nil || len(parsed.Choices) == 0 {
		return false
	}
	for _, choice := range parsed.Choices {
		delta := choice.Delta
		if jsonHasText(delta.Content) || jsonHasText(delta.ReasoningContent) ||
			jsonHasText(delta.Refusal) || jsonHasArray(delta.ToolCalls) {
			return true
		}
	}
	return false
}

func jsonHasText(raw json.RawMessage) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.TrimSpace(text) != ""
	}
	var parts []any
	if json.Unmarshal(raw, &parts) == nil {
		return len(parts) > 0
	}
	return true
}

func jsonHasArray(raw json.RawMessage) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}
	var parts []any
	if json.Unmarshal(raw, &parts) != nil {
		return false
	}
	return len(parts) > 0
}

func firstInt(values ...*int) *int {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

// ParseUsageLine extracts token usage from an OpenAI chat SSE data line.
func ParseUsageLine(line string) (RelayStats, bool) {
	return ParseUsageLineWithSource(line, "")
}

// UsageKeyNeedle marks raw SSE payload bytes that may carry a top-level
// "usage" object. Content deltas skip the full decode when it is absent.
var UsageKeyNeedle = []byte(`"usage"`)

// FinishReasonNeedle marks raw SSE payload bytes that may carry a
// "finish_reason" member. Content deltas skip the full decode when it is
// absent, so the common token chunk costs one byte scan instead of a JSON
// unmarshal.
var FinishReasonNeedle = []byte(`"finish_reason"`)

// PayloadMayCarryUsage reports whether an SSE data payload can contain token
// accounting. It is a cheap byte scan, not a JSON parse: false negatives are
// impossible for a top-level, unescaped "usage" key.
func PayloadMayCarryUsage(payload []byte) bool {
	return bytes.Contains(payload, UsageKeyNeedle)
}

// PayloadMayCarryFinishReason reports whether an SSE data payload can contain
// a finish_reason member. A false positive only costs one extra parse.
func PayloadMayCarryFinishReason(payload []byte) bool {
	return bytes.Contains(payload, FinishReasonNeedle)
}

// StringMayCarryUsage is PayloadMayCarryUsage for an SSE line that is still a
// string, so relay loops do not allocate a []byte copy per frame.
func StringMayCarryUsage(line string) bool {
	return strings.Contains(line, `"usage"`)
}

// StringMayCarryFinishReason is PayloadMayCarryFinishReason for an SSE line
// that is still a string.
func StringMayCarryFinishReason(line string) bool {
	return strings.Contains(line, `"finish_reason"`)
}

// ParseUsageLineWithSource is ParseUsageLine plus a default source for usage
// frames that carry token accounting but omit source. An explicit source always
// wins; empty usage objects stay sourceless so estimation paths keep their
// existing semantics.
func ParseUsageLineWithSource(line, defaultSource string) (RelayStats, bool) {
	payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	if payload == "" || payload == "[DONE]" {
		return RelayStats{}, false
	}
	return ParseUsagePayloadWithSource([]byte(payload), defaultSource)
}

// ParseUsagePayloadWithSource decodes an SSE data payload that has already had
// its "data:" prefix removed and been trimmed, so hot relay paths do not build
// a throwaway line string per frame.
func ParseUsagePayloadWithSource(payload []byte, defaultSource string) (RelayStats, bool) {
	if len(payload) == 0 || string(payload) == "[DONE]" {
		return RelayStats{}, false
	}
	var parsed struct {
		Model string `json:"model"`
		Usage *struct {
			PromptTokens             *int     `json:"prompt_tokens"`
			CompletionTokens         *int     `json:"completion_tokens"`
			CacheReadTokens          *int     `json:"cache_read_tokens"`
			CacheReadInputTokens     *int     `json:"cache_read_input_tokens"`
			CachedTokens             *int     `json:"cached_tokens"`
			CachedContentTokenCount  *int     `json:"cached_content_token_count"`
			CacheWriteTokens         *int     `json:"cache_write_tokens"`
			CacheCreationInputTokens *int     `json:"cache_creation_input_tokens"`
			PromptCacheHitTokens     *int     `json:"prompt_cache_hit_tokens"`
			Source                   string   `json:"source"`
			Credits                  *float64 `json:"credits"`
			Credit                   *float64 `json:"credit"`
			PromptDetails            struct {
				CachedTokens *int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			InputDetails struct {
				CachedTokens     *int `json:"cached_tokens"`
				CacheWriteTokens *int `json:"cache_write_tokens"`
			} `json:"input_tokens_details"`
			OutputDetails struct {
				ReasoningTokens *int `json:"reasoning_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(payload, &parsed); err != nil || parsed.Usage == nil {
		return RelayStats{}, false
	}
	credits := parsed.Usage.Credits
	if credits == nil {
		credits = parsed.Usage.Credit
	}
	cacheRead := firstInt(
		parsed.Usage.CacheReadTokens,
		parsed.Usage.CacheReadInputTokens,
		parsed.Usage.PromptDetails.CachedTokens,
		parsed.Usage.InputDetails.CachedTokens,
		parsed.Usage.PromptCacheHitTokens,
		parsed.Usage.CachedTokens,
		parsed.Usage.CachedContentTokenCount,
	)
	cacheWrite := firstInt(parsed.Usage.CacheWriteTokens, parsed.Usage.CacheCreationInputTokens, parsed.Usage.InputDetails.CacheWriteTokens)
	cachedTokens := firstInt(parsed.Usage.PromptDetails.CachedTokens, parsed.Usage.InputDetails.CachedTokens, cacheRead)
	source := strings.TrimSpace(parsed.Usage.Source)
	hasUsage := parsed.Usage.PromptTokens != nil || parsed.Usage.CompletionTokens != nil ||
		cacheRead != nil || cacheWrite != nil || cachedTokens != nil ||
		parsed.Usage.OutputDetails.ReasoningTokens != nil || credits != nil
	if source == "" && hasUsage {
		source = strings.TrimSpace(defaultSource)
	}
	return RelayStats{
		PromptTokens:     parsed.Usage.PromptTokens,
		CompletionTokens: parsed.Usage.CompletionTokens,
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: cacheWrite,
		CachedTokens:     cachedTokens,
		ReasoningTokens:  parsed.Usage.OutputDetails.ReasoningTokens,
		UsageSource:      source,
		Credits:          credits,
		Model:            parsed.Model,
	}, true
}
