package translate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

// MaxNativeRequestBytes bounds a /v1/responses body. Requests carry whole
// conversations with inline images, so the cap is generous; it exists to stop
// an unbounded read, not to police normal traffic.
const MaxNativeRequestBytes = 64 << 20

// NativeResponsesRequest is a complete, validated OpenAI Responses request as
// the client sent it. It owns its bytes and is logically read-only: every
// accessor returns data derived from, or copied out of, the original body, so
// per-attempt rewrites (model mapping, reasoning clamp, prompt policy) can
// never leak into a later failover attempt.
//
// It is deliberately not a ChatRequest. The compatibility path derives one on
// demand through Compat; the native path hands the original fields to an
// adapter that speaks Responses upstream.
type NativeResponsesRequest struct {
	raw    []byte
	fields map[string]json.RawMessage
	model  string
	stream bool
}

// ParseNativeResponses validates a Responses body without flattening it. It
// rejects what no path could serve (non-object bodies, trailing JSON values,
// a missing model or input, and server-side conversation state) and keeps
// every other top-level member, including ones this package does not know.
func ParseNativeResponses(body []byte) (*NativeResponsesRequest, error) {
	raw := append([]byte(nil), bytes.TrimSpace(body)...)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, errors.New("request body must be a JSON object")
	}
	fields, err := decodeNativeResponsesFields(raw)
	if err != nil {
		return nil, err
	}
	return newNativeResponsesRequest(raw, fields)
}

// decodeNativeResponsesFields parses one top-level JSON object into raw members,
// rejecting trailing values after it.
func decodeNativeResponsesFields(raw []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var fields map[string]json.RawMessage
	if err := decoder.Decode(&fields); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("request body must contain a single JSON object")
	}
	if fields == nil {
		return nil, errors.New("request body must be a JSON object")
	}
	return fields, nil
}

// newNativeResponsesRequest validates members and wraps them with owned raw bytes.
func newNativeResponsesRequest(raw []byte, fields map[string]json.RawMessage) (*NativeResponsesRequest, error) {
	model, stream, err := validateNativeResponsesFields(fields)
	if err != nil {
		return nil, err
	}
	return &NativeResponsesRequest{raw: raw, fields: fields, model: model, stream: stream}, nil
}

// validateNativeResponsesFields applies the Responses request validation rules
// to already-decoded top-level members.
func validateNativeResponsesFields(fields map[string]json.RawMessage) (string, bool, error) {
	var stream bool
	model, ok := rawJSONString(fields["model"])
	if !ok || strings.TrimSpace(model) == "" {
		return "", false, errors.New("model required")
	}
	model = strings.TrimSpace(model)

	if value, present := fields["stream"]; present && !isJSONNull(value) {
		if err := json.Unmarshal(value, &stream); err != nil {
			return "", false, errors.New("stream must be a boolean")
		}
	}
	if previous, _ := rawJSONString(fields["previous_response_id"]); strings.TrimSpace(previous) != "" || !emptyJSON(fields["conversation"]) {
		return "", false, errors.New("previous_response_id and conversation are not supported; send the complete conversation in input")
	}
	switch jsonKind(fields["input"]) {
	case '"':
		if text, _ := rawJSONString(fields["input"]); strings.TrimSpace(text) == "" {
			return "", false, errors.New("input required")
		}
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(fields["input"], &items); err != nil {
			return "", false, fmt.Errorf("input: %w", err)
		}
		if len(items) == 0 {
			return "", false, errors.New("input required")
		}
		for index, item := range items {
			if jsonKind(item) != '{' {
				return "", false, fmt.Errorf("input[%d] must be an object", index)
			}
		}
	case 0:
		return "", false, errors.New("input required")
	default:
		return "", false, errors.New("input must be a string or an array")
	}
	if value, present := fields["instructions"]; present && !isJSONNull(value) {
		if kind := jsonKind(value); kind != '"' && kind != '[' {
			return "", false, errors.New("instructions must be a string or an array")
		}
	}
	for _, key := range []string{"tools", "include"} {
		if value, present := fields[key]; present && !isJSONNull(value) && jsonKind(value) != '[' {
			return "", false, fmt.Errorf("%s must be an array", key)
		}
	}
	for _, key := range []string{"reasoning", "text"} {
		if value, present := fields[key]; present && !isJSONNull(value) && jsonKind(value) != '{' {
			return "", false, fmt.Errorf("%s must be an object", key)
		}
	}
	return model, stream, nil
}

// ToolNames derives the declared tool identities from the already-parsed
// top-level members.
//
// The gateway needs these names to restore a namespaced tool on the reply. It
// used to ask for a copy of the whole body and parse that copy again, which
// meant one full-body copy plus one extra top-level decode for every
// /v1/responses request; the members were decoded once in
// ParseNativeResponses, so the parse is repeated here on the tool array alone.
func (r *NativeResponsesRequest) ToolNames() map[string]ResponseToolName {
	if r == nil {
		return nil
	}
	names, err := responseToolNames(r.fields["tools"])
	if err != nil {
		return nil
	}
	return names
}

// Body returns the original request bytes. Callers must not retain and mutate
// the slice; Fields is the mutable per-attempt copy.
func (r *NativeResponsesRequest) Body() []byte {
	if r == nil {
		return nil
	}
	return append([]byte(nil), r.raw...)
}

// Model is the client's model id, including any provider prefix.
func (r *NativeResponsesRequest) Model() string { return r.model }

// Stream is the client's requested output mode, independent of how the
// upstream transports the response.
func (r *NativeResponsesRequest) Stream() bool { return r.stream }

// Fields returns a private copy of the top-level members for one attempt. The
// map and every value slice are fresh, so the caller may rewrite them freely.
func (r *NativeResponsesRequest) Fields() map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(r.fields))
	for key, value := range r.fields {
		out[key] = append(json.RawMessage(nil), value...)
	}
	return out
}

// RebuildNativeResponses builds a new NativeResponsesRequest from a top-level
// fields map (typically Fields() after per-attempt or IR overlays). The source
// request is never mutated, so failover keeps an earlier immutable snapshot.
// Value bytes are written verbatim (preserves float text / nested whitespace);
// object keys are sorted for a stable Body().
func RebuildNativeResponses(fields map[string]json.RawMessage) (*NativeResponsesRequest, error) {
	if len(fields) == 0 {
		return nil, errors.New("request body must be a JSON object")
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var buf bytes.Buffer
	buf.Grow(256)
	buf.WriteByte('{')
	owned := make(map[string]json.RawMessage, len(fields))
	for i, key := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		keyJSON, err := json.Marshal(key)
		if err != nil {
			return nil, err
		}
		buf.Write(keyJSON)
		buf.WriteByte(':')
		value := bytes.TrimSpace(fields[key])
		if len(value) == 0 {
			value = json.RawMessage("null")
		}
		buf.Write(value)
		owned[key] = append(json.RawMessage(nil), value...)
	}
	buf.WriteByte('}')
	if !json.Valid(buf.Bytes()) {
		return nil, errors.New("request body must be valid JSON")
	}
	// validated members are already in hand: wrap them directly instead of
	// decoding the rebuilt buffer a second time.
	return newNativeResponsesRequest(buf.Bytes(), owned)
}

// Compat derives the shared chat form for adapters without native Responses
// support. It may fail for input the chat form cannot carry; that failure is a
// statement about the compatibility path only, never about the request.
func (r *NativeResponsesRequest) Compat() (ResponsesTranslation, error) {
	var source ResponsesRequest
	if err := json.Unmarshal(r.raw, &source); err != nil {
		return ResponsesTranslation{}, err
	}
	return TranslateResponsesRequest(source)
}

// RequestedReasoningEffort is the client's reasoning.effort, empty when absent.
func (r *NativeResponsesRequest) RequestedReasoningEffort() string {
	var reasoning struct {
		Effort string `json:"effort"`
	}
	if value := r.fields["reasoning"]; jsonKind(value) == '{' {
		_ = json.Unmarshal(value, &reasoning)
	}
	return strings.TrimSpace(reasoning.Effort)
}

// SessionSeed is the sticky-routing anchor used when the request cannot be
// expressed in the chat form (the chat form's ContentSessionSeed is preferred
// whenever it exists, so accepted requests keep their existing affinity). It
// hashes only members that stay fixed across turns — model, instructions,
// tools, and the first user item — so appending turns never moves the seed.
// It is empty when there is no user item to anchor on.
func (r *NativeResponsesRequest) SessionSeed() string {
	firstUser := r.firstUserInput()
	if firstUser == "" {
		return ""
	}
	fingerprint, err := json.Marshal(struct {
		Model        string `json:"model"`
		Instructions string `json:"instructions,omitempty"`
		Tools        string `json:"tools,omitempty"`
		FirstUser    string `json:"first_user"`
	}{
		Model:        strings.ToLower(r.model),
		Instructions: compactSessionJSON(r.fields["instructions"]),
		Tools:        compactSessionJSON(r.fields["tools"]),
		FirstUser:    firstUser,
	})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(append([]byte("responses-native\x00"), fingerprint...))
	return hex.EncodeToString(sum[:])
}

func (r *NativeResponsesRequest) firstUserInput() string {
	input := r.fields["input"]
	if jsonKind(input) == '"' {
		return compactSessionJSON(input)
	}
	var items []json.RawMessage
	if json.Unmarshal(input, &items) != nil {
		return ""
	}
	for _, item := range items {
		var probe struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(item, &probe) != nil {
			continue
		}
		if (probe.Type == "" || probe.Type == "message") && strings.EqualFold(probe.Role, "user") {
			return compactSessionJSON(probe.Content)
		}
	}
	return ""
}

func isJSONNull(raw json.RawMessage) bool {
	return len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null"
}

// jsonKind returns the first significant byte of a JSON value: '{', '[', '"',
// or another literal start; 0 when the value is absent or null.
func jsonKind(raw json.RawMessage) byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return 0
	}
	return trimmed[0]
}
