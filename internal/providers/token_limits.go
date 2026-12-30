package providers

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

// ResolveMaxOutputTokens preserves a valid client limit up to the provider's
// declared maximum. When the client omits a limit, it selects the provider
// maximum. A protocol default is used only when the catalog has no output cap.
func ResolveMaxOutputTokens(request translate.ChatRequest, maximum, protocolDefault int) int {
	return ResolveOutputTokenLimit(request, maximum, protocolDefault).Sent
}

// OutputTokenLimit records the positive token limits involved in a provider
// request. Zero denotes an absent limit.
type OutputTokenLimit struct {
	Requested int
	Catalog   int
	Sent      int
}

// ResolveOutputTokenLimit resolves the wire limit and retains its inputs for
// stream diagnostics.
func ResolveOutputTokenLimit(request translate.ChatRequest, maximum, protocolDefault int) OutputTokenLimit {
	requested := RequestedMaxOutputTokens(request)
	limit := OutputTokenLimit{Requested: requested, Catalog: max(maximum, 0), Sent: requested}
	if maximum > 0 {
		if requested <= 0 || requested > maximum {
			limit.Sent = maximum
		}
	} else if requested <= 0 {
		limit.Sent = protocolDefault
	}
	return limit
}

func firstPositiveTokenLimit(values ...json.RawMessage) int {
	for _, raw := range values {
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var number int
		if json.Unmarshal(raw, &number) == nil && number > 0 {
			return number
		}
		var text string
		if json.Unmarshal(raw, &text) == nil {
			if parsed, err := strconv.Atoi(strings.TrimSpace(text)); err == nil && parsed > 0 {
				return parsed
			}
		}
	}
	return 0
}

// RequestedMaxOutputTokens returns the first positive client-declared output
// limit (max_completion_tokens, then max_tokens), or 0 when the client
// declared none or sent only unusable values.
func RequestedMaxOutputTokens(request translate.ChatRequest) int {
	return firstPositiveTokenLimit(request.MaxCompletionTokens, request.MaxTokens)
}

// ClampToCeiling bounds a resolved output limit by a declared ceiling. A zero
// or negative ceiling means the catalog declares nothing, so the limit passes
// through unchanged. Providers whose protocol rejects an omitted max_tokens use
// this to keep a protocol default while still honoring the declared ceiling.
func ClampToCeiling(limit, ceiling int) int {
	if ceiling > 0 && limit > ceiling {
		return ceiling
	}
	return limit
}

// DeclaredOutputCeiling picks the strongest output ceiling a catalog declares:
// the explicit output maximum when present, otherwise the context window,
// which output can never exceed. It returns 0 when the catalog declares
// neither, which callers read as "nothing to enforce".
func DeclaredOutputCeiling(caps ModelCapabilities) int {
	if caps.MaxOutput > 0 {
		return caps.MaxOutput
	}
	if caps.ContextWindow > 0 {
		return caps.ContextWindow
	}
	return 0
}
