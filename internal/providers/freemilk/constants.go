package freemilk

import "time"

const (
	ProviderID = "freemilk"

	CredentialFormat = "freemilk-oauth-v1"

	// APIBase serves account, catalog and token refresh.
	APIBase = "https://api.milq.ai"
	// ChatBase serves the OpenAI-compatible chat stream.
	ChatBase = "https://ai.milq.ai"

	// Google client id is the one embedded in FreeMilk 2.4.0. The identity
	// token's audience must be this client or /auth/google rejects it.
	GoogleClientID = "311745113120-qptt8h4kcsb3p2tbd8bpg3n9etvjf3km.apps.googleusercontent.com"
	// GoogleRedirectURI is the redirect registered for that client. It is the
	// app's own URL scheme, not a loopback port, so the operator pastes the
	// redirect URL back into the console.
	GoogleRedirectURI = "com.googleusercontent.apps.311745113120-qptt8h4kcsb3p2tbd8bpg3n9etvjf3km:/oauth2callback"

	// UserAgent matches the signed-in Mac app (build 1179). The account API
	// rejects other clients before it looks at the token.
	UserAgent    = "FreeMilk/1179 CFNetwork/3860.600.21 Darwin/25.5.0"
	ClientType   = "phone_code"
	AppVersion   = "2.4.0"
	BuildChannel = "phonecode"

	loginPendingTTL = 10 * time.Minute
	refreshSkew     = 60 * time.Second
	// refreshTimeout caps the leader's exchange so a hung milq host cannot
	// block every concurrent chat that is waiting on the same account.
	refreshTimeout = 30 * time.Second
)

// hostedModel is one entry from the FreeMilk hosted catalog. Mode is the
// value sent as x-milq-mode; the upstream rejects a chat that omits it.
type hostedModel struct {
	ID            string
	Name          string
	Mode          string
	Format        string
	ContextWindow int
	Images        bool
	Free          bool
	Premium       bool
	Reasoning     bool
}

// GoogleTokenURL is the authorization-code token endpoint. Tests replace it.
var GoogleTokenURL = "https://oauth2.googleapis.com/token"
