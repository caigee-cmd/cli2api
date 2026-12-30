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
	if value, present := fields["previous_response_id"]; present && !isJSONNull(value) {
		previous, ok := rawJSONString(value)
		if !ok {
			return "", false, errors.New("previous_response_id must be a string")
		}
		if strings.TrimSpace(previous) == "" {
			return "", false, errors.New("previous_response_id must not be empty")
		}
	}
	if value, present := fields["conversation"]; present && !isJSONNull(value) {
		switch jsonKind(value) {
		case '"':
			if id, _ := rawJSONString(value); strings.TrimSpace(id) == "" {
				return "", false, errors.New("conversation must not be empty")
			}
		case '{':
			var conversation map[string]json.RawMessage
			if json.Unmarshal(value, &conversation) != nil {
				return "", false, errors.New("conversation must be an object with an id")
			}
			if id, ok := rawJSONString(conversation["id"]); !ok || strings.TrimSpace(id) == "" {
				return "", false, errors.New("conversation.id required")
			}
		default:
			return "", false, errors.New("conversation must be a string or object")
		}
	}
	switch jsonKind(fields["input"]) {
	case '"':
		if text, _ := rawJSONString(fields["input"]); strings.TrimSpace(text) == "" {
			return "", false, errors.New("input required")
		}
	case '[':
		if err := validateResponsesInputArray(fields["input"]); err != nil {
			return "", false, err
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

// validateResponsesInputArray checks that a non-empty top-level array contains
// only objects. The body was already decoded as valid JSON, so a structural
// scan avoids allocating a []json.RawMessage and a slice element for every turn
// in a long Codex conversation.
func validateResponsesInputArray(raw json.RawMessage) error {
	body := bytes.TrimSpace(raw)
	if len(body) < 2 || body[0] != '[' {
		return errors.New("input required")
	}
	index := 1
	skipSpace := func() {
		for index < len(body) && (body[index] == ' ' || body[index] == '\t' || body[index] == '\r' || body[index] == '\n') {
			index++
		}
	}
	skipSpace()
	if index < len(body) && body[index] == ']' {
		return errors.New("input required")
	}
	for itemIndex := 0; ; itemIndex++ {
		skipSpace()
		if index >= len(body) || body[index] != '{' {
			return fmt.Errorf("input[%d] must be an object", itemIndex)
		}
		depth := 0
		inString := false
		escaped := false
		closed := false
		for index < len(body) {
			ch := body[index]
			index++
			if inString {
				if escaped {
					escaped = false
					continue
				}
				if ch == '\\' {
					escaped = true
					continue
				}
				if ch == '"' {
					inString = false
				}
				continue
			}
			switch ch {
			case '"':
				inString = true
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					closed = true
				}
			}
			if closed {
				break
			}
		}
		if !closed {
			return fmt.Errorf("input[%d] must be an object", itemIndex)
		}
		skipSpace()
		if index >= len(body) {
			return fmt.Errorf("input[%d] must be an object", itemIndex)
		}
		if body[index] == ']' {
			return nil
		}
		if body[index] != ',' {
			return fmt.Errorf("input[%d] must be an object", itemIndex)
		}
		index++
	}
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

// PreviousResponseID returns the client-supplied previous response id. The
// gateway resolves it against the encrypted response-state store before the
// request reaches an upstream; an unresolved value must not be forwarded.
func (r *NativeResponsesRequest) PreviousResponseID() string {
	if r == nil {
		return ""
	}
	value, _ := rawJSONString(r.fields["previous_response_id"])
	return strings.TrimSpace(value)
}

// ConversationID returns the conversation/session id carried by the Responses
// `conversation` member. Both a bare string and {"id":"..."} are accepted.
func (r *NativeResponsesRequest) ConversationID() string {
	if r == nil {
		return ""
	}
	raw := r.fields["conversation"]
	if text, ok := rawJSONString(raw); ok {
		return strings.TrimSpace(text)
	}
	var conversation struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &conversation) == nil {
		return strings.TrimSpace(conversation.ID)
	}
	return ""
}

// HasServerState reports whether the request references gateway-managed
// response or conversation state.
func (r *NativeResponsesRequest) HasServerState() bool {
	return r != nil && (r.PreviousResponseID() != "" || r.ConversationID() != "")
}

// InputSize reports the encoded input member's size without copying it.
func (r *NativeResponsesRequest) InputSize() int {
	return len(r.fields["input"])
}

// Input returns a private copy of the original input member.
func (r *NativeResponsesRequest) Input() json.RawMessage {
	return bytes.Clone(r.fields["input"])
}

// StorePreference reports whether the client explicitly requested or disabled
// response storage.
func (r *NativeResponsesRequest) StorePreference() (store, explicit bool) {
	switch string(bytes.TrimSpace(r.fields["store"])) {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return true, false
	}
}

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
	source, err := r.compatRequest()
	if err != nil {
		return ResponsesTranslation{}, err
	}
	return TranslateResponsesRequest(source)
}

// compatRequest maps the top-level members already decoded and validated by
// ParseNativeResponses. Only the two typed fields need a small decode; every
// other Responses field stays a RawMessage so nested values survive verbatim.
func (r *NativeResponsesRequest) compatRequest() (ResponsesRequest, error) {
	source := ResponsesRequest{
		Model:           r.model,
		Input:           r.fields["input"],
		Instructions:    r.fields["instructions"],
		MaxOutputTokens: r.fields["max_output_tokens"],
		Stream:          r.stream,
		Tools:           r.fields["tools"],
		ToolChoice:      r.fields["tool_choice"],
		Reasoning:       r.fields["reasoning"],
		Temperature:     r.fields["temperature"],
		TopP:            r.fields["top_p"],
		Text:            r.fields["text"],
		Conversation:    r.fields["conversation"],
	}
	if raw, ok := r.fields["previous_response_id"]; ok && !isJSONNull(raw) {
		if err := json.Unmarshal(raw, &source.PreviousID); err != nil {
			return ResponsesRequest{}, err
		}
	}
	if raw, ok := r.fields["parallel_tool_calls"]; ok {
		if err := json.Unmarshal(raw, &source.ParallelToolCalls); err != nil {
			return ResponsesRequest{}, err
		}
	}
	return source, nil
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
