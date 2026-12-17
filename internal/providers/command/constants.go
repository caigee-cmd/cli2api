package command

// Pinned upstream constants. Command Code's /alpha/generate is an undocumented,
// CLI-coupled endpoint: the gateway keys on x-command-code-version, so a stale
// value risks rejection. Keep PinnedCLIVersion in step with the published
// `command-code` npm package and fail loudly (see errors.go) rather than
// silently degrading.
const (
	// CredentialFormat is the canonical stored credential format for
	// provider=command.
	CredentialFormat = "command-key-v1"

	// BaseURL is the Command Code API origin. The CLI also ships --local /
	// --staging origins; this adapter only speaks production.
	BaseURL = "https://api.commandcode.ai"

	// PathModels is the (anonymous) model catalog. It is readable without a key
	// and carries each model's context_length + supported_endpoints.
	PathModels = "/provider/v1/models"

	// PathGenerate is the CLI's own generation endpoint. It is not plan-gated,
	// so it serves every plan; on the $1 Go plan it is the only path, since
	// /provider/v1/messages and /provider/v1/chat/completions return
	// 403 upgrade_required there.
	PathGenerate = "/alpha/generate"

	// PathWhoami validates a key. 200 => key resolves.
	PathWhoami = "/alpha/whoami"

	// PathBillingCredits reports the account credit balance.
	PathBillingCredits = "/alpha/billing/credits"

	// KeyPrefix is the shape of a Command Code key ("user_…").
	KeyPrefix = "user_"

	// PinnedCLIVersion is sent as x-command-code-version on /alpha/generate.
	// Verified against the published `command-code` npm package. Override at
	// runtime with CMD_CLI_VERSION when the gateway moves ahead of this build.
	//
	// Bumped 1.65.0 -> 1.96.0: /alpha/generate keys on this value and the adapter
	// had drifted 28 releases behind. Per the reverse-engineered clients, newer
	// releases only raise a drift warning rather than changing the wire shape, so
	// tracking closer to head is the safe direction; CMD_CLI_VERSION still allows
	// jumping ahead without a rebuild.
	PinnedCLIVersion = "1.96.0"

	// CLIEnvironment is the x-cli-environment header value.
	CLIEnvironment = "production"

	// protocol required: /alpha/generate rejects omit of max_tokens.
	// DefaultMaxTokens caps output when the client sends no max_tokens. The
	// gateway clamps anything larger to the model's true ceiling.
	DefaultMaxTokens = 32000

	// QuotaUnit labels credit-denominated usage windows.
	QuotaUnit = "credits"

	// UserAgent is what the official CLI sends on the generate request. A
	// library or browser default would point at an HTTP client rather than a
	// CLI, and this value is documented (the CLI's own `User-Agent: cli`).
	UserAgent = "cli"

	// VersionEnv overrides PinnedCLIVersion without a rebuild.
	VersionEnv = "CMD_CLI_VERSION"
)
