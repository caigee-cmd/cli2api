package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/endpoint"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// CapabilityUnsupportedCode is the stable machine-readable error code for a
// known protocol capability that this gateway does not implement.
const CapabilityUnsupportedCode = providers.UnsupportedCapabilityCode

const (
	CapabilityChat                        = "chat"
	CapabilityEmbeddings                  = "embeddings"
	CapabilityGeminiModels                = "gemini_models"
	CapabilityGeminiGenerateContent       = "gemini_generate_content"
	CapabilityGeminiStreamGenerateContent = "gemini_stream_generate_content"
	CapabilityAudio                       = "audio"
	CapabilityVideo                       = "video"
)

// CapabilityMatrixEntry is one row of the gateway capability matrix. A false
// Supported value always carries the status and code the HTTP layer must use;
// it must never be silently downgraded to a 404 or a successful empty result.
type CapabilityMatrixEntry struct {
	Capability string `json:"capability"`
	Supported  bool   `json:"supported"`
	Status     int    `json:"status,omitempty"`
	Code       string `json:"code,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

var gatewayCapabilityMatrix = []CapabilityMatrixEntry{
	{Capability: CapabilityChat, Supported: true},
	{Capability: CapabilityEmbeddings, Supported: true},
	{Capability: CapabilityGeminiModels, Supported: true},
	{Capability: CapabilityGeminiGenerateContent, Supported: true},
	{Capability: CapabilityGeminiStreamGenerateContent, Supported: true},
	{Capability: CapabilityAudio, Supported: false, Status: http.StatusNotImplemented, Code: CapabilityUnsupportedCode, Reason: "audio input and audio output are not implemented"},
	{Capability: CapabilityVideo, Supported: false, Status: http.StatusNotImplemented, Code: CapabilityUnsupportedCode, Reason: "video input and video output are not implemented"},
}

// CapabilityMatrix returns a copy of the gateway capability matrix.
func CapabilityMatrix() []CapabilityMatrixEntry {
	out := make([]CapabilityMatrixEntry, len(gatewayCapabilityMatrix))
	copy(out, gatewayCapabilityMatrix)
	return out
}

// GatewayCapabilityMatrix is an explicit-name alias for CapabilityMatrix.
func GatewayCapabilityMatrix() []CapabilityMatrixEntry {
	return CapabilityMatrix()
}

// CapabilitySupported reports whether the named capability is implemented.
// Unknown capabilities fail closed.
func CapabilitySupported(capability string) bool {
	normalized := normalizeCapabilityName(capability)
	for _, entry := range gatewayCapabilityMatrix {
		if entry.Capability == normalized {
			return entry.Supported
		}
	}
	return false
}

func normalizeCapabilityName(capability string) string {
	return strings.ToLower(strings.TrimSpace(capability))
}

// CapabilityUnsupportedError is a typed, HTTP-mappable capability failure.
// Status is 400 when the caller supplied an unsupported media payload and 501
// when a known endpoint capability is not implemented.
type CapabilityUnsupportedError struct {
	Capability string
	Field      string
	Status     int
	Message    string
}

func (e *CapabilityUnsupportedError) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Message) != "" {
		if field := strings.TrimSpace(e.Field); field != "" {
			return fmt.Sprintf("field %q: %s", field, e.Message)
		}
		return e.Message
	}
	capability := strings.TrimSpace(e.Capability)
	if capability == "" {
		capability = "requested capability"
	}
	if field := strings.TrimSpace(e.Field); field != "" {
		return fmt.Sprintf("field %q cannot use capability %q", field, capability)
	}
	return fmt.Sprintf("capability %q is not supported", capability)
}

// NewCapabilityUnsupportedError builds a capability error with a stable code
// and a useful HTTP status. A zero/invalid status defaults to 501.
func NewCapabilityUnsupportedError(capability string, status int) *CapabilityUnsupportedError {
	if status < 400 {
		status = http.StatusNotImplemented
	}
	return &CapabilityUnsupportedError{
		Capability: capability,
		Status:     status,
	}
}

// NewFieldCapabilityUnsupportedError identifies the exact request member that
// cannot be represented by the selected protocol/capability.
func NewFieldCapabilityUnsupportedError(field, capability string, status int) *CapabilityUnsupportedError {
	err := NewCapabilityUnsupportedError(capability, status)
	err.Field = strings.TrimSpace(field)
	return err
}

// IsCapabilityUnsupported reports whether err is a capability failure.
func IsCapabilityUnsupported(err error) bool {
	var capabilityErr *CapabilityUnsupportedError
	return errors.As(err, &capabilityErr)
}

// WriteCapabilityError maps a capability error to the standard gateway error
// envelope. Non-capability errors fall through to the existing classifier.
func WriteCapabilityError(w http.ResponseWriter, err error) {
	if err == nil {
		writeErr(w, http.StatusNotImplemented, CapabilityUnsupportedCode, "requested capability is not supported")
		return
	}
	var capabilityErr *CapabilityUnsupportedError
	if errors.As(err, &capabilityErr) {
		status := capabilityErr.Status
		if status < 400 {
			status = http.StatusNotImplemented
		}
		writeCapabilityErrorJSON(w, status, capabilityErr.Field, capabilityErr.Error())
		return
	}
	var protocolErr *translate.ProtocolCapabilityError
	if errors.As(err, &protocolErr) {
		writeCapabilityErrorJSON(w, http.StatusBadRequest, protocolErr.Field, protocolErr.Error())
		return
	}
	var requestErr *chatHTTPError
	if errors.As(err, &requestErr) {
		writeErr(w, requestErr.Status, requestErr.Code, requestErr.Message)
		return
	}
	WriteClassifiedErr(w, err)
}

func writeCapabilityErrorJSON(w http.ResponseWriter, status int, field, message string) {
	if status < 400 {
		status = http.StatusNotImplemented
	}
	if strings.TrimSpace(field) == "" {
		writeErr(w, status, CapabilityUnsupportedCode, message)
		return
	}
	setErrorSourceHeader(w, executor.CooldownSourceGateway)
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    "invalid_request_error",
			"code":    CapabilityUnsupportedCode,
			"field":   strings.TrimSpace(field),
		},
	})
}

// WriteCapabilityUnsupported writes a 501 unsupported_capability error for a
// known but unimplemented endpoint capability.
func WriteCapabilityUnsupported(w http.ResponseWriter, capability string) {
	WriteCapabilityError(w, NewCapabilityUnsupportedError(capability, http.StatusNotImplemented))
}

// WriteGeminiUnsupportedCapability writes a 400 unsupported_capability error
// for a Gemini request that contains audio/video input or asks for audio/video
// output.
func WriteGeminiUnsupportedCapability(w http.ResponseWriter, capability string) {
	WriteCapabilityError(w, NewCapabilityUnsupportedError(capability, http.StatusBadRequest))
}

// GeminiBlob is the inlineData payload accepted by Gemini generateContent.
type GeminiBlob struct {
	MimeType string `json:"mimeType,omitempty"`
	Data     string `json:"data,omitempty"`
}

func (b *GeminiBlob) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if value, ok, err := rawStringField(raw, "mimeType", "mime_type"); err != nil {
		return err
	} else if ok {
		b.MimeType = value
	}
	if value, ok, err := rawStringField(raw, "data"); err != nil {
		return err
	} else if ok {
		b.Data = value
	}
	return nil
}

// GeminiFileData is the fileData payload accepted by Gemini generateContent.
type GeminiFileData struct {
	MimeType string `json:"mimeType,omitempty"`
	FileURI  string `json:"fileUri,omitempty"`
}

func (f *GeminiFileData) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if value, ok, err := rawStringField(raw, "mimeType", "mime_type"); err != nil {
		return err
	} else if ok {
		f.MimeType = value
	}
	if value, ok, err := rawStringField(raw, "fileUri", "file_uri"); err != nil {
		return err
	} else if ok {
		f.FileURI = value
	}
	return nil
}

// GeminiPart models the content parts Gemini clients send. Both camelCase and
// snake_case wire spellings are accepted because SDKs differ on this detail.
type GeminiPart struct {
	Text                string          `json:"text,omitempty"`
	InlineData          *GeminiBlob     `json:"inlineData,omitempty"`
	FileData            *GeminiFileData `json:"fileData,omitempty"`
	FunctionCall        json.RawMessage `json:"functionCall,omitempty"`
	FunctionResponse    json.RawMessage `json:"functionResponse,omitempty"`
	ExecutableCode      json.RawMessage `json:"executableCode,omitempty"`
	CodeExecutionResult json.RawMessage `json:"codeExecutionResult,omitempty"`
	Thought             *bool           `json:"thought,omitempty"`
	ThoughtSignature    string          `json:"thoughtSignature,omitempty"`
}

func (p *GeminiPart) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if value, ok, err := rawStringField(raw, "text"); err != nil {
		return err
	} else if ok {
		p.Text = value
	}
	if value, ok := lookupRawField(raw, "inlineData", "inline_data"); ok {
		if isJSONNull(value) {
			return fmt.Errorf("inlineData must be an object")
		}
		var blob GeminiBlob
		if err := json.Unmarshal(value, &blob); err != nil {
			return err
		}
		p.InlineData = &blob
	}
	if value, ok := lookupRawField(raw, "fileData", "file_data"); ok {
		if isJSONNull(value) {
			return fmt.Errorf("fileData must be an object")
		}
		var file GeminiFileData
		if err := json.Unmarshal(value, &file); err != nil {
			return err
		}
		p.FileData = &file
	}
	copyRaw := func(dst *json.RawMessage, names ...string) {
		if value, ok := lookupRawField(raw, names...); ok {
			*dst = append(json.RawMessage(nil), value...)
		}
	}
	copyRaw(&p.FunctionCall, "functionCall", "function_call")
	copyRaw(&p.FunctionResponse, "functionResponse", "function_response")
	copyRaw(&p.ExecutableCode, "executableCode", "executable_code")
	copyRaw(&p.CodeExecutionResult, "codeExecutionResult", "code_execution_result")
	if value, ok := lookupRawField(raw, "thought"); ok {
		if isJSONNull(value) {
			return fmt.Errorf("thought must be a boolean")
		}
		var thought bool
		if err := json.Unmarshal(value, &thought); err != nil {
			return err
		}
		p.Thought = &thought
	}
	if value, ok, err := rawStringField(raw, "thoughtSignature", "thought_signature"); err != nil {
		return err
	} else if ok {
		p.ThoughtSignature = value
	}
	return nil
}

// GeminiContent is one turn in a Gemini generateContent request.
type GeminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []GeminiPart `json:"parts"`
}

// GeminiGenerateContentRequest is the parsed Gemini generateContent body.
// RawBody is retained for byte-for-byte provider passthrough.
type GeminiGenerateContentRequest struct {
	Model             string          `json:"-"`
	Stream            bool            `json:"-"`
	Contents          []GeminiContent `json:"contents"`
	SystemInstruction *GeminiContent  `json:"systemInstruction,omitempty"`
	GenerationConfig  json.RawMessage `json:"generationConfig,omitempty"`
	Tools             json.RawMessage `json:"tools,omitempty"`
	ToolConfig        json.RawMessage `json:"toolConfig,omitempty"`
	SafetySettings    json.RawMessage `json:"safetySettings,omitempty"`
	CachedContent     string          `json:"cachedContent,omitempty"`
	RawBody           []byte          `json:"-"`
}

// ParseGeminiGenerateContentRequest validates a Gemini request against the
// model/action selected by the route. Audio and video input/output is rejected
// with a 400 unsupported_capability error instead of being forwarded and
// allowed to fail obscurely upstream.
func ParseGeminiGenerateContentRequest(body []byte, model string, stream bool) (GeminiGenerateContentRequest, error) {
	req := GeminiGenerateContentRequest{Model: strings.TrimSpace(model), Stream: stream}
	if !validGeminiRequestModel(req.Model, stream) {
		return req, invalidGeminiRequest("invalid Gemini model")
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return req, invalidGeminiRequest("request body must be a JSON object")
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &top); err != nil {
		return req, invalidGeminiRequest(err.Error())
	}
	if err := validateGeminiTopLevelFields(top); err != nil {
		return req, err
	}
	contentsRaw, ok := top["contents"]
	if !ok || isJSONNull(contentsRaw) {
		return req, invalidGeminiRequest("contents required")
	}
	if err := validateGeminiContents(contentsRaw); err != nil {
		return req, err
	}
	var contents []GeminiContent
	if err := json.Unmarshal(contentsRaw, &contents); err != nil {
		return req, invalidGeminiRequest("invalid contents: " + err.Error())
	}
	req.Contents = contents

	if raw, ok := lookupRawField(top, "systemInstruction", "system_instruction"); ok && !isJSONNull(raw) {
		if err := validateGeminiContentObject(raw); err != nil {
			return req, err
		}
		var system GeminiContent
		if err := json.Unmarshal(raw, &system); err != nil {
			return req, invalidGeminiRequest("invalid systemInstruction: " + err.Error())
		}
		req.SystemInstruction = &system
	}
	if raw, ok := lookupRawField(top, "generationConfig", "generation_config"); ok && !isJSONNull(raw) {
		if !isJSONObject(raw) {
			return req, invalidGeminiRequest("generationConfig must be an object")
		}
		req.GenerationConfig = append(json.RawMessage(nil), raw...)
	}
	if raw, ok := lookupRawField(top, "tools"); ok {
		req.Tools = append(json.RawMessage(nil), raw...)
	}
	if raw, ok := lookupRawField(top, "toolConfig", "tool_config"); ok {
		req.ToolConfig = append(json.RawMessage(nil), raw...)
	}
	if raw, ok := lookupRawField(top, "safetySettings", "safety_settings"); ok {
		req.SafetySettings = append(json.RawMessage(nil), raw...)
	}
	if value, ok, err := rawStringField(top, "cachedContent", "cached_content"); err != nil {
		return req, invalidGeminiRequest("invalid cachedContent: " + err.Error())
	} else if ok {
		req.CachedContent = value
	}
	if err := detectGeminiRequestCapabilities(top); err != nil {
		return req, err
	}
	req.RawBody = append([]byte(nil), body...)
	return req, nil
}

// DecodeGeminiGenerateContentRequest is an alias for
// ParseGeminiGenerateContentRequest.
func DecodeGeminiGenerateContentRequest(body []byte, model string, stream bool) (GeminiGenerateContentRequest, error) {
	return ParseGeminiGenerateContentRequest(body, model, stream)
}

func validGeminiRequestModel(model string, stream bool) bool {
	if model == "" {
		return false
	}
	route := endpoint.GeminiGenerateContentRoute(model, stream)
	parsed, _, ok := endpoint.ParseGeminiGenerateContentPath(route)
	return ok && parsed == model
}

func validateGeminiContents(raw json.RawMessage) error {
	var contents []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &contents); err != nil {
		return invalidGeminiRequest("contents must be an array of objects")
	}
	if len(contents) == 0 {
		return invalidGeminiRequest("contents must not be empty")
	}
	for i, content := range contents {
		if err := validateGeminiContentMap(content, fmt.Sprintf("contents[%d]", i)); err != nil {
			return err
		}
	}
	return nil
}

func validateGeminiContentObject(raw json.RawMessage) error {
	if !isJSONObject(raw) {
		return invalidGeminiRequest("systemInstruction must be an object")
	}
	var content map[string]json.RawMessage
	if err := json.Unmarshal(raw, &content); err != nil {
		return invalidGeminiRequest("systemInstruction must be an object")
	}
	return validateGeminiContentMap(content, "systemInstruction")
}

func validateGeminiContentMap(content map[string]json.RawMessage, path string) error {
	if roleRaw, ok := content["role"]; ok && !isJSONNull(roleRaw) {
		var role string
		if err := json.Unmarshal(roleRaw, &role); err != nil {
			return invalidGeminiRequest(path + ".role must be a string")
		}
		switch strings.ToLower(strings.TrimSpace(role)) {
		case "", "user", "model", "function":
		default:
			return invalidGeminiRequest(path + ".role must be user, model, or function")
		}
	}
	partsRaw, ok := content["parts"]
	if !ok || isJSONNull(partsRaw) {
		return invalidGeminiRequest(path + ".parts required")
	}
	var parts []map[string]json.RawMessage
	if err := json.Unmarshal(partsRaw, &parts); err != nil {
		return invalidGeminiRequest(path + ".parts must be an array of objects")
	}
	if len(parts) == 0 {
		return invalidGeminiRequest(path + ".parts must not be empty")
	}
	for i, part := range parts {
		if err := inspectGeminiPart(part, fmt.Sprintf("%s.parts[%d]", path, i)); err != nil {
			return err
		}
	}
	return nil
}

func inspectGeminiPart(part map[string]json.RawMessage, path string) error {
	recognized := false
	if _, ok := part["text"]; ok {
		recognized = true
		text, _, err := rawStringField(part, "text")
		if err != nil {
			return invalidGeminiRequest(path + ".text must be a string")
		}
		if strings.TrimSpace(text) == "" {
			return invalidGeminiRequest(path + ".text must not be empty")
		}
	}
	if raw, ok := lookupRawField(part, "inlineData", "inline_data"); ok {
		recognized = true
		if err := inspectGeminiInlineData(raw, path+".inlineData"); err != nil {
			return err
		}
	}
	if raw, ok := lookupRawField(part, "fileData", "file_data"); ok {
		recognized = true
		if err := inspectGeminiFileData(raw, path+".fileData"); err != nil {
			return err
		}
	}
	for _, names := range [][]string{
		{"functionCall", "function_call"},
		{"functionResponse", "function_response"},
		{"executableCode", "executable_code"},
		{"codeExecutionResult", "code_execution_result"},
	} {
		if raw, ok := lookupRawField(part, names...); ok {
			recognized = true
			if !isJSONObject(raw) {
				return invalidGeminiRequest(path + "." + names[0] + " must be an object")
			}
		}
	}
	if !recognized {
		return invalidGeminiRequest(path + " must contain text, inlineData, fileData, functionCall, functionResponse, executableCode, or codeExecutionResult")
	}
	return nil
}

func inspectGeminiInlineData(raw json.RawMessage, path string) error {
	if !isJSONObject(raw) {
		return invalidGeminiRequest(path + " must be an object")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return invalidGeminiRequest(path + " must be an object")
	}
	mime, ok, err := rawStringField(obj, "mimeType", "mime_type")
	if err != nil {
		return invalidGeminiRequest(path + ".mimeType must be a string")
	}
	if !ok || strings.TrimSpace(mime) == "" {
		return invalidGeminiRequest(path + ".mimeType required")
	}
	if capability := mediaCapability(mime); capability != "" {
		return NewFieldCapabilityUnsupportedError(path+".mimeType", capability, http.StatusBadRequest)
	}
	if _, ok, err := rawStringField(obj, "data"); err != nil || !ok {
		return invalidGeminiRequest(path + ".data required and must be a string")
	}
	return nil
}

func inspectGeminiFileData(raw json.RawMessage, path string) error {
	if !isJSONObject(raw) {
		return invalidGeminiRequest(path + " must be an object")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return invalidGeminiRequest(path + " must be an object")
	}
	mime, ok, err := rawStringField(obj, "mimeType", "mime_type")
	if err != nil {
		return invalidGeminiRequest(path + ".mimeType must be a string")
	}
	if !ok || strings.TrimSpace(mime) == "" {
		return invalidGeminiRequest(path + ".mimeType required")
	}
	if capability := mediaCapability(mime); capability != "" {
		return NewFieldCapabilityUnsupportedError(path+".mimeType", capability, http.StatusBadRequest)
	}
	uri, ok, err := rawStringField(obj, "fileUri", "file_uri")
	if err != nil || !ok || strings.TrimSpace(uri) == "" {
		return invalidGeminiRequest(path + ".fileUri required and must be a non-empty string")
	}
	return nil
}

func detectGeminiRequestCapabilities(top map[string]json.RawMessage) error {
	for _, names := range [][]string{
		{"audioConfig", "audio_config"}, {"audio", "audio_input", "audio_output"},
	} {
		if key, _, ok := lookupRawFieldWithName(top, names...); ok {
			return NewFieldCapabilityUnsupportedError(key, CapabilityAudio, http.StatusBadRequest)
		}
	}
	for _, names := range [][]string{
		{"videoConfig", "video_config"}, {"video", "video_input", "video_output"},
	} {
		if key, _, ok := lookupRawFieldWithName(top, names...); ok {
			return NewFieldCapabilityUnsupportedError(key, CapabilityVideo, http.StatusBadRequest)
		}
	}
	genKey, genRaw, ok := lookupRawFieldWithName(top, "generationConfig", "generation_config")
	if !ok || isJSONNull(genRaw) {
		return nil
	}
	if !isJSONObject(genRaw) {
		return invalidGeminiRequest("generationConfig must be an object")
	}
	var gen map[string]json.RawMessage
	if err := json.Unmarshal(genRaw, &gen); err != nil {
		return invalidGeminiRequest("generationConfig must be an object")
	}
	for _, names := range [][]string{{"speechConfig", "speech_config"}, {"audioConfig", "audio_config"}} {
		if key, _, ok := lookupRawFieldWithName(gen, names...); ok {
			return NewFieldCapabilityUnsupportedError(genKey+"."+key, CapabilityAudio, http.StatusBadRequest)
		}
	}
	for _, names := range [][]string{{"videoConfig", "video_config"}} {
		if key, _, ok := lookupRawFieldWithName(gen, names...); ok {
			return NewFieldCapabilityUnsupportedError(genKey+"."+key, CapabilityVideo, http.StatusBadRequest)
		}
	}
	if modalityKey, raw, ok := lookupRawFieldWithName(gen, "responseModalities", "response_modalities"); ok {
		if isJSONNull(raw) {
			return invalidGeminiRequest("generationConfig." + modalityKey + " must be an array of strings")
		}
		var modalities []string
		if err := json.Unmarshal(raw, &modalities); err != nil {
			return invalidGeminiRequest("generationConfig." + modalityKey + " must be an array of strings")
		}
		for i, modality := range modalities {
			switch normalizeCapabilityName(modality) {
			case CapabilityAudio:
				return NewFieldCapabilityUnsupportedError(fmt.Sprintf("%s.%s[%d]", genKey, modalityKey, i), CapabilityAudio, http.StatusBadRequest)
			case CapabilityVideo:
				return NewFieldCapabilityUnsupportedError(fmt.Sprintf("%s.%s[%d]", genKey, modalityKey, i), CapabilityVideo, http.StatusBadRequest)
			}
		}
	}
	if mimeKey, mimeRaw, ok := lookupRawFieldWithName(gen, "responseMimeType", "response_mime_type"); ok {
		mime, _, err := rawStringField(gen, mimeKey)
		if err != nil {
			return invalidGeminiRequest(genKey + "." + mimeKey + " must be a string")
		}
		if capability := mediaCapability(mime); capability != "" {
			return NewFieldCapabilityUnsupportedError(genKey+"."+mimeKey, capability, http.StatusBadRequest)
		}
		_ = mimeRaw
	}
	return nil
}

func validateGeminiTopLevelFields(top map[string]json.RawMessage) error {
	allowed := map[string]struct{}{
		"contents": {}, "systemInstruction": {}, "system_instruction": {},
		"generationConfig": {}, "generation_config": {}, "tools": {},
		"toolConfig": {}, "tool_config": {}, "safetySettings": {}, "safety_settings": {},
		"cachedContent": {}, "cached_content": {},
	}
	for key, value := range top {
		if _, ok := allowed[key]; ok || isJSONNull(value) {
			continue
		}
		return NewFieldCapabilityUnsupportedError(key, CapabilityGeminiGenerateContent, http.StatusBadRequest)
	}
	return nil
}

func mediaCapability(mimeType string) string {
	mimeType = strings.ToLower(strings.TrimSpace(mimeType))
	if semicolon := strings.IndexByte(mimeType, ';'); semicolon >= 0 {
		mimeType = strings.TrimSpace(mimeType[:semicolon])
	}
	major, _, found := strings.Cut(mimeType, "/")
	if !found {
		return ""
	}
	switch major {
	case CapabilityAudio, CapabilityVideo:
		return major
	default:
		return ""
	}
}

func rawStringField(raw map[string]json.RawMessage, names ...string) (string, bool, error) {
	value, ok := lookupRawField(raw, names...)
	if !ok {
		return "", false, nil
	}
	if isJSONNull(value) {
		return "", true, fmt.Errorf("value must be a string")
	}
	var out string
	if err := json.Unmarshal(value, &out); err != nil {
		return "", true, err
	}
	return out, true, nil
}

func lookupRawFieldWithName(raw map[string]json.RawMessage, names ...string) (string, json.RawMessage, bool) {
	for _, name := range names {
		if value, ok := raw[name]; ok {
			return name, value, true
		}
	}
	return "", nil, false
}

func lookupRawField(raw map[string]json.RawMessage, names ...string) (json.RawMessage, bool) {
	for _, name := range names {
		if value, ok := raw[name]; ok {
			return value, true
		}
	}
	return nil, false
}

func isJSONNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

func isJSONObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var obj map[string]json.RawMessage
	return json.Unmarshal(trimmed, &obj) == nil && obj != nil
}

func invalidGeminiRequest(message string) error {
	return &chatHTTPError{Status: http.StatusBadRequest, Code: "invalid_request", Message: message}
}

// ReadGeminiGenerateContentRequest reads a bounded request body and validates
// the Gemini generateContent payload for an already-parsed model/action.
func (h *Handler) ReadGeminiGenerateContentRequest(w http.ResponseWriter, r *http.Request, model string, stream bool) (GeminiGenerateContentRequest, []byte, bool) {
	if r == nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", "request required")
		return GeminiGenerateContentRequest{}, nil, false
	}
	body := decodeRequestBody(w, r, h.maxRequestBodyBytes(), h.maxInflatedBodyBytes())
	defer body.Close()
	if body.err != nil {
		writeRequestBodyError(w, body.err)
		return GeminiGenerateContentRequest{}, nil, false
	}
	raw, err := readConversationBody(body, h.maxInflatedBodyBytes())
	if err == nil {
		err = chargeRequestAnalysisBytes(r.Context(), int64(len(raw)))
	}
	if err != nil {
		if isRequestBodyTooLarge(err) {
			writeRequestBodyError(w, err)
		} else {
			writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		}
		return GeminiGenerateContentRequest{}, nil, false
	}
	req, err := ParseGeminiGenerateContentRequest(raw, model, stream)
	if err != nil {
		WriteGeminiHTTPError(w, err)
		return GeminiGenerateContentRequest{}, nil, false
	}
	return req, raw, true
}

// DecodeGeminiGenerateContentRequestFromPath parses the model/action from
// r.URL.Path and then reads/validates the request body.
func (h *Handler) DecodeGeminiGenerateContentRequestFromPath(w http.ResponseWriter, r *http.Request) (GeminiGenerateContentRequest, []byte, bool) {
	if r == nil || r.URL == nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", "request required")
		return GeminiGenerateContentRequest{}, nil, false
	}
	model, stream, ok := endpoint.ParseGeminiGenerateContentPath(r.URL.Path)
	if !ok {
		writeErr(w, http.StatusNotFound, "unknown_endpoint", "Unsupported Gemini endpoint")
		return GeminiGenerateContentRequest{}, nil, false
	}
	return h.ReadGeminiGenerateContentRequest(w, r, model, stream)
}

// GeminiCandidate is one candidate in a Gemini generateContent response.
type GeminiCandidate struct {
	Content       GeminiContent   `json:"content"`
	FinishReason  string          `json:"finishReason,omitempty"`
	Index         int             `json:"index"`
	SafetyRatings json.RawMessage `json:"safetyRatings,omitempty"`
}

type GeminiUsageMetadata struct {
	PromptTokenCount        int `json:"promptTokenCount,omitempty"`
	CandidatesTokenCount    int `json:"candidatesTokenCount,omitempty"`
	TotalTokenCount         int `json:"totalTokenCount,omitempty"`
	CachedContentTokenCount int `json:"cachedContentTokenCount,omitempty"`
	ThoughtsTokenCount      int `json:"thoughtsTokenCount,omitempty"`
}

type GeminiGenerateContentResponse struct {
	Candidates     []GeminiCandidate    `json:"candidates"`
	PromptFeedback json.RawMessage      `json:"promptFeedback,omitempty"`
	UsageMetadata  *GeminiUsageMetadata `json:"usageMetadata,omitempty"`
	ModelVersion   string               `json:"modelVersion,omitempty"`
	ResponseID     string               `json:"responseId,omitempty"`
}

// NewGeminiGenerateContentResponse builds a standard text candidate response.
func NewGeminiGenerateContentResponse(model, text string, promptTokens, completionTokens int) GeminiGenerateContentResponse {
	total := promptTokens + completionTokens
	return GeminiGenerateContentResponse{
		Candidates: []GeminiCandidate{{
			Content: GeminiContent{
				Role:  "model",
				Parts: []GeminiPart{{Text: text}},
			},
			FinishReason: "STOP",
			Index:        0,
		}},
		UsageMetadata: &GeminiUsageMetadata{
			PromptTokenCount:     promptTokens,
			CandidatesTokenCount: completionTokens,
			TotalTokenCount:      total,
		},
		ModelVersion: model,
	}
}

// WriteGeminiGenerateContentResponse writes a Gemini generateContent JSON
// response.
func WriteGeminiGenerateContentResponse(w http.ResponseWriter, response GeminiGenerateContentResponse) {
	if response.Candidates == nil {
		response.Candidates = []GeminiCandidate{}
	}
	writeJSON(w, http.StatusOK, response)
}

// WriteGeminiResponse is an alias for WriteGeminiGenerateContentResponse.
func WriteGeminiResponse(w http.ResponseWriter, response GeminiGenerateContentResponse) {
	WriteGeminiGenerateContentResponse(w, response)
}

// GeminiModel is one entry in the /v1beta/models response.
type GeminiModel struct {
	Name                       string   `json:"name"`
	DisplayName                string   `json:"displayName,omitempty"`
	Description                string   `json:"description,omitempty"`
	SupportedGenerationMethods []string `json:"supportedGenerationMethods,omitempty"`
}

type GeminiModelsResponse struct {
	Models []GeminiModel `json:"models"`
}

// WriteGeminiModelsResponse writes the Gemini model-list response.
func WriteGeminiModelsResponse(w http.ResponseWriter, models []GeminiModel) {
	if models == nil {
		models = []GeminiModel{}
	}
	writeJSON(w, http.StatusOK, GeminiModelsResponse{Models: models})
}

// writeEndpointCapabilityFallback maps the provider layer's generic
// ErrUnsupported sentinel to the explicit unsupported_capability contract for
// the new endpoint helpers. Existing chat paths keep their historical mapping.
func writeEndpointCapabilityFallback(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, providers.ErrUnsupported) {
		return false
	}
	WriteCapabilityError(w, NewCapabilityUnsupportedError("requested capability", http.StatusNotImplemented))
	return true
}

// WriteGeminiError writes a Google-style error envelope. Gemini SDKs parse
// error.code as the numeric HTTP status and error.status as the canonical RPC
// status, so the OpenAI envelope must never be used on this surface.
func WriteGeminiError(w http.ResponseWriter, status int, code, message string) {
	WriteGeminiGoogleError(w, status, code, message)
}

// WriteGeminiHTTPError maps parser, capability, and execution errors to the
// Google error envelope used by Gemini clients.
func WriteGeminiHTTPError(w http.ResponseWriter, err error) {
	if err == nil {
		WriteGeminiGoogleError(w, http.StatusNotImplemented, CapabilityUnsupportedCode, "requested capability is not supported")
		return
	}
	var capabilityErr *CapabilityUnsupportedError
	if errors.As(err, &capabilityErr) {
		status := capabilityErr.Status
		if status < 400 {
			status = http.StatusNotImplemented
		}
		WriteGeminiGoogleError(w, status, CapabilityUnsupportedCode, capabilityErr.Error())
		return
	}
	if errors.Is(err, providers.ErrUnsupported) {
		WriteGeminiGoogleError(w, http.StatusNotImplemented, CapabilityUnsupportedCode, "requested capability is not supported")
		return
	}
	var requestErr *chatHTTPError
	if errors.As(err, &requestErr) {
		WriteGeminiGoogleError(w, requestErr.Status, requestErr.Code, requestErr.Message)
		return
	}
	classified := executor.ClassifyError(err)
	WriteGeminiGoogleError(w, classified.Status, firstNonEmpty(classified.Code, "upstream_error"), classified.Message)
}

// WriteGeminiRequestError is an alias for WriteGeminiHTTPError.
func WriteGeminiRequestError(w http.ResponseWriter, err error) {
	WriteGeminiHTTPError(w, err)
}

// GeminiHTTPStatus maps an HTTP status to the canonical Google RPC status
// string for callers that need a Google-style error body.
func GeminiHTTPStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusNotImplemented:
		return "UNIMPLEMENTED"
	case http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	default:
		if status >= 500 {
			return "INTERNAL"
		}
		return "INVALID_ARGUMENT"
	}
}

// WriteGeminiGoogleError writes a Google-style error body. It is provided for
// callers that need exact Gemini SDK compatibility; WriteGeminiHTTPError keeps
// the gateway-wide error contract used by the rest of the server.
func WriteGeminiGoogleError(w http.ResponseWriter, status int, code, message string) {
	if status < 400 {
		status = http.StatusBadRequest
	}
	if strings.TrimSpace(code) == "" {
		code = CapabilityUnsupportedCode
	}
	setErrorSourceHeader(w, "gateway")
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"code":    status,
			"type":    code,
			"message": message,
			"status":  GeminiHTTPStatus(status),
			"details": []map[string]any{{
				"@type":  "type.googleapis.com/google.rpc.ErrorInfo",
				"reason": code,
			}},
		},
	})
}
