package endpoint

import (
	"net/url"
	"path"
	"strings"
	"unicode"
)

const (
	HealthPath = "/health"
	ReadyPath  = "/ready"

	// Console API version negotiation. The legacy /api/* prefix stays as a
	// compatibility window; new clients should use /api/v1/*.
	ConsoleAPIVersion       = "1"
	ConsoleAPIVersionHeader = "X-CLI2API-API-Version"
	ConsoleAPIVersionPrefix = "/api/v1"
	ModelsPath              = "/v1/models"
	ChatCompletionsPath     = "/v1/chat/completions"
	MessagesPath            = "/v1/messages"
	ResponsesPath           = "/v1/responses"
	EmbeddingsPath          = "/v1/embeddings"

	// Gemini REST routes. The model is a path parameter and may contain dots
	// and slashes (for example "publishers/google/models/gemini-2.5-pro").
	// ParseGeminiGenerateContentPath is the authoritative matcher; the
	// constants below are templates for route registration and documentation.
	GeminiModelsPath                  = "/v1beta/models"
	GeminiGenerateContentPath         = "/v1beta/models/{model}:generateContent"
	GeminiStreamGenerateContentPath   = "/v1beta/models/{model}:streamGenerateContent"
	GeminiGenerateContentAction       = "generateContent"
	GeminiStreamGenerateContentAction = "streamGenerateContent"
)

// GeminiGenerateContentRoute builds the canonical path for a Gemini model
// action. Slashes in the model are preserved because Gemini allows qualified
// model names; every other path-sensitive character is escaped per segment.
func GeminiGenerateContentRoute(model string, stream bool) string {
	action := GeminiGenerateContentAction
	if stream {
		action = GeminiStreamGenerateContentAction
	}
	return GeminiModelsPath + "/" + escapeGeminiModel(model) + ":" + action
}

// GeminiGenerateContentPathFor is an explicit-name alias for
// GeminiGenerateContentRoute.
func GeminiGenerateContentPathFor(model string, stream bool) string {
	return GeminiGenerateContentRoute(model, stream)
}

// ParseGeminiGenerateContentPath parses
// /v1beta/models/{model}:generateContent and
// /v1beta/models/{model}:streamGenerateContent.
//
// The action is split from the right so a model name may contain dots,
// slashes, or even an earlier colon. Empty, traversal, control-character, and
// whitespace-containing model names are rejected rather than normalized into a
// different upstream route.
func ParseGeminiGenerateContentPath(rawPath string) (model string, stream bool, ok bool) {
	const prefix = GeminiModelsPath + "/"
	if !strings.HasPrefix(rawPath, prefix) {
		return "", false, false
	}
	rest := strings.TrimPrefix(rawPath, prefix)
	if rest == "" {
		return "", false, false
	}
	colon := strings.LastIndexByte(rest, ':')
	if colon <= 0 || colon == len(rest)-1 {
		return "", false, false
	}
	rawModel, rawAction := rest[:colon], rest[colon+1:]
	model, err := url.PathUnescape(rawModel)
	if err != nil {
		return "", false, false
	}
	action, err := url.PathUnescape(rawAction)
	if err != nil {
		return "", false, false
	}
	switch action {
	case GeminiGenerateContentAction:
		stream = false
	case GeminiStreamGenerateContentAction:
		stream = true
	default:
		return "", false, false
	}
	if !validGeminiModel(model) {
		return "", false, false
	}
	return model, stream, true
}

// ParseGeminiGenerateContentRoute is an alias for
// ParseGeminiGenerateContentPath.
func ParseGeminiGenerateContentRoute(rawPath string) (model string, stream bool, ok bool) {
	return ParseGeminiGenerateContentPath(rawPath)
}

// IsGeminiGenerateContentPath reports whether rawPath names a supported
// Gemini generateContent action.
func IsGeminiGenerateContentPath(rawPath string) bool {
	_, _, ok := ParseGeminiGenerateContentPath(rawPath)
	return ok
}

// IsGeminiModelsPath reports whether rawPath is the Gemini model-list route.
func IsGeminiModelsPath(rawPath string) bool {
	return rawPath == GeminiModelsPath
}

// IsGeminiPath reports whether rawPath is under the Gemini models namespace.
// It is intentionally broader than IsGeminiGenerateContentPath so callers can
// return a JSON gateway error for unsupported Gemini actions instead of falling
// through to the SPA 404.
func IsGeminiPath(rawPath string) bool {
	return rawPath == GeminiModelsPath || strings.HasPrefix(rawPath, GeminiModelsPath+"/")
}

func escapeGeminiModel(model string) string {
	segments := strings.Split(model, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return strings.Join(segments, "/")
}

func validGeminiModel(model string) bool {
	if model == "" || strings.TrimSpace(model) != model || strings.HasPrefix(model, "/") || strings.HasSuffix(model, "/") {
		return false
	}
	if path.Clean(model) != model {
		return false
	}
	for _, segment := range strings.Split(model, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	for _, r := range model {
		if r < 0x20 || r == 0x7f || r == '?' || r == '#' || r == '\\' || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}
