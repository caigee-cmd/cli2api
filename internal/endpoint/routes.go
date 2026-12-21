package endpoint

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
)
