package gateway

import (
	"encoding/json"
	"net/http"

	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/control"
)

func (h *Handler) HandleModels(w http.ResponseWriter, r *http.Request) {
	// OpenAI clients only ever GET this endpoint. Answering other verbs with a
	// 200 model list hid client mistakes (and made DELETE look successful).
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD, OPTIONS")
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET only")
		return
	}
	// The model list is identity-specific: it changes when a named key toggles
	// aggregation or edits provider grants. Never let a browser or shared proxy
	// reuse one key's list for another identity after such a change.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Authorization, X-Api-Key")
	var models []map[string]any
	if h != nil && h.Models != nil {
		fetched, err := h.Models(false, "")
		if err == nil {
			models = fetched
		}
	}
	if h != nil && h.FilterModels != nil {
		models = h.FilterModels(r, models)
	}
	// Gateway lists are always region-merged; collapse residual same-id
	// proven duplicates before aggregation and prefix rewriting.
	models = control.DedupeModelEntries(models, false)
	if h != nil && h.DecorateModels != nil {
		models = h.DecorateModels(r, models)
	}
	var identity auth.Identity
	if h != nil {
		identity = h.requestIdentity(r)
	}
	if h != nil && identity.ModelAggregation {
		// Aggregation keys expose only provider-neutral logical model-pool
		// entries, never real provider rows. If the app wiring is missing or
		// broken, fail closed to an empty list; falling through to the raw
		// provider catalog would leak a different key's model namespace.
		if h.AggregationKeyModels != nil {
			models = h.AggregationKeyModels(r.Context(), r, models)
		} else {
			models = []map[string]any{}
		}
	} else {
		if h != nil && h.crossProviderPoolOn() && h.MergeAggregationModels != nil {
			ctx := r.Context()
			models = h.MergeAggregationModels(ctx, r, models)
		}
		if !h.crossProviderPoolOn() && !identity.ModelAggregation {
			// The gateway refuses bare ids with the pool off; serve prefixed ids so
			// OpenAI-compatible clients see exactly what the gateway accepts.
			// Aggregation keys are the exception: their whole point is a
			// provider-neutral list, and the matching prepare step accepts those
			// bare names through the account pool.
			models = control.PrefixModelEntries(models)
		}
	}
	models = publicModelEntries(models)
	capabilities := h.catalogCapabilities()
	for _, entry := range models {
		caps := capabilities.advertisedModelCapabilities(entry)
		for key, value := range caps {
			entry[key] = value
		}
		for _, key := range []string{"supports_embeddings", "supports_gemini", "supports_audio", "supports_video"} {
			if _, ok := caps[key]; !ok {
				delete(entry, key)
			}
		}
	}

	body := map[string]any{
		"object": "list",
		"data":   models,
	}
	// Catalog sync metadata rides beside `data`; OpenAI clients ignore unknown
	// top-level members, and a model-sync client can tell a fresh list from the
	// last known one after an upstream failure.
	if h != nil && h.CatalogStatus != nil {
		if status := h.CatalogStatus(); len(status) > 0 {
			body["catalog"] = status
		}
	}
	writeJSON(w, http.StatusOK, body)
}

// publicModelEntries exposes the largest catalog capabilities using the
// request-facing fields consumed by model-aware clients. Console-only tier
// fields are removed after their maxima have been folded into these values.
func publicModelEntries(models []map[string]any) []map[string]any {
	if len(models) == 0 {
		return models
	}
	hidden := []string{
		"catalog_context_length_max",
		"prompt_max_tokens_max",
		"max_output_tokens_max",
		"supports_max_mode",
	}
	out := make([]map[string]any, 0, len(models))
	for _, model := range models {
		entry := make(map[string]any, len(model))
		for key, value := range model {
			entry[key] = value
		}
		contextWindow := maxCatalogInt(entry,
			"catalog_context_length", "catalog_context_length_max", "context_length", "default_context_length", "context_window")
		inputTokens := maxCatalogInt(entry, "max_input_tokens", "prompt_max_tokens", "prompt_max_tokens_max")
		outputTokens := maxCatalogInt(entry, "max_output_tokens", "max_output_tokens_max")
		if contextWindow > 0 {
			entry["context_window"] = contextWindow
			entry["context_length"] = contextWindow
			entry["default_context_length"] = contextWindow
		}
		if inputTokens > 0 {
			entry["max_input_tokens"] = inputTokens
		}
		if outputTokens > 0 {
			entry["max_output_tokens"] = outputTokens
		}
		for _, key := range hidden {
			delete(entry, key)
		}
		out = append(out, entry)
	}
	return out
}

func maxCatalogInt(entry map[string]any, keys ...string) int {
	maximum := 0
	for _, key := range keys {
		value, ok := entry[key]
		if !ok {
			continue
		}
		parsed, ok := catalogInteger(value)
		if ok && parsed > maximum {
			maximum = parsed
		}
	}
	return maximum
}

func catalogInteger(value any) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, true
	case int64:
		return int(number), true
	case float64:
		return int(number), number >= 0
	case json.Number:
		parsed, err := number.Int64()
		return int(parsed), err == nil
	default:
		return 0, false
	}
}
