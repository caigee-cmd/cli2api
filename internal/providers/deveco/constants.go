package deveco

import "time"

const (

	// ProviderID is the registry family id.
	ProviderID = "deveco"

	// Host is the DevEco Code origin (CN only).
	Host = "https://cn.devecostudio.huawei.com"

	// Chat gateway path prefix. Streaming and non-streaming are separate URLs.
	chatPath         = "/sse/codeGenie/maas/v2/chat/completions"
	chatNoStreamPath = "/sse/codeGenie/maas/v2/no-stream/chat/completions"
	// exitQueuePath releases the server-side turn slot for one (Session-Id, Chat-Id).
	exitQueuePath = "/sse/codeGenie/exitSessionQueue"
	// modelConfigPath reads the dynamic model catalog.
	modelConfigPath = "/codeGenie/modelConfig"
	// usageQuotaPath reads the account-level shared token pool. DevEco exposes
	// hourly, weekly and monthly windows through the same endpoint.
	usageQuotaPath = "/sse/codeGenie/queryUsageQuota"

	// Login endpoints (same host).
	authApplyPath     = "/console/DevEcoIDE/apply"
	tempTokenCheck    = "/authrouter/auth/api/temptoken/check"
	jwtTokenCheckPath = "/authrouter/auth/api/jwToken/check"

	// AppID is the Huawei app id the login page expects.
	AppID = "1008"

	// clientVersion is the official client version sent in x-deveco-client
	// (deveco-code@<ver>), User-Agent (deveco/<ver>) and modelConfig
	// pluginVersion (CLI.<ver>). One constant, three spots.
	clientVersion = "1.5.5"

	// AccessTokenExpires is the access-token lifetime (30 min, matching the
	// upstream client).
	AccessTokenExpires = 30 * time.Minute

	// refreshSkew is how early the access token is refreshed.
	refreshSkew = 2 * time.Minute

	// loginStateTTL bounds one pending login round.
	loginStateTTL = 10 * time.Minute

	// requestTimeout bounds login / token / catalog round trips.
	requestTimeout = 20 * time.Second

	// exitQueueGrace caps how long a turn waits for the slot release.
	exitQueueGrace = 3 * time.Second
	// exitQueueRetryDelay spaces the one retry of a failed slot release.
	exitQueueRetryDelay = 500 * time.Millisecond

	// realNameVerdictTTL caches a real-name verdict per (uid, accessToken).
	realNameVerdictTTL = 30 * time.Second

	// catalogTTL keeps a good catalog for an hour (same as the reference).
	catalogTTL = time.Hour
	// catalogRetryCooldown is how long a failed refresh keeps the last
	// successful catalog before the next attempt.
	catalogRetryCooldown = 30 * time.Second

	// maxChatBody bounds a buffered non-stream upstream body.
	maxChatBody = 16 << 20

	// Default channel limits (only used when no catalog has been fetched).
	defaultGLMContext = 170000
	defaultGLMOutput  = 32000
	defaultDSContext  = 1048576
	defaultDSOutput   = 131072
	defaultVisionCtx  = 32768
	defaultVisionOut  = 8192
)

// exitQueueTimeout bounds one exitSessionQueue HTTP call.
const exitQueueTimeout = 5 * time.Second

// staticModels is the cold-start fallback. It is consulted only until the
// first successful modelConfig fetch; after that the catalog is authoritative.
var staticModels = []ModelSeed{
	{ID: "GLM-5.3", Context: defaultGLMContext, Output: defaultGLMOutput, Reasoning: true, Levels: []string{"low", "high", "max"}, Default: "high"},
	{ID: "DeepSeek-V4.1-Flash-1017", Context: defaultDSContext, Output: defaultDSOutput, Reasoning: true, Levels: []string{"low", "high", "max"}, Default: "high", Images: true},
}

// ModelSeed is one static fallback model entry.
type ModelSeed struct {
	ID        string
	Context   int
	Output    int
	Images    bool
	Reasoning bool
	Levels    []string
	Default   string
}
