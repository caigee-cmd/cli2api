package providers

import (
	"context"
	"encoding/json"
)

// EmbeddingInput is one provider-neutral embeddings input. Exactly one of Text
// or TokenIDs is normally populated; adapters may reject an ambiguous value.
type EmbeddingInput struct {
	Text     string `json:"text,omitempty"`
	TokenIDs []int  `json:"token_ids,omitempty"`
}

// EmbeddingsRequest is the normalized request passed to an embeddings
// provider. Raw is optional and preserves the caller's original payload for
// native passthrough without forcing the provider to parse a second shape.
type EmbeddingsRequest struct {
	Model          string           `json:"model"`
	Inputs         []EmbeddingInput `json:"inputs"`
	EncodingFormat string           `json:"encoding_format,omitempty"`
	Dimensions     *int             `json:"dimensions,omitempty"`
	User           string           `json:"user,omitempty"`
	Raw            json.RawMessage  `json:"-"`
}

// EmbeddingData is one provider-neutral embedding result. Vector is used for
// float responses and Base64 for encoded responses; callers may support both.
type EmbeddingData struct {
	Index  int       `json:"index"`
	Vector []float64 `json:"vector,omitempty"`
	Base64 string    `json:"base64,omitempty"`
}

// EmbeddingsUsage is token accounting for an embeddings call.
type EmbeddingsUsage struct {
	PromptTokens int `json:"prompt_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

// EmbeddingsResponse is the provider-neutral result of an embeddings call.
type EmbeddingsResponse struct {
	Model string          `json:"model"`
	Data  []EmbeddingData `json:"data"`
	Usage EmbeddingsUsage `json:"usage"`
}

// EmbeddingsProvider is the optional adapter slot for OpenAI-compatible
// embeddings. It returns a provider-neutral response; the gateway owns the
// public wire envelope and never hands an HTTP response writer to a provider.
type EmbeddingsProvider interface {
	Embed(ctx context.Context, accountID string, req EmbeddingsRequest, options RequestOptions) (EmbeddingsResponse, error)
}

// GeminiBlob is inline binary/media data in a Gemini request part.
type GeminiBlob struct {
	MIMEType string `json:"mime_type,omitempty"`
	Data     string `json:"data,omitempty"`
}

// GeminiFileData is a referenced file/media part.
type GeminiFileData struct {
	MIMEType string `json:"mime_type,omitempty"`
	URI      string `json:"uri,omitempty"`
}

// GeminiPart is one provider-neutral Gemini content part.
type GeminiPart struct {
	Text             string          `json:"text,omitempty"`
	InlineData       *GeminiBlob     `json:"inline_data,omitempty"`
	FileData         *GeminiFileData `json:"file_data,omitempty"`
	FunctionCall     json.RawMessage `json:"function_call,omitempty"`
	FunctionResponse json.RawMessage `json:"function_response,omitempty"`
	ExecutableCode   json.RawMessage `json:"executable_code,omitempty"`
	CodeResult       json.RawMessage `json:"code_result,omitempty"`
	Thought          *bool           `json:"thought,omitempty"`
	ThoughtSignature string          `json:"thought_signature,omitempty"`
}

// GeminiContent is a role-tagged list of Gemini parts.
type GeminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []GeminiPart `json:"parts"`
}

// GeminiGenerationConfig carries the common generation controls without
// binding adapters to a gateway HTTP type.
type GeminiGenerationConfig struct {
	Temperature        *float64        `json:"temperature,omitempty"`
	TopP               *float64        `json:"top_p,omitempty"`
	TopK               *int            `json:"top_k,omitempty"`
	CandidateCount     *int            `json:"candidate_count,omitempty"`
	MaxOutputTokens    *int            `json:"max_output_tokens,omitempty"`
	StopSequences      []string        `json:"stop_sequences,omitempty"`
	ResponseMIMEType   string          `json:"response_mime_type,omitempty"`
	ResponseSchema     json.RawMessage `json:"response_schema,omitempty"`
	ResponseModalities []string        `json:"response_modalities,omitempty"`
	PresencePenalty    *float64        `json:"presence_penalty,omitempty"`
	FrequencyPenalty   *float64        `json:"frequency_penalty,omitempty"`
	Seed               *int64          `json:"seed,omitempty"`
	ThinkingConfig     json.RawMessage `json:"thinking_config,omitempty"`
}

// GeminiRequest is the provider-neutral generateContent request. Raw is
// optional for native passthrough; providers must not depend on HTTP server
// types.
type GeminiRequest struct {
	Model             string                  `json:"model"`
	Contents          []GeminiContent         `json:"contents"`
	SystemInstruction *GeminiContent          `json:"system_instruction,omitempty"`
	GenerationConfig  *GeminiGenerationConfig `json:"generation_config,omitempty"`
	Tools             []json.RawMessage       `json:"tools,omitempty"`
	ToolConfig        json.RawMessage         `json:"tool_config,omitempty"`
	SafetySettings    []json.RawMessage       `json:"safety_settings,omitempty"`
	CachedContent     string                  `json:"cached_content,omitempty"`
	Raw               json.RawMessage         `json:"-"`
}

// GeminiCandidate is one generated candidate.
type GeminiCandidate struct {
	Index         int               `json:"index"`
	Content       GeminiContent     `json:"content"`
	FinishReason  string            `json:"finish_reason,omitempty"`
	SafetyRatings []json.RawMessage `json:"safety_ratings,omitempty"`
}

// GeminiUsageMetadata is provider-neutral token usage for Gemini responses.
type GeminiUsageMetadata struct {
	PromptTokenCount        int `json:"prompt_token_count,omitempty"`
	CandidatesTokenCount    int `json:"candidates_token_count,omitempty"`
	TotalTokenCount         int `json:"total_token_count,omitempty"`
	CachedContentTokenCount int `json:"cached_content_token_count,omitempty"`
	ThoughtsTokenCount      int `json:"thoughts_token_count,omitempty"`
}

// GeminiResponse is the provider-neutral generateContent response.
type GeminiResponse struct {
	Candidates     []GeminiCandidate   `json:"candidates"`
	PromptFeedback json.RawMessage     `json:"prompt_feedback,omitempty"`
	UsageMetadata  GeminiUsageMetadata `json:"usage_metadata,omitempty"`
	ModelVersion   string              `json:"model_version,omitempty"`
	ResponseID     string              `json:"response_id,omitempty"`
}

// GeminiStream is a provider-neutral stream of Gemini responses. Next returns
// io.EOF after the final response; Close releases upstream resources.
type GeminiStream interface {
	Next(ctx context.Context) (GeminiResponse, error)
	Close() error
}

// GeminiProvider is the optional adapter slot for Gemini generateContent and
// streamGenerateContent. A provider that cannot stream must return
// ErrUnsupported from StreamGenerateContent rather than inventing events.
type GeminiProvider interface {
	GenerateContent(ctx context.Context, accountID string, req GeminiRequest, options RequestOptions) (GeminiResponse, error)
	StreamGenerateContent(ctx context.Context, accountID string, req GeminiRequest, options RequestOptions) (GeminiStream, error)
}
