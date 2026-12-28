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
	if current == "" {
		return false
	}
	// A channel with a live version but a catalog stamped with no identity is
	// unknown, not fresh. This also covers a request that started before the
	// channel's first version became available.
	if stamped == "" {
		return true
	}
	return current != stamped
}
