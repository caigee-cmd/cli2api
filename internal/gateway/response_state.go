package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/auth"
	corestream "github.com/caigee-cmd/cli2api/internal/core/stream"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// ResponseStateStore is the gateway-facing boundary over the encrypted SQLite
// response-state store. App injects an adapter; gateway never imports store.
type ResponseStateStore interface {
	LoadResponseState(ctx context.Context, apiKeyID, sessionID, responseID string) ([]byte, bool, error)
	SaveResponseState(ctx context.Context, apiKeyID, sessionID, responseID string, payload []byte, ttl time.Duration) error
}

// responseStateDeleter is the optional compensating-delete capability used
// when a conversation state save fails after the per-response row was written.
type responseStateDeleter interface {
	DeleteResponseState(ctx context.Context, apiKeyID, sessionID, responseID string) error
}

const (
	responseStateVersion         = 1
	responseConversationStateID  = "__conversation__"
	defaultResponseStateTTL      = 24 * time.Hour
	maxResponseStateBytes        = 16 << 20
	maxResponseStateInputBytes   = 8 << 20
	maxResponseStateCaptureBytes = 4 << 20
)

type responseStatePayload struct {
	Version    int               `json:"version"`
	ResponseID string            `json:"response_id,omitempty"`
	Model      string            `json:"model,omitempty"`
	Items      []json.RawMessage `json:"items"`
}

type responseStateContext struct {
	Store           ResponseStateStore
	APIKeyID        string
	SessionID       string
	SessionFallback bool
	ConversationID  string
	InputItems      []json.RawMessage
	Model           string
	TTL             time.Duration
}

func responseStateAPIKeyID(r *http.Request) string {
	if r == nil {
		return "console"
	}
	identity, ok := auth.IdentityFrom(r.Context())
	if !ok {
		return "console"
	}
	if identity.Kind == auth.KindKey && strings.TrimSpace(identity.KeyID) != "" {
		return strings.TrimSpace(identity.KeyID)
	}
	if identity.Console() {
		return "console"
	}
	if strings.TrimSpace(identity.KeyID) != "" {
		return strings.TrimSpace(identity.KeyID)
	}
	return "anonymous:" + strings.TrimSpace(identity.Kind)
}

func responseStateSessionID(r *http.Request, native *translate.NativeResponsesRequest, apiKeyID, model string) (string, bool) {
	if native != nil {
		if id := strings.TrimSpace(native.ConversationID()); id != "" {
			return id, false
		}
	}
	if r != nil {
		if id := strings.TrimSpace(ConversationIDFromContext(r.Context())); id != "" {
			return id, false
		}
	}
	return responseStateFallbackSession(r, apiKeyID, model), true
}

func normalizeResponsesInputItems(raw json.RawMessage) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, &chatHTTPError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "input required"}
	}
	if text, ok := rawJSONStringGateway(trimmed); ok {
		encoded, err := json.Marshal(map[string]any{
			"type": "message", "role": "user",
			"content": []any{map[string]any{"type": "input_text", "text": text}},
		})
		if err != nil {
			return nil, err
		}
		return []json.RawMessage{encoded}, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, &chatHTTPError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "input must be a string or an array"}
	}
	out := make([]json.RawMessage, len(items))
	for i := range items {
		out[i] = append(json.RawMessage(nil), items[i]...)
	}
	return out, nil
}

func rawJSONStringGateway(raw []byte) (string, bool) {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

func decodeResponseStatePayload(raw []byte) (responseStatePayload, error) {
	var payload responseStatePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return payload, fmt.Errorf("decode response state: %w", err)
	}
	if payload.Version != 0 && payload.Version != responseStateVersion {
		return payload, fmt.Errorf("unsupported response state version %d", payload.Version)
	}
	return payload, nil
}

// resolveResponsesState loads prior conversation history for previous_response_id
// or conversation, merges the current input, and strips gateway-owned state
// members before the request reaches an upstream. When state storage is not
// configured, stateful requests fail closed while stateless requests proceed.
func (h *Handler) resolveResponsesState(r *http.Request, native *translate.NativeResponsesRequest) (*translate.NativeResponsesRequest, *responseStateContext, error) {
	if native == nil {
		return nil, nil, &chatHTTPError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "responses request required"}
	}
	previousID := strings.TrimSpace(native.PreviousResponseID())
	conversationID := strings.TrimSpace(native.ConversationID())
	if previousID != "" && conversationID != "" {
		return nil, nil, &chatHTTPError{
			Status:  http.StatusBadRequest,
			Code:    "invalid_request",
			Message: "previous_response_id and conversation cannot be combined; choose one response state selector",
		}
	}
	sessionID, sessionFallback := responseStateSessionID(r, native, responseStateAPIKeyID(r), native.Model())
	state := &responseStateContext{
		Store:           h.responseStates(),
		APIKeyID:        responseStateAPIKeyID(r),
		SessionID:       sessionID,
		SessionFallback: sessionFallback,
		ConversationID:  conversationID,
		Model:           native.Model(),
		TTL:             h.responseStateTTL(),
	}
	if state.TTL <= 0 {
		state.TTL = defaultResponseStateTTL
	}
	if previousID != "" && state.Store == nil {
		return nil, nil, NewFieldCapabilityUnsupportedError("previous_response_id", "response_state_store", http.StatusNotImplemented)
	}
	if conversationID != "" && state.Store == nil {
		return nil, nil, NewFieldCapabilityUnsupportedError("conversation", "response_state_store", http.StatusNotImplemented)
	}
	currentItems, err := normalizeResponsesInputItems(native.Fields()["input"])
	if err != nil {
		return nil, nil, err
	}
	history := make([]json.RawMessage, 0)
	if state.Store != nil {
		if previousID != "" {
			raw, found, loadErr := state.Store.LoadResponseState(r.Context(), state.APIKeyID, state.SessionID, previousID)
			if loadErr != nil {
				return nil, nil, fmt.Errorf("load previous response state: %w", loadErr)
			}
			if !found {
				return nil, nil, &chatHTTPError{
					Status: http.StatusBadRequest, Code: "invalid_previous_response_id",
					Message: "previous_response_id was not found for this API key and session",
				}
			}
			payload, decodeErr := decodeResponseStatePayload(raw)
			if decodeErr != nil {
				return nil, nil, decodeErr
			}
			history = append(history, payload.Items...)
		} else if conversationID != "" {
			raw, found, loadErr := state.Store.LoadResponseState(r.Context(), state.APIKeyID, state.SessionID, responseConversationStateID)
			if loadErr != nil {
				return nil, nil, fmt.Errorf("load conversation state: %w", loadErr)
			}
			if found {
				payload, decodeErr := decodeResponseStatePayload(raw)
				if decodeErr != nil {
					return nil, nil, decodeErr
				}
				history = append(history, payload.Items...)
			}
		}
	}
	merged := make([]json.RawMessage, 0, len(history)+len(currentItems))
	merged = append(merged, history...)
	merged = append(merged, currentItems...)
	state.InputItems = merged
	totalItems := len(state.InputItems)
	for _, item := range state.InputItems {
		totalItems += len(item)
	}
	if totalItems > maxResponseStateInputBytes {
		return nil, nil, &chatHTTPError{Status: http.StatusRequestEntityTooLarge, Code: "response_state_too_large", Message: "merged response state exceeds size limit"}
	}
	if previousID == "" && conversationID == "" {
		return native, state, nil
	}
	if conversationID != "" && state.SessionID == "" {
		return nil, nil, NewFieldCapabilityUnsupportedError("conversation", "response_state_store", http.StatusBadRequest)
	}
	fields := native.Fields()
	delete(fields, "previous_response_id")
	delete(fields, "conversation")
	encodedInput, err := json.Marshal(merged)
	if err != nil {
		return nil, nil, err
	}
	fields["input"] = encodedInput
	resolved, err := translate.RebuildNativeResponses(fields)
	if err != nil {
		return nil, nil, &chatHTTPError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "resolved responses state is invalid: " + err.Error()}
	}
	return resolved, state, nil
}

func (h *Handler) responseStates() ResponseStateStore {
	if h == nil {
		return nil
	}
	return h.ResponseStates
}

func (h *Handler) responseStateTTL() time.Duration {
	if h == nil {
		return defaultResponseStateTTL
	}
	if h.ResponseStateTTL > 0 {
		return h.ResponseStateTTL
	}
	return defaultResponseStateTTL
}

func extractResponsesState(raw []byte) (string, []json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return "", nil, fmt.Errorf("decode responses output: %w", err)
	}
	id, _ := rawJSONStringGateway(object["id"])
	outputRaw, ok := object["output"]
	if !ok || string(bytes.TrimSpace(outputRaw)) == "null" {
		return strings.TrimSpace(id), nil, nil
	}
	var output []json.RawMessage
	if err := json.Unmarshal(outputRaw, &output); err != nil {
		return "", nil, fmt.Errorf("decode responses output items: %w", err)
	}
	out := make([]json.RawMessage, len(output))
	for i := range output {
		out[i] = append(json.RawMessage(nil), output[i]...)
	}
	return strings.TrimSpace(id), out, nil
}

func (h *Handler) saveResponsesState(ctx context.Context, state *responseStateContext, responseID string, outputItems []json.RawMessage) error {
	if state == nil || state.Store == nil {
		return nil
	}
	responseID = strings.TrimSpace(responseID)
	if responseID == "" {
		return fmt.Errorf("response state response id required")
	}
	items := make([]json.RawMessage, 0, len(state.InputItems)+len(outputItems))
	for _, item := range state.InputItems {
		items = append(items, append(json.RawMessage(nil), item...))
	}
	for _, item := range outputItems {
		items = append(items, append(json.RawMessage(nil), item...))
	}
	payload, err := json.Marshal(responseStatePayload{
		Version: responseStateVersion, ResponseID: responseID, Model: state.Model, Items: items,
	})
	if err != nil {
		return err
	}
	if len(payload) > maxResponseStateBytes {
		return &chatHTTPError{Status: http.StatusRequestEntityTooLarge, Code: "response_state_too_large", Message: "response state exceeds size limit"}
	}
	if err := state.Store.SaveResponseState(ctx, state.APIKeyID, state.SessionID, responseID, payload, state.TTL); err != nil {
		return fmt.Errorf("save response state: %w", err)
	}
	if state.ConversationID != "" {
		if err := state.Store.SaveResponseState(ctx, state.APIKeyID, state.SessionID, responseConversationStateID, payload, state.TTL); err != nil {
			// A half-written conversation state would let a later turn merge
			// history from an old prefix or skip the just-finished response.
			// Compensate the first row when the store supports exact deletion.
			if deleter, ok := state.Store.(responseStateDeleter); ok {
				if rollbackErr := deleter.DeleteResponseState(ctx, state.APIKeyID, state.SessionID, responseID); rollbackErr != nil {
					return fmt.Errorf("save conversation state: %w (rollback response state: %v)", err, rollbackErr)
				}
			}
			return fmt.Errorf("save conversation state: %w", err)
		}
	}
	return nil
}

// responseStateCaptureWriter forwards stream bytes unchanged while observing
// SSE terminal response objects. It lets the gateway persist the same output
// the client receives without buffering the whole stream.
type responseStateCaptureWriter struct {
	dst              http.ResponseWriter
	lines            []string
	responseID       string
	outputItems      []json.RawMessage
	totalOutputBytes int
	terminal         bool
	overflow         bool
}

func newResponseStateCaptureWriter(dst http.ResponseWriter) *responseStateCaptureWriter {
	return &responseStateCaptureWriter{dst: dst, lines: make([]string, 0, 4)}
}

func (w *responseStateCaptureWriter) Header() http.Header { return w.dst.Header() }

func (w *responseStateCaptureWriter) WriteHeader(status int) { w.dst.WriteHeader(status) }

func (w *responseStateCaptureWriter) Flush() {
	if flusher, ok := w.dst.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *responseStateCaptureWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	if n > 0 {
		w.observe(p[:n])
	}
	return n, err
}

func (w *responseStateCaptureWriter) observe(chunk []byte) {
	if w.overflow || w.totalOutputBytes > maxResponseStateCaptureBytes || len(chunk) == 0 {
		return
	}
	for len(chunk) > 0 {
		newline := bytes.IndexByte(chunk, '\n')
		if newline < 0 {
			w.lines = append(w.lines, string(chunk))
			w.checkOverflow()
			return
		}
		line := string(bytes.TrimSuffix(chunk[:newline], []byte{'\r'}))
		chunk = chunk[newline+1:]
		if line == "" {
			w.flushFrame()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		w.lines = append(w.lines, line)
		w.checkOverflow()
	}
}

func (w *responseStateCaptureWriter) checkOverflow() {
	total := w.totalOutputBytes
	for _, line := range w.lines {
		total += len(line) + 1
		if total > maxResponseStateCaptureBytes {
			w.overflow = true
			w.lines = nil
			return
		}
	}
}

func (w *responseStateCaptureWriter) flushFrame() {
	if len(w.lines) == 0 {
		return
	}
	_, data := corestream.ParseFrame(w.lines)
	w.lines = w.lines[:0]
	if strings.TrimSpace(data) == "" || strings.TrimSpace(data) == "[DONE]" {
		return
	}
	var event map[string]json.RawMessage
	if json.Unmarshal([]byte(data), &event) != nil {
		return
	}
	responseRaw, ok := event["response"]
	if !ok || string(bytes.TrimSpace(responseRaw)) == "null" {
		return
	}
	id, output, err := extractResponsesState(responseRaw)
	if err != nil || id == "" {
		return
	}
	w.responseID = id
	w.outputItems = output
	w.terminal = true
	w.totalOutputBytes += len(data)
}

func (w *responseStateCaptureWriter) Finish() {
	if w == nil || w.overflow {
		return
	}
	if len(w.lines) > 0 {
		w.flushFrame()
	}
}

func (w *responseStateCaptureWriter) Result() (string, []json.RawMessage, bool) {
	w.Finish()
	if w.overflow || w.totalOutputBytes > maxResponseStateCaptureBytes {
		return "", nil, false
	}
	return w.responseID, w.outputItems, true
}

// responseStateFallbackSession derives a stable, non-empty session scope when
// bare previous_response_id is used without a conversation ID or session hint.
// It is strictly scoped to the API key (and requested model) so two keys can
// never read each other's response state, while requests from the same client
// sharing a session hint converge on the same bucket.
func responseStateFallbackSession(r *http.Request, apiKeyID, model string) string {
	hints := []string{"x-conversation-id", "x-session-id", "x-chat-id", "x-thread-id", "x-request-client-id"}
	if r != nil {
		for _, header := range hints {
			if value := strings.TrimSpace(r.Header.Get(header)); value != "" {
				return "fallback:" + scopeHash(apiKeyID, "header:"+header+"="+value, model)
			}
		}
		if client := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); client != "" {
			if comma := strings.IndexByte(client, ','); comma >= 0 {
				client = strings.TrimSpace(client[:comma])
			}
			return "fallback:" + scopeHash(apiKeyID, "client:"+client, model)
		}
		if userAgent := strings.TrimSpace(r.UserAgent()); userAgent != "" {
			return "fallback:" + scopeHash(apiKeyID, "ua:"+userAgent, model)
		}
	}
	return "fallback:" + scopeHash(apiKeyID, "default", model)
}

func scopeHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:16])
}
