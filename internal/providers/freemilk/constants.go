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

	// UserAgent matches the signed-in Mac app (build 1179). The account API
	// rejects other clients before it looks at the token.
	UserAgent    = "FreeMilk/1179 CFNetwork/3860.600.21 Darwin/25.5.0"
	ClientType   = "phone_code"
	AppVersion   = "2.4.0"
	BuildChannel = "phonecode"

	loginPendingTTL = 10 * time.Minute
	refreshSkew     = 60 * time.Second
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

// hostedModels is the catalog observed from FreeMilk 2.4.0. api_format tells
// the app which wire to use; this adapter only speaks chat_completions, so
// responses and anthropic_messages models stay out of the public catalog.
var hostedModels = []hostedModel{
	{ID: "glm-5.3-flash", Name: "GLM 5.3 Flash", Mode: "m2", Format: "chat_completions", ContextWindow: 983040, Images: true, Free: true},
	{ID: "deepseek-v4.1-flash", Name: "DeepSeek V4.1 Flash", Mode: "m10", Format: "chat_completions", ContextWindow: 983040, Images: true, Free: true, Reasoning: true},
	{ID: "kimi-k3.1-pro", Name: "Kimi K3.1 Pro", Mode: "m19", Format: "chat_completions", ContextWindow: 1000000, Images: true, Free: true, Reasoning: true},
}

func modelByID(id string) (hostedModel, bool) {
	for _, model := range hostedModels {
		if model.ID == id {
			return model, true
		}
	}
	return hostedModel{}, false
}
