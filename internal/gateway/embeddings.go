package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// EmbeddingsInputKind identifies the normalized OpenAI embeddings input shape.
type EmbeddingsInputKind string

const (
	EmbeddingsInputString     EmbeddingsInputKind = "string"
	EmbeddingsInputStrings    EmbeddingsInputKind = "strings"
	EmbeddingsInputTokens     EmbeddingsInputKind = "tokens"
	EmbeddingsInputTokenLists EmbeddingsInputKind = "token_lists"
)

// EmbeddingsRequest is the validated OpenAI /v1/embeddings request. Input is
// retained as raw JSON for passthrough, while Texts/TokenIDs expose the
// normalized representation used by routing and provider adapters.
type EmbeddingsRequest struct {
	Model          string              `json:"model"`
	Input          json.RawMessage     `json:"input"`
	EncodingFormat string              `json:"encoding_format,omitempty"`
	Dimensions     *int                `json:"dimensions,omitempty"`
	User           string              `json:"user,omitempty"`
	InputKind      EmbeddingsInputKind `json:"-"`
	Texts          []string            `json:"-"`
	TokenIDs       [][]int             `json:"-"`
}

// InputCount returns the number of independent inputs in the request.
func (r EmbeddingsRequest) InputCount() int {
	switch r.InputKind {
	case EmbeddingsInputString, EmbeddingsInputStrings:
		return len(r.Texts)
	case EmbeddingsInputTokens, EmbeddingsInputTokenLists:
		return len(r.TokenIDs)
	default:
		return 0
	}
}

// EffectiveEncodingFormat returns the OpenAI default when the client omitted
// encoding_format.
func (r EmbeddingsRequest) EffectiveEncodingFormat() string {
	if strings.TrimSpace(r.EncodingFormat) == "" {
		return "float"
	}
	return r.EncodingFormat
}

// ParseEmbeddingsRequest decodes and validates an OpenAI embeddings request.
// Validation is intentionally strict at the gateway boundary: malformed input
// must fail before routing or an upstream call is attempted.
func ParseEmbeddingsRequest(body []byte) (EmbeddingsRequest, error) {
	var req EmbeddingsRequest
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return req, invalidEmbeddingsRequest("request body must be a JSON object")
	}
	if err := json.Unmarshal(trimmed, &req); err != nil {
		return req, invalidEmbeddingsRequest(err.Error())
	}
	req.Model = strings.TrimSpace(req.Model)
	if req.Model == "" {
		return req, invalidEmbeddingsRequest("model required")
	}
	if req.Dimensions != nil && *req.Dimensions <= 0 {
		return req, invalidEmbeddingsRequest("dimensions must be a positive integer")
	}
	format := strings.ToLower(strings.TrimSpace(req.EncodingFormat))
	switch format {
	case "":
	case "float", "base64":
		req.EncodingFormat = format
	default:
		return req, invalidEmbeddingsRequest("encoding_format must be float or base64")
	}
	if len(bytes.TrimSpace(req.Input)) == 0 || string(bytes.TrimSpace(req.Input)) == "null" {
		return req, invalidEmbeddingsRequest("input required")
	}
	kind, texts, tokenIDs, err := parseEmbeddingsInput(req.Input)
	if err != nil {
		return req, err
	}
	req.InputKind = kind
	req.Texts = texts
	req.TokenIDs = tokenIDs
	return req, nil
}

// DecodeEmbeddingsRequest is an alias for ParseEmbeddingsRequest.
func DecodeEmbeddingsRequest(body []byte) (EmbeddingsRequest, error) {
	return ParseEmbeddingsRequest(body)
}

func parseEmbeddingsInput(raw json.RawMessage) (EmbeddingsInputKind, []string, [][]int, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "", nil, nil, invalidEmbeddingsRequest("invalid input: " + err.Error())
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return "", nil, nil, invalidEmbeddingsRequest("invalid input: trailing JSON value")
		}
		return "", nil, nil, invalidEmbeddingsRequest("invalid input: " + err.Error())
	}
	switch input := value.(type) {
	case string:
		if strings.TrimSpace(input) == "" {
			return "", nil, nil, invalidEmbeddingsRequest("input must not be empty")
		}
		return EmbeddingsInputString, []string{input}, nil, nil
	case []any:
		if len(input) == 0 {
			return "", nil, nil, invalidEmbeddingsRequest("input must not be empty")
		}
		switch input[0].(type) {
		case string:
			texts := make([]string, 0, len(input))
			for _, item := range input {
				text, ok := item.(string)
				if !ok || strings.TrimSpace(text) == "" {
					return "", nil, nil, invalidEmbeddingsRequest("input must contain only non-empty strings")
				}
				texts = append(texts, text)
			}
			return EmbeddingsInputStrings, texts, nil, nil
		case json.Number:
			ids, err := parseEmbeddingTokenIDs(input)
			if err != nil {
				return "", nil, nil, err
			}
			return EmbeddingsInputTokens, nil, [][]int{ids}, nil
		case []any:
			lists := make([][]int, 0, len(input))
			for _, item := range input {
				list, ok := item.([]any)
				if !ok || len(list) == 0 {
					return "", nil, nil, invalidEmbeddingsRequest("input must contain non-empty token ID arrays")
				}
				ids, err := parseEmbeddingTokenIDs(list)
				if err != nil {
					return "", nil, nil, err
				}
				lists = append(lists, ids)
			}
			return EmbeddingsInputTokenLists, nil, lists, nil
		default:
			return "", nil, nil, invalidEmbeddingsRequest("input must be a string, string array, token ID array, or token ID arrays")
		}
	default:
		return "", nil, nil, invalidEmbeddingsRequest("input must be a string, string array, token ID array, or token ID arrays")
	}
}

func parseEmbeddingTokenIDs(items []any) ([]int, error) {
	if len(items) == 0 {
		return nil, invalidEmbeddingsRequest("input must not be empty")
	}
	ids := make([]int, 0, len(items))
	for _, item := range items {
		number, ok := item.(json.Number)
		if !ok {
			return nil, invalidEmbeddingsRequest("input must contain only token IDs or strings, not mixed types")
		}
		value, err := strconv.ParseInt(number.String(), 10, 64)
		if err != nil || value < 0 || value > int64(1<<31-1) {
			return nil, invalidEmbeddingsRequest("input token IDs must be non-negative integers")
		}
		ids = append(ids, int(value))
	}
	return ids, nil
}

func invalidEmbeddingsRequest(message string) error {
	return &chatHTTPError{Status: http.StatusBadRequest, Code: "invalid_request", Message: message}
}

// ReadEmbeddingsRequest reads a bounded request body (including gzip/x-gzip),
// parses the OpenAI embeddings body, and writes the appropriate gateway error
// on failure. It is safe for a handler to return immediately when ok is false.
func (h *Handler) ReadEmbeddingsRequest(w http.ResponseWriter, r *http.Request) (EmbeddingsRequest, []byte, bool) {
	if r == nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", "request required")
		return EmbeddingsRequest{}, nil, false
	}
	body := decodeRequestBody(w, r, h.maxRequestBodyBytes(), h.maxInflatedBodyBytes())
	defer body.Close()
	if body.err != nil {
		writeRequestBodyError(w, body.err)
		return EmbeddingsRequest{}, nil, false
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
		return EmbeddingsRequest{}, nil, false
	}
	req, err := ParseEmbeddingsRequest(raw)
	if err != nil {
		WriteEmbeddingsHTTPError(w, err)
		return EmbeddingsRequest{}, nil, false
	}
	return req, raw, true
}

// DecodeEmbeddingsRequest is the Handler-level alias for
// ReadEmbeddingsRequest.
func (h *Handler) DecodeEmbeddingsRequest(w http.ResponseWriter, r *http.Request) (EmbeddingsRequest, []byte, bool) {
	return h.ReadEmbeddingsRequest(w, r)
}

// EmbeddingData is one element of an OpenAI embeddings response. Embedding is
// any so callers can emit []float64 or an encoding_format=base64 string.
type EmbeddingData struct {
	Object    string `json:"object"`
	Embedding any    `json:"embedding"`
	Index     int    `json:"index"`
}

type EmbeddingUsage struct {
	PromptTokens int `json:"prompt_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

type EmbeddingsResponse struct {
	Object string          `json:"object"`
	Data   []EmbeddingData `json:"data"`
	Model  string          `json:"model"`
	Usage  EmbeddingUsage  `json:"usage"`
}

// NewEmbeddingsResponse builds a response with the conventional object names
// and usage totals. Callers may override fields before writing.
func NewEmbeddingsResponse(model string, data []EmbeddingData, promptTokens int) EmbeddingsResponse {
	out := make([]EmbeddingData, len(data))
	copy(out, data)
	for i := range out {
		if out[i].Object == "" {
			out[i].Object = "embedding"
		}
		out[i].Index = i
	}
	return EmbeddingsResponse{
		Object: "list",
		Data:   out,
		Model:  model,
		Usage:  EmbeddingUsage{PromptTokens: promptTokens, TotalTokens: promptTokens},
	}
}

// WriteEmbeddingsResponse writes an OpenAI-shaped embeddings response.
func WriteEmbeddingsResponse(w http.ResponseWriter, response EmbeddingsResponse) {
	if response.Object == "" {
		response.Object = "list"
	}
	if response.Data == nil {
		response.Data = []EmbeddingData{}
	}
	for i := range response.Data {
		if response.Data[i].Object == "" {
			response.Data[i].Object = "embedding"
		}
	}
	if response.Usage.TotalTokens == 0 && response.Usage.PromptTokens > 0 {
		response.Usage.TotalTokens = response.Usage.PromptTokens
	}
	writeJSON(w, http.StatusOK, response)
}

// WriteEmbeddingsError writes an OpenAI-shaped gateway error for embeddings.
func WriteEmbeddingsError(w http.ResponseWriter, status int, code, message string) {
	writeErr(w, status, code, message)
}

// WriteEmbeddingsHTTPError maps a parser or classified execution error to the
// gateway's OpenAI error envelope.
func WriteEmbeddingsHTTPError(w http.ResponseWriter, err error) {
	var capabilityErr *CapabilityUnsupportedError
	if errors.As(err, &capabilityErr) {
		WriteCapabilityError(w, capabilityErr)
		return
	}
	if writeEndpointCapabilityFallback(w, err) {
		return
	}
	var requestErr *chatHTTPError
	if errors.As(err, &requestErr) {
		writeErr(w, requestErr.Status, requestErr.Code, requestErr.Message)
		return
	}
	WriteClassifiedErr(w, err)
}

// WriteEmbeddingsRequestError is an alias for WriteEmbeddingsHTTPError.
func WriteEmbeddingsRequestError(w http.ResponseWriter, err error) {
	WriteEmbeddingsHTTPError(w, err)
}

func embeddingsProviderRequest(req EmbeddingsRequest, raw []byte) providers.EmbeddingsRequest {
	inputs := make([]providers.EmbeddingInput, 0, req.InputCount())
	if len(req.Texts) > 0 {
		for _, text := range req.Texts {
			inputs = append(inputs, providers.EmbeddingInput{Text: text})
		}
	} else {
		for _, ids := range req.TokenIDs {
			inputs = append(inputs, providers.EmbeddingInput{TokenIDs: append([]int(nil), ids...)})
		}
	}
	return providers.EmbeddingsRequest{
		Model:          req.Model,
		Inputs:         inputs,
		EncodingFormat: req.EffectiveEncodingFormat(),
		Dimensions:     req.Dimensions,
		User:           req.User,
		Raw:            append(json.RawMessage(nil), raw...),
	}
}

func embeddingsWireResponse(req EmbeddingsRequest, upstream providers.EmbeddingsResponse, fallbackModel string) (EmbeddingsResponse, error) {
	count := req.InputCount()
	if count <= 0 {
		return EmbeddingsResponse{}, invalidEmbeddingsUpstream("embeddings response has no inputs to match")
	}
	if len(upstream.Data) != count {
		return EmbeddingsResponse{}, invalidEmbeddingsUpstream("embeddings response returned %d vectors for %d inputs", len(upstream.Data), count)
	}
	data := append([]providers.EmbeddingData(nil), upstream.Data...)
	sort.SliceStable(data, func(i, j int) bool { return data[i].Index < data[j].Index })
	seen := make([]bool, count)
	for _, item := range data {
		if item.Index < 0 || item.Index >= count {
			return EmbeddingsResponse{}, invalidEmbeddingsUpstream("embedding index %d out of range 0..%d", item.Index, count-1)
		}
		if seen[item.Index] {
			return EmbeddingsResponse{}, invalidEmbeddingsUpstream("duplicate embedding index %d", item.Index)
		}
		seen[item.Index] = true
	}
	format := req.EffectiveEncodingFormat()
	outData := make([]EmbeddingData, 0, count)
	for _, item := range data {
		var embedding any
		switch format {
		case "base64":
			if item.Base64 != "" {
				if _, err := base64.StdEncoding.DecodeString(item.Base64); err != nil {
					return EmbeddingsResponse{}, invalidEmbeddingsUpstream("embedding %d has invalid base64: %v", item.Index, err)
				}
				embedding = item.Base64
			} else if len(item.Vector) > 0 {
				encoded, err := encodeEmbeddingVector(item.Vector)
				if err != nil {
					return EmbeddingsResponse{}, invalidEmbeddingsUpstream("embedding %d: %v", item.Index, err)
				}
				embedding = encoded
			} else {
				return EmbeddingsResponse{}, invalidEmbeddingsUpstream("embedding %d has no vector", item.Index)
			}
		default:
			if len(item.Vector) > 0 {
				vector, err := validateEmbeddingVector(item.Vector, item.Index)
				if err != nil {
					return EmbeddingsResponse{}, err
				}
				embedding = vector
			} else if item.Base64 != "" {
				vector, err := decodeEmbeddingVector(item.Base64)
				if err != nil {
					return EmbeddingsResponse{}, invalidEmbeddingsUpstream("embedding %d: %v", item.Index, err)
				}
				embedding = vector
			} else {
				return EmbeddingsResponse{}, invalidEmbeddingsUpstream("embedding %d has no vector", item.Index)
			}
		}
		outData = append(outData, EmbeddingData{Object: "embedding", Embedding: embedding, Index: item.Index})
	}
	model := firstNonEmpty(upstream.Model, req.Model, fallbackModel)
	response := NewEmbeddingsResponse(model, outData, upstream.Usage.PromptTokens)
	response.Usage.TotalTokens = upstream.Usage.TotalTokens
	if response.Usage.TotalTokens == 0 {
		response.Usage.TotalTokens = response.Usage.PromptTokens
	}
	return response, nil
}

func validateEmbeddingVector(vector []float64, index int) ([]float64, error) {
	out := make([]float64, len(vector))
	for i, value := range vector {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, invalidEmbeddingsUpstream("embedding %d contains a non-finite value at position %d", index, i)
		}
		out[i] = value
	}
	return out, nil
}

func encodeEmbeddingVector(vector []float64) (string, error) {
	raw := make([]byte, len(vector)*4)
	for i, value := range vector {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return "", fmt.Errorf("vector contains a non-finite value at position %d", i)
		}
		binary.LittleEndian.PutUint32(raw[i*4:], math.Float32bits(float32(value)))
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

func decodeEmbeddingVector(encoded string) ([]float64, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("invalid base64: %w", err)
	}
	if len(raw) == 0 || len(raw)%4 != 0 {
		return nil, fmt.Errorf("base64 embedding length must be a non-zero multiple of 4 bytes")
	}
	out := make([]float64, len(raw)/4)
	for i := range out {
		value := math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return nil, fmt.Errorf("decoded vector contains a non-finite value at position %d", i)
		}
		out[i] = float64(value)
	}
	return out, nil
}

func invalidEmbeddingsUpstream(format string, args ...any) error {
	return &chatHTTPError{Status: http.StatusBadGateway, Code: "invalid_upstream_response", Message: fmt.Sprintf(format, args...)}
}
