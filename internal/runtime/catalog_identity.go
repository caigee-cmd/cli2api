package runtime

import (
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/versionfeed"
)

// catalogIdentity returns the versionfeed channel and current catalog-only
// client version for a provider account. Empty channel means the provider has
// no catalog version feed (chat-pinned identity only, or no version headers).
func catalogIdentity(provider, region string) (channel, version string) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	region = accounts.NormalizeRegion(region)
	switch provider {
	case "workbuddy":
		if region == "global" {
			channel = "workbuddy-global"
		} else {
			channel = "workbuddy-cn"
		}
	case "kimi":
		channel = "kimi"
	case "opencode":
		channel = "opencode"
	case "trae":
		channel = "trae"
	case "qwenwork":
		channel = "qwenwork-" + region
	default:
		return "", ""
	}
	version = versionfeed.Get(channel)
	return channel, version
}

// catalogIdentityStale reports whether the account's stamped client version
// lags the live versionfeed Get for its channel.
func catalogIdentityStale(channel, stamped string) bool {
	channel = strings.TrimSpace(channel)
	if channel == "" {
		return false
	}
	current := strings.TrimSpace(versionfeed.Get(channel))
	stamped = strings.TrimSpace(stamped)
	if current == "" || stamped == "" {
		return false
	}
	return current != stamped
}
