package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/control"
	"github.com/caigee-cmd/cli2api/internal/endpoint"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// HandleEmbeddings accepts the OpenAI embeddings contract at the HTTP edge and
// routes it to an adapter that explicitly implements providers.EmbeddingsProvider.
// Missing provider capability is reported as unsupported_capability; chat is
// never used as a fallback.
func (h *Handler) HandleEmbeddings(w http.ResponseWriter, r *http.Request) {
	if r == nil || r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST, OPTIONS")
		WriteEmbeddingsHTTPError(w, &chatHTTPError{Status: http.StatusMethodNotAllowed, Code: "method_not_allowed", Message: "POST only"})
		return
	}
	h.noteRequest()
	timing, r := ensureRequestTiming(r)
	r, releaseAdmission, admitted := h.beginRequestAdmission(w, r)
	if !admitted {
		return
	}
	defer releaseAdmission()
	req, raw, ok := h.ReadEmbeddingsRequest(w, r)
	if !ok {
		return
	}
	timing.MarkParsed(time.Now().UTC())
	if h == nil || h.Executor.Pool == nil {
		WriteEmbeddingsHTTPError(w, &chatHTTPError{Status: http.StatusServiceUnavailable, Code: "service_unavailable", Message: "embeddings executor unavailable"})
		return
	}
	execution, err := h.PrepareChatExecution(r, translate.ChatRequest{Model: req.Model})
	if err != nil {
		WriteEmbeddingsHTTPError(w, err)
		return
	}
	releaseKey, ok := h.reserveKeySlot(r)
	if !ok {
		h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, "", execution.ProviderFilter, "", accounts.RequestStatusError, 0, nil, errKeyConcurrencyLimited, 0, "")
		writeEmbeddingsKeyConcurrencyLimited(w)
		return
	}
	defer releaseKey()
	w.Header().Set("X-Request-Id", execution.RequestID)
	result, err := h.Executor.Embeddings(execution.Context, embeddingsProviderRequest(req, raw), execution.Prefer, execution.ProviderFilter)
	if err != nil {
		h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter), result.Routing, accounts.RequestStatusError, 0, nil, err, result.AttemptCount, "")
		WriteEmbeddingsHTTPError(w, err)
		return
	}
	response, err := embeddingsWireResponse(req, result.Response, firstNonEmpty(result.Model, execution.PublicModel))
	if err != nil {
		h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter), result.Routing, accounts.RequestStatusError, 0, nil, err, result.AttemptCount, "")
		WriteEmbeddingsHTTPError(w, err)
		return
	}
	setEmbeddingsUpstreamHeaders(w, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter))
	h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter), result.Routing, accounts.RequestStatusOK, 0, &StreamRelayStats{
		PromptTokens: ptrInt(result.Response.Usage.PromptTokens), UsageSource: "upstream",
	}, nil, result.AttemptCount, "")
	WriteEmbeddingsResponse(w, response)
}

func writeEmbeddingsKeyConcurrencyLimited(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	WriteEmbeddingsHTTPError(w, &chatHTTPError{Status: http.StatusTooManyRequests, Code: "rate_limit", Message: "API key concurrency limit reached"})
}

func setEmbeddingsUpstreamHeaders(w http.ResponseWriter, accountID, provider string) {
	if accountID != "" {
		w.Header().Set("X-Qoder-Account", accountID)
		w.Header().Set("X-CLI2API-Account", accountID)
	}
	if provider != "" {
		w.Header().Set("X-CLI2API-Provider", provider)
	}
}

// HandleGeminiModels exposes the existing model catalog in the Gemini
// /v1beta/models response shape. A missing catalog callback is a valid empty
// catalog rather than a panic or a synthetic model list.
func (h *Handler) HandleGeminiModels(w http.ResponseWriter, r *http.Request) {
	if r == nil {
		WriteGeminiHTTPError(w, &chatHTTPError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "request required"})
		return
	}
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("Allow", "GET, OPTIONS")
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodGet:
		// Continue below.
	default:
		w.Header().Set("Allow", "GET, OPTIONS")
		WriteGeminiHTTPError(w, &chatHTTPError{Status: http.StatusMethodNotAllowed, Code: "method_not_allowed", Message: "GET only"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Authorization, X-Api-Key, X-Goog-Api-Key")

	var models []map[string]any
	if h != nil && h.Models != nil {
		if fetched, err := h.Models(false, ""); err == nil {
			models = fetched
		}
	}
	if h != nil && h.FilterModels != nil {
		models = h.FilterModels(r, models)
	}
	models = control.DedupeModelEntries(models, false)
	if h != nil && h.DecorateModels != nil {
		models = h.DecorateModels(r, models)
	}
	if h != nil {
		identity := h.requestIdentity(r)
		if identity.ModelAggregation {
			// Aggregation keys must never see raw provider rows when the app
			// wiring is missing or broken.
			if h.AggregationKeyModels != nil {
				models = h.AggregationKeyModels(r.Context(), r, models)
			} else {
				models = []map[string]any{}
			}
		} else {
			if h.crossProviderPoolOn() && h.MergeAggregationModels != nil {
				models = h.MergeAggregationModels(r.Context(), models)
			}
			if !h.crossProviderPoolOn() && !identity.ModelAggregation {
				models = control.PrefixModelEntries(models)
			}
		}
	}

	response := make([]GeminiModel, 0, len(models))
	seen := make(map[string]struct{}, len(models))
	for _, entry := range models {
		if entry == nil {
			continue
		}
		id, _ := entry["id"].(string)
		id = strings.TrimSpace(id)
		if id == "" || !h.geminiModelSupported(id, entry) {
			continue
		}
		name := id
		if !strings.HasPrefix(name, "models/") {
			name = "models/" + name
		}
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		displayName := firstNonEmpty(
			stringEntryValue(entry, "display_name"),
			stringEntryValue(entry, "displayName"),
			stringEntryValue(entry, "name"),
			id,
		)
		response = append(response, GeminiModel{
			Name:                       name,
			DisplayName:                displayName,
			Description:                stringEntryValue(entry, "description"),
			SupportedGenerationMethods: geminiSupportedGenerationMethods(),
		})
	}
	WriteGeminiModelsResponse(w, response)
}

func geminiSupportedGenerationMethods() []string {
	methods := []string{endpoint.GeminiGenerateContentAction}
	if CapabilitySupported(CapabilityGeminiStreamGenerateContent) {
		methods = append(methods, endpoint.GeminiStreamGenerateContentAction)
	}
	return methods
}

func (h *Handler) geminiModelSupported(id string, entry map[string]any) bool {
	if h == nil || h.Executor.Providers == nil {
		return false
	}
	// Only trust the capability-matrix intersection, never a stale catalog
	// supports_gemini boolean by itself.
	caps := h.advertisedModelCapabilities(entry)
	if caps == nil {
		return false
	}
	allowed, ok := caps["supports_gemini"].(bool)
	if !ok || !allowed {
		return false
	}
	providerID, _, hasPrefix := strings.Cut(strings.TrimSpace(id), "/")
	if hasPrefix {
		if adapter, ok := h.Executor.Providers.Get(providerID); ok {
			return adapter.Supports(CapabilityGeminiGenerateContent) && adapter.Supports(providers.CapabilityGemini)
		}
	}
	for _, providerID := range h.Executor.Providers.IDs() {
		if adapter, ok := h.Executor.Providers.Get(providerID); ok && adapter.Supports(CapabilityGeminiGenerateContent) && adapter.Supports(providers.CapabilityGemini) {
			return true
		}
	}
	return false
}

// advertisedModelCapabilities derives the public capability flags for one
// catalog row by intersecting the catalog's own declarations with the provider
// capability registry. Gateway never advertises a capability that the provider
// has not implemented, even if a stale catalog row still mentions it.
func (h *Handler) advertisedModelCapabilities(entry map[string]any) map[string]any {
	if entry == nil {
		return nil
	}
	out := map[string]any{}
	catalog := providers.CapabilityMatrix{
		Multimodal: boolEntryValue(entry, "supports_images"),
		Embeddings: boolEntryValue(entry, "supports_embeddings", "capabilities.embeddings"),
		Gemini:     boolEntryValue(entry, "supports_gemini", "capabilities.gemini"),
		Audio:      boolEntryValue(entry, "supports_audio", "capabilities.audio"),
		Video:      boolEntryValue(entry, "supports_video", "capabilities.video"),
	}
	providerID := strings.TrimSpace(stringEntryValue(entry, "provider"))
	if providerID == "" {
		if id, _, ok := strings.Cut(strings.TrimSpace(stringEntryValue(entry, "id")), "/"); ok {
			providerID = id
		}
	}
	registry := providers.NewCapabilityRegistry()
	if h != nil && h.Executor.Providers != nil {
		for _, id := range h.Executor.Providers.IDs() {
			if matrix, ok := h.Executor.Providers.CapabilityMatrix(id); ok {
				_ = registry.RegisterValidated(id, matrix)
			}
		}
	}
	allowed := catalog
	if providerID != "" {
		if matrix, ok := registry.Matrix(providerID); ok {
			allowed = allowed.Intersect(matrix)
		} else {
			allowed = providers.CapabilityMatrix{}
		}
	} else {
		allowed = allowed.Intersect(unionCapabilityMatrices(registry))
	}
	if allowed.Multimodal {
		out["supports_images"] = true
	}
	if allowed.Embeddings {
		out["supports_embeddings"] = true
	}
	if allowed.Gemini {
		out["supports_gemini"] = true
	}
	if allowed.Audio {
		out["supports_audio"] = true
	}
	if allowed.Video {
		out["supports_video"] = true
	}
	return out
}

func boolEntryValue(entry map[string]any, keys ...string) bool {
	for _, key := range keys {
		if value, ok := entry[key].(bool); ok {
			return value
		}
	}
	return false
}

func unionCapabilityMatrices(registry *providers.CapabilityRegistry) providers.CapabilityMatrix {
	var union providers.CapabilityMatrix
	// Registry IDs are the canonical provider descriptors; the capability
	// registry also exposes every descriptor matrix through Supports.
	for _, id := range providers.List() {
		if matrix, ok := registry.Matrix(id.ID); ok {
			union.Chat = union.Chat || matrix.Chat
			union.Messages = union.Messages || matrix.Messages
			union.Responses = union.Responses || matrix.Responses
			union.Embeddings = union.Embeddings || matrix.Embeddings
			union.Gemini = union.Gemini || matrix.Gemini
			union.Audio = union.Audio || matrix.Audio
			union.Video = union.Video || matrix.Video
			union.Stream = union.Stream || matrix.Stream
			union.Models = union.Models || matrix.Models
			union.Tools = union.Tools || matrix.Tools
			union.Reasoning = union.Reasoning || matrix.Reasoning
			union.Multimodal = union.Multimodal || matrix.Multimodal
			union.Usage = union.Usage || matrix.Usage
		}
	}
	return union
}
func stringEntryValue(entry map[string]any, key string) string {
	value, _ := entry[key].(string)
	return strings.TrimSpace(value)
}

// HandleGeminiGenerateContent validates a Gemini request, converts it into the
// provider-neutral Gemini IR, and routes it through providers.GeminiProvider.
// It never converts the request into ChatRequest or falls back to chat.
func (h *Handler) HandleGeminiGenerateContent(w http.ResponseWriter, r *http.Request) {
	if r == nil || r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST, OPTIONS")
		WriteGeminiHTTPError(w, &chatHTTPError{Status: http.StatusMethodNotAllowed, Code: "method_not_allowed", Message: "POST only"})
		return
	}
	if r.URL == nil {
		WriteGeminiHTTPError(w, invalidGeminiRequest("request URL required"))
		return
	}
	model, stream, ok := endpoint.ParseGeminiGenerateContentPath(r.URL.Path)
	if !ok {
		WriteGeminiHTTPError(w, &chatHTTPError{Status: http.StatusNotFound, Code: "unknown_endpoint", Message: "Unsupported Gemini endpoint"})
		return
	}
	h.noteRequest()
	timing, r := ensureRequestTiming(r)
	r, releaseAdmission, admitted := h.beginRequestAdmission(w, r)
	if !admitted {
		return
	}
	defer releaseAdmission()
	parsed, _, ok := h.ReadGeminiGenerateContentRequest(w, r, model, stream)
	if !ok {
		return
	}
	timing.MarkParsed(time.Now().UTC())
	providerReq, err := geminiProviderRequest(parsed)
	if err != nil {
		WriteGeminiHTTPError(w, err)
		return
	}
	if h == nil || h.Executor.Pool == nil {
		WriteGeminiHTTPError(w, &chatHTTPError{Status: http.StatusServiceUnavailable, Code: "service_unavailable", Message: "Gemini executor unavailable"})
		return
	}
	execution, err := h.PrepareChatExecution(r, translate.ChatRequest{Model: parsed.Model, Stream: parsed.Stream})
	if err != nil {
		WriteGeminiHTTPError(w, err)
		return
	}
	releaseKey, ok := h.reserveKeySlot(r)
	if !ok {
		h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, "", execution.ProviderFilter, "", accounts.RequestStatusError, 0, nil, errKeyConcurrencyLimited, 0, "")
		writeGeminiKeyConcurrencyLimited(w)
		return
	}
	defer releaseKey()
	w.Header().Set("X-Request-Id", execution.RequestID)
	if parsed.Stream {
		h.handleGeminiProviderStream(w, r, execution, parsed, providerReq)
		return
	}
	result, err := h.Executor.GeminiGenerateContent(execution.Context, providerReq, execution.Prefer, execution.ProviderFilter)
	if err != nil {
		h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter), result.Routing, accounts.RequestStatusError, 0, nil, err, result.AttemptCount, "")
		WriteGeminiHTTPError(w, err)
		return
	}
	response := geminiProviderResponse(result.Response, firstNonEmpty(parsed.Model, execution.PublicModel), execution.RequestID)
	setGeminiUpstreamHeaders(w, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter))
	h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter), result.Routing, accounts.RequestStatusOK, 0, &StreamRelayStats{
		PromptTokens: ptrInt(result.Response.UsageMetadata.PromptTokenCount), CompletionTokens: ptrInt(result.Response.UsageMetadata.CandidatesTokenCount), UsageSource: "upstream",
	}, nil, result.AttemptCount, "")
	WriteGeminiGenerateContentResponse(w, response)
}

func writeGeminiKeyConcurrencyLimited(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	WriteGeminiHTTPError(w, &chatHTTPError{Status: http.StatusTooManyRequests, Code: "rate_limit", Message: "API key concurrency limit reached"})
}

func setGeminiUpstreamHeaders(w http.ResponseWriter, accountID, provider string) {
	if accountID != "" {
		w.Header().Set("X-Qoder-Account", accountID)
		w.Header().Set("X-CLI2API-Account", accountID)
	}
	if provider != "" {
		w.Header().Set("X-CLI2API-Provider", provider)
	}
}

type geminiStreamWriter struct {
	w       io.Writer
	flusher http.Flusher
	sse     bool
	wrote   bool
}

func (w *geminiStreamWriter) beginArray() error {
	_, err := io.WriteString(w.w, "[")
	return err
}

func (w *geminiStreamWriter) endArray() error {
	_, err := io.WriteString(w.w, "]")
	if w.flusher != nil {
		w.flusher.Flush()
	}
	return err
}

func (w *geminiStreamWriter) write(response GeminiGenerateContentResponse) error {
	raw, err := json.Marshal(response)
	if err != nil {
		return err
	}
	if w.sse {
		if _, err := fmt.Fprintf(w.w, "data: %s\n\n", raw); err != nil {
			return err
		}
	} else {
		if w.wrote {
			if _, err := io.WriteString(w.w, ","); err != nil {
				return err
			}
		}
		if _, err := w.w.Write(raw); err != nil {
			return err
		}
		w.wrote = true
	}
	if w.flusher != nil {
		w.flusher.Flush()
	}
	return nil
}

func (w *geminiStreamWriter) writeError(err error) error {
	if err == nil {
		return nil
	}
	status := http.StatusBadGateway
	message := err.Error()
	if classified := executor.ClassifyError(err); classified.Status >= 400 {
		status = classified.Status
		if strings.TrimSpace(classified.Message) != "" {
			message = classified.Message
		}
	}
	payload := map[string]any{"error": map[string]any{
		"code": status, "message": message, "status": GeminiHTTPStatus(status),
	}}
	raw, marshalErr := json.Marshal(payload)
	if marshalErr != nil {
		return marshalErr
	}
	if w.sse {
		if _, err := fmt.Fprintf(w.w, "data: %s\n\n", raw); err != nil {
			return err
		}
	} else {
		if w.wrote {
			if _, err := io.WriteString(w.w, ","); err != nil {
				return err
			}
		}
		if _, err := w.w.Write(raw); err != nil {
			return err
		}
		w.wrote = true
	}
	if w.flusher != nil {
		w.flusher.Flush()
	}
	return nil
}
