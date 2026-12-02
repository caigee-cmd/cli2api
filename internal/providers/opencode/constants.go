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

	// UserAgent is the client identity sent upstream. The gateway treats a
	// library default as a credential failure, so the value keeps the
	// opencode/<version> shape. UserAgentVersionEnv replaces the pinned
	// version without a rebuild.
	UserAgent           = "opencode/1.19.6"
	UserAgentVersionEnv = "OPENCODE_USER_AGENT_VERSION"

	headerSession          = "x-opencode-session"
	headerAPIKey           = "x-api-key"
	headerAnthropicVersion = "anthropic-version"
	anthropicVersion       = "2023-06-01"

	// QuotaUnit labels the usage windows. The upstream reports a used
	// percentage for each window, not a raw token balance.
	QuotaUnit = "percent"

	// defaultMaxTokens is the Anthropic and Responses protocol default when
	// the client omits max_tokens. It is not a catalog ceiling.
	defaultMaxTokens = 8192
)
