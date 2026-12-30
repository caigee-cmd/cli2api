package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func geminiProviderRequest(req GeminiGenerateContentRequest) (providers.GeminiRequest, error) {
	out := providers.GeminiRequest{
		Model:         strings.TrimSpace(req.Model),
		CachedContent: strings.TrimSpace(req.CachedContent),
		Raw:           append(json.RawMessage(nil), req.RawBody...),
	}
	out.Contents = make([]providers.GeminiContent, 0, len(req.Contents))
	for i, content := range req.Contents {
		converted, err := geminiProviderContent(content, fmt.Sprintf("contents[%d]", i))
		if err != nil {
			return providers.GeminiRequest{}, err
		}
		out.Contents = append(out.Contents, converted)
	}
	if req.SystemInstruction != nil {
		converted, err := geminiProviderContent(*req.SystemInstruction, "systemInstruction")
		if err != nil {
			return providers.GeminiRequest{}, err
		}
		out.SystemInstruction = &converted
	}
	if len(bytes.TrimSpace(req.GenerationConfig)) > 0 && !isJSONNull(req.GenerationConfig) {
		config, err := geminiProviderGenerationConfig(req.GenerationConfig)
		if err != nil {
			return providers.GeminiRequest{}, err
		}
		out.GenerationConfig = config
	}
	if len(bytes.TrimSpace(req.Tools)) > 0 && !isJSONNull(req.Tools) {
		var tools []json.RawMessage
		if err := json.Unmarshal(req.Tools, &tools); err != nil {
			return providers.GeminiRequest{}, invalidGeminiRequest("tools must be an array")
		}
		out.Tools = tools
	}
	if len(bytes.TrimSpace(req.ToolConfig)) > 0 && !isJSONNull(req.ToolConfig) {
		if !isJSONObject(req.ToolConfig) {
			return providers.GeminiRequest{}, invalidGeminiRequest("toolConfig must be an object")
		}
		out.ToolConfig = append(json.RawMessage(nil), req.ToolConfig...)
	}
	if len(bytes.TrimSpace(req.SafetySettings)) > 0 && !isJSONNull(req.SafetySettings) {
		var settings []json.RawMessage
		if err := json.Unmarshal(req.SafetySettings, &settings); err != nil {
			return providers.GeminiRequest{}, invalidGeminiRequest("safetySettings must be an array")
		}
		out.SafetySettings = settings
	}
	return out, nil
}

func geminiProviderContent(content GeminiContent, field string) (providers.GeminiContent, error) {
	out := providers.GeminiContent{Role: strings.TrimSpace(content.Role)}
	out.Parts = make([]providers.GeminiPart, 0, len(content.Parts))
	for i, part := range content.Parts {
		partField := fmt.Sprintf("%s.parts[%d]", field, i)
		converted := providers.GeminiPart{
			Text:             part.Text,
			FunctionCall:     append(json.RawMessage(nil), part.FunctionCall...),
			FunctionResponse: append(json.RawMessage(nil), part.FunctionResponse...),
			ExecutableCode:   append(json.RawMessage(nil), part.ExecutableCode...),
			CodeResult:       append(json.RawMessage(nil), part.CodeExecutionResult...),
			Thought:          part.Thought,
			ThoughtSignature: part.ThoughtSignature,
		}
		if part.InlineData != nil {
			if strings.TrimSpace(part.InlineData.MimeType) == "" || strings.TrimSpace(part.InlineData.Data) == "" {
				return providers.GeminiContent{}, invalidGeminiRequest(partField + ".inlineData requires mimeType and data")
			}
			converted.InlineData = &providers.GeminiBlob{
				MIMEType: part.InlineData.MimeType,
				Data:     part.InlineData.Data,
			}
		}
		if part.FileData != nil {
			if strings.TrimSpace(part.FileData.MimeType) == "" || strings.TrimSpace(part.FileData.FileURI) == "" {
				return providers.GeminiContent{}, invalidGeminiRequest(partField + ".fileData requires mimeType and fileUri")
			}
			converted.FileData = &providers.GeminiFileData{
				MIMEType: part.FileData.MimeType,
				URI:      part.FileData.FileURI,
			}
		}
		out.Parts = append(out.Parts, converted)
	}
	return out, nil
}

func geminiProviderGenerationConfig(raw json.RawMessage) (*providers.GeminiGenerationConfig, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, invalidGeminiRequest("generationConfig must be an object")
	}
	allowed := map[string]struct{}{
		"temperature": {}, "topP": {}, "top_p": {}, "topK": {}, "top_k": {},
		"candidateCount": {}, "candidate_count": {}, "maxOutputTokens": {}, "max_output_tokens": {},
		"stopSequences": {}, "stop_sequences": {}, "responseMimeType": {}, "response_mime_type": {},
		"responseSchema": {}, "response_schema": {}, "responseModalities": {}, "response_modalities": {},
		"presencePenalty": {}, "presence_penalty": {}, "frequencyPenalty": {}, "frequency_penalty": {},
		"seed": {}, "thinkingConfig": {}, "thinking_config": {},
	}
	for key := range fields {
		if _, ok := allowed[key]; ok || isJSONNull(fields[key]) {
			continue
		}
		return nil, NewFieldCapabilityUnsupportedError("generationConfig."+key, CapabilityGeminiGenerateContent, http.StatusBadRequest)
	}
	out := &providers.GeminiGenerationConfig{}
	decode := func(names []string, dst any) error {
		raw, ok := lookupRawField(fields, names...)
		if !ok || isJSONNull(raw) {
			return nil
		}
		if err := json.Unmarshal(raw, dst); err != nil {
			return invalidGeminiRequest("generationConfig." + names[0] + " has an invalid type")
		}
		return nil
	}
	if err := decode([]string{"temperature"}, &out.Temperature); err != nil {
		return nil, err
	}
	if err := decode([]string{"topP", "top_p"}, &out.TopP); err != nil {
		return nil, err
	}
	if err := decode([]string{"topK", "top_k"}, &out.TopK); err != nil {
		return nil, err
	}
	if err := decode([]string{"candidateCount", "candidate_count"}, &out.CandidateCount); err != nil {
		return nil, err
	}
	if err := decode([]string{"maxOutputTokens", "max_output_tokens"}, &out.MaxOutputTokens); err != nil {
		return nil, err
	}
	if err := decode([]string{"stopSequences", "stop_sequences"}, &out.StopSequences); err != nil {
		return nil, err
	}
	if err := decode([]string{"responseMimeType", "response_mime_type"}, &out.ResponseMIMEType); err != nil {
		return nil, err
	}
	if err := decode([]string{"presencePenalty", "presence_penalty"}, &out.PresencePenalty); err != nil {
		return nil, err
	}
	if err := decode([]string{"frequencyPenalty", "frequency_penalty"}, &out.FrequencyPenalty); err != nil {
		return nil, err
	}
	if err := decode([]string{"seed"}, &out.Seed); err != nil {
		return nil, err
	}
	if err := decode([]string{"responseModalities", "response_modalities"}, &out.ResponseModalities); err != nil {
		return nil, err
	}
	if raw, ok := lookupRawField(fields, "responseSchema", "response_schema"); ok && !isJSONNull(raw) {
		if !isJSONObject(raw) {
			return nil, invalidGeminiRequest("generationConfig.responseSchema must be an object")
		}
		out.ResponseSchema = append(json.RawMessage(nil), raw...)
	}
	if raw, ok := lookupRawField(fields, "thinkingConfig", "thinking_config"); ok && !isJSONNull(raw) {
		if !isJSONObject(raw) {
			return nil, invalidGeminiRequest("generationConfig.thinkingConfig must be an object")
		}
		out.ThinkingConfig = append(json.RawMessage(nil), raw...)
	}
	return out, nil
}

func geminiProviderResponse(response providers.GeminiResponse, fallbackModel, requestID string) GeminiGenerateContentResponse {
	out := GeminiGenerateContentResponse{
		ModelVersion:   firstNonEmpty(response.ModelVersion, fallbackModel),
		ResponseID:     firstNonEmpty(response.ResponseID, requestID),
		PromptFeedback: append(json.RawMessage(nil), response.PromptFeedback...),
	}
	out.Candidates = make([]GeminiCandidate, 0, len(response.Candidates))
	for _, candidate := range response.Candidates {
		converted := GeminiCandidate{
			Content:      geminiProviderContentToWire(candidate.Content),
			FinishReason: candidate.FinishReason,
			Index:        candidate.Index,
		}
		if len(candidate.SafetyRatings) > 0 {
			if encoded, err := json.Marshal(candidate.SafetyRatings); err == nil {
				converted.SafetyRatings = encoded
			}
		}
		out.Candidates = append(out.Candidates, converted)
	}
	usage := response.UsageMetadata
	if usage.PromptTokenCount != 0 || usage.CandidatesTokenCount != 0 || usage.TotalTokenCount != 0 || usage.CachedContentTokenCount != 0 || usage.ThoughtsTokenCount != 0 {
		out.UsageMetadata = &GeminiUsageMetadata{
			PromptTokenCount:        usage.PromptTokenCount,
			CandidatesTokenCount:    usage.CandidatesTokenCount,
			TotalTokenCount:         usage.TotalTokenCount,
			CachedContentTokenCount: usage.CachedContentTokenCount,
			ThoughtsTokenCount:      usage.ThoughtsTokenCount,
		}
		if out.UsageMetadata.TotalTokenCount == 0 {
			out.UsageMetadata.TotalTokenCount = usage.PromptTokenCount + usage.CandidatesTokenCount
		}
	}
	return out
}

func geminiProviderContentToWire(content providers.GeminiContent) GeminiContent {
	out := GeminiContent{Role: content.Role, Parts: make([]GeminiPart, 0, len(content.Parts))}
	for _, part := range content.Parts {
		wire := GeminiPart{
			Text:                part.Text,
			FunctionCall:        append(json.RawMessage(nil), part.FunctionCall...),
			FunctionResponse:    append(json.RawMessage(nil), part.FunctionResponse...),
			ExecutableCode:      append(json.RawMessage(nil), part.ExecutableCode...),
			CodeExecutionResult: append(json.RawMessage(nil), part.CodeResult...),
			Thought:             part.Thought,
			ThoughtSignature:    part.ThoughtSignature,
		}
		if part.InlineData != nil {
			wire.InlineData = &GeminiBlob{MimeType: part.InlineData.MIMEType, Data: part.InlineData.Data}
		}
		if part.FileData != nil {
			wire.FileData = &GeminiFileData{MimeType: part.FileData.MIMEType, FileURI: part.FileData.URI}
		}
		out.Parts = append(out.Parts, wire)
	}
	return out
}

func updateGeminiResponseStats(stats *StreamRelayStats, response GeminiGenerateContentResponse) {
	if stats == nil {
		return
	}
	if response.UsageMetadata != nil {
		prompt := response.UsageMetadata.PromptTokenCount
		completion := response.UsageMetadata.CandidatesTokenCount
		stats.PromptTokens = ptrInt(prompt)
		stats.CompletionTokens = ptrInt(completion)
		stats.UsageSource = "upstream"
	}
	for _, candidate := range response.Candidates {
		if incompleteFinishReason(stats.FinishReason) != "" {
			break
		}
		if strings.TrimSpace(candidate.FinishReason) != "" {
			stats.FinishReason = candidate.FinishReason
		}
	}
}

func geminiStreamHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
}

func (h *Handler) handleGeminiProviderStream(w http.ResponseWriter, r *http.Request, execution Execution, parsed GeminiGenerateContentRequest, providerReq providers.GeminiRequest) {
	// Same early-commit heartbeat and StreamRouteHint as chat/messages/responses.
	// Once headers are on the wire, the executor must not fail over to a second
	// account under the committed account/provider headers.
	routeHint := &executor.StreamRouteHint{}
	execution.Context = executor.WithStreamRouteHint(execution.Context, routeHint)
	sse := r != nil && r.URL != nil && strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("alt")), "sse")
	setHeaders := func() {
		if sse {
			geminiStreamHeaders(w)
		} else {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
		}
		accountID, provider := routeHint.Get()
		setGeminiUpstreamHeaders(w, accountID, firstNonEmpty(provider, execution.ProviderFilter))
	}
	markCommitted := func() { routeHint.MarkHeadersCommitted() }
	heartbeat := newStreamHeartbeat(w)
	heartbeat.Arm(setHeaders, markCommitted)

	result, err := h.Executor.GeminiStreamGenerateContent(execution.Context, providerReq, execution.Prefer, execution.ProviderFilter)
	if err != nil {
		if heartbeat.Abandon() {
			status := accounts.RequestStatusError
			if heartbeat.clientGone() != nil || (r != nil && r.Context().Err() != nil) {
				status = accounts.RequestStatusCanceled
				err = context.Canceled
			}
			h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter), result.Routing, status, 0, nil, err, result.AttemptCount, "")
			if status != accounts.RequestStatusCanceled {
				writer := &geminiStreamWriter{w: w, flusher: nil, sse: sse}
				_ = writer.writeError(err)
			}
			return
		}
		h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter), result.Routing, accounts.RequestStatusError, 0, nil, err, result.AttemptCount, "")
		WriteGeminiHTTPError(w, err)
		return
	}
	if result.Stream == nil {
		err := &chatHTTPError{Status: http.StatusBadGateway, Code: "invalid_upstream_response", Message: "Gemini stream unavailable"}
		if heartbeat.Abandon() {
			writer := &geminiStreamWriter{w: w, flusher: nil, sse: sse}
			_ = writer.writeError(err)
			h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter), result.Routing, accounts.RequestStatusError, 0, nil, err, result.AttemptCount, "")
			return
		}
		h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter), result.Routing, accounts.RequestStatusError, 0, nil, err, result.AttemptCount, "")
		WriteGeminiHTTPError(w, err)
		return
	}
	committed := heartbeat.Adopt()
	defer result.Stream.Close()
	if heartbeat.clientGone() != nil || (r != nil && r.Context().Err() != nil) {
		h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter), result.Routing, accounts.RequestStatusCanceled, result.TTFBMs, nil, context.Canceled, result.AttemptCount, "")
		return
	}
	h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter), result.Routing, accounts.RequestStatusStreaming, result.TTFBMs, nil, nil, result.AttemptCount, "")
	if !committed {
		setHeaders()
		setGeminiUpstreamHeaders(w, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter))
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		markCommitted()
	}
	flusher, _ := w.(http.Flusher)
	writer := &geminiStreamWriter{w: w, flusher: flusher, sse: sse}
	if !sse {
		if err := writer.beginArray(); err != nil {
			h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter), result.Routing, accounts.RequestStatusError, result.TTFBMs, nil, err, result.AttemptCount, "")
			return
		}
	}
	stats := StreamRelayStats{}
	var relayErr error
	for {
		response, nextErr := result.Stream.Next(execution.Context)
		if errors.Is(nextErr, io.EOF) {
			stats.SawDone = true
			break
		}
		if nextErr != nil {
			relayErr = nextErr
			break
		}
		wire := geminiProviderResponse(response, firstNonEmpty(parsed.Model, execution.PublicModel), execution.RequestID)
		updateGeminiResponseStats(&stats, wire)
		if err := writer.write(wire); err != nil {
			relayErr = err
			break
		}
	}
	if relayErr != nil {
		stats.FinishReason = "error"
		_ = writer.writeError(relayErr)
	}
	if !sse {
		if err := writer.endArray(); err != nil && relayErr == nil {
			relayErr = err
			stats.FinishReason = "error"
		}
	}
	status := streamLogStatus(relayErr, stats.SawDone, r != nil && r.Context().Err() != nil)
	logErr := relayErr
	switch status {
	case accounts.RequestStatusCanceled:
		logErr = relayErr
	case accounts.RequestStatusOK:
		logErr = nil
	}
	h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, result.AccountID, firstNonEmpty(result.Provider, execution.ProviderFilter), result.Routing, status, result.TTFBMs, &stats, logErr, result.AttemptCount, "")
	if relayErr == nil {
		h.Executor.CommitSession(execution.Context, execution.Request, result.Routing, result.AccountID)
		return
	}
	h.Executor.ObserveStreamFailure(execution.Context, execution.Request, firstNonEmpty(result.AccountID, execution.ProviderFilter), relayErr, firstNonEmpty(result.Model, execution.PublicModel))
}
