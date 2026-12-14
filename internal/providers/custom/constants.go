package custom

// Custom is the generic OpenAI-compatible provider family: one account is one
// endpoint (base URL + key), so an operator can point cli2api at any hosted
// gateway, relay, Ollama/vLLM server, or vendor API without a reverse proxy.
const (
	// ProviderID is the family id registered in the control plane.
	ProviderID = "custom"
	// CredentialFormat is the canonical stored credential format.
	CredentialFormat = "custom-api-v1"
	// RegionAPI is the single pseudo-region. It exists because accounts and
	// provider policies are keyed by provider×region; the real address lives in
	// each account's credential.
	RegionAPI = "api"

	// ProtocolAuto lets a model id carry its wire: anthropic/<model>,
	// responses/<model>, or openai/<model>. Without a prefix it stays on chat
	// completions.
	ProtocolAuto      = "auto"
	ProtocolOpenAI    = "openai"
	ProtocolAnthropic = "anthropic"
	ProtocolResponses = "responses"

	TemplateOff         = "off"
	TemplateGeneric     = "generic"
	TemplateNewAPI      = "newapi"
	TemplateNewAPIToken = "newapi-token"
	TemplateSub2API     = "sub2api"
	TemplateBilling     = "billing"
	TemplateSiliconFlow = "siliconflow"
	TemplateOpenRouter  = "openrouter"
	TemplateCustom      = "custom"
	maxUsageScriptBytes = 64 << 10

	pathChat      = "/v1/chat/completions"
	pathMessages  = "/v1/messages"
	pathResponses = "/v1/responses"
	pathModels    = "/v1/models"

	headerAPIKey           = "x-api-key"
	headerAnthropicVersion = "anthropic-version"
	anthropicVersion       = "2023-06-01"

	// UserAgent identifies the gateway to upstreams that screen library
	// defaults.
	UserAgent = "cli2api-custom/1.0"
)
