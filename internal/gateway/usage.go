package gateway

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func BuildChatUsage(res executor.ChatResult) map[string]any {
	out := map[string]any{
		"prompt_tokens":     res.PromptTokens,
		"completion_tokens": res.CompletionTokens,
		"total_tokens":      res.PromptTokens + res.CompletionTokens,
	}
	// Pass-through: omit usage.source rather than inventing "estimate".
	if source := strings.TrimSpace(res.UsageSource); source != "" {
		out["source"] = source
	}
	if res.CacheReadTokens != nil {
		out["cache_read_tokens"] = *res.CacheReadTokens
	}
	if res.CacheWriteTokens != nil {
		out["cache_write_tokens"] = *res.CacheWriteTokens
	}
	cachedTokens := res.CachedTokens
	if cachedTokens == nil {
		cachedTokens = res.CacheReadTokens
	}
	if cachedTokens != nil {
		out["prompt_tokens_details"] = map[string]any{"cached_tokens": *cachedTokens}
		out["prompt_cache_hit_tokens"] = *cachedTokens
	}
	if res.Credits != nil {
		out["credits"] = *res.Credits
	}
	return out
}

func ClassifyAPIError(err error) executor.Classified { return executor.ClassifyError(err) }

func WriteClassifiedErr(w http.ResponseWriter, err error) {
	if err == nil {
		writeErr(w, http.StatusServiceUnavailable, "upstream_not_ready", "upstream not ready")
		return
	}
	classified := ClassifyAPIError(err)
	if classified.RetryAfter > 0 {
		seconds := int(classified.RetryAfter / time.Second)
		if classified.RetryAfter%time.Second != 0 {
			seconds++
		}
		if seconds < 1 {
			seconds = 1
		}
		w.Header().Set("Retry-After", fmt.Sprintf("%d", seconds))
	}
	setClassifiedErrorHeaders(w, classified)
	// Prefer the classified upstream message/code subset already sanitized by
	// the executor; fall back to the wrapped error text only when Message is
	// empty so clients still see actionable detail.
	message := firstNonEmpty(classified.Message, err.Error(), classified.Code)
	// Belt-and-suspenders: classify already redacts Message, but err.Error()
	// fallbacks can still carry raw upstream text.
	message = providers.RedactUpstreamBody(message, 500)
	writeClassifiedJSON(w, classified.Status, classified.Type, classified.Code, message)
}
