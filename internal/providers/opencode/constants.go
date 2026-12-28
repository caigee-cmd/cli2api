package opencode

// Official OpenCode gateways. Region go and region zen share one credential
// shape and differ by base URL and the model-to-protocol table.
const (
	// ProviderID is the family id registered in the control plane.
	ProviderID = "opencode"
	// CredentialFormat is the canonical stored credential format.
	CredentialFormat = "opencode-key-v1"

	// RegionGo is the subscription gateway. RegionZen is pay-as-you-go.
	RegionGo  = "go"
	RegionZen = "zen"

	// GoBaseURL and ZenBaseURL already include the /v1 segment.
	GoBaseURL  = "https://opencode.ai/zen/go/v1"
	ZenBaseURL = "https://opencode.ai/zen/v1"
	// InferenceGoUsageURL is the Go usage route in the current console docs.
	// Chat stays on GoBaseURL. Quota tries that base first and this URL only
	// after a 404 or 405.
	InferenceGoUsageURL = "https://opencode.ai/inference/go/v1/usage"

	pathChat      = "/chat/completions"
	pathMessages  = "/messages"
	pathResponses = "/responses"
	pathModels    = "/models"
	pathUsage     = "/usage"

	// ClientVersion is the pinned opencode release. UserAgent keeps the
	// opencode/<version> shape because the gateway treats a library default as
	// a credential failure. UserAgentVersionEnv replaces the version without a
	// rebuild; the version feed promotes a newer catalog-only UA.
	ClientVersion       = "1.19.6"
	UserAgent           = "opencode/" + ClientVersion
	UserAgentVersionEnv = "OPENCODE_USER_AGENT_VERSION"

	headerSession          = "x-opencode-session"
	headerAPIKey           = "x-api-key"
	headerAnthropicVersion = "anthropic-version"
	anthropicVersion       = "2023-06-01"

	// QuotaUnit labels the usage windows. The upstream reports a used
	// percentage for each window, not a raw token balance.
	QuotaUnit = "percent"

	// protocol required: Anthropic Messages needs max_tokens; Responses omits
	// when the client sent none (see payload.go). This floor is the Messages path.
	// defaultMaxTokens is the Anthropic protocol default when the client omits
	// max_tokens. It is not a catalog ceiling.
	defaultMaxTokens = 8192
)
