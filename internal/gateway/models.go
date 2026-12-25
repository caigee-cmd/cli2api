package gateway

import (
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
			models = h.MergeAggregationModels(ctx, models)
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
	for _, entry := range models {
		caps := h.advertisedModelCapabilities(entry)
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
