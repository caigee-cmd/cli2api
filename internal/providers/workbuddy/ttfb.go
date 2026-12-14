package workbuddy

import (
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// workbuddyStreamTTFBEnv keeps the historical WorkBuddy-only knob. When it is
// unset the shared provider policy applies, so a bare deployment cannot end up
// with WorkBuddy at 60s while custom and workers use a different default.
const workbuddyStreamTTFBEnv = "WORKBUDDY_STREAM_TTFB_MS"

func resolveFirstByteTimeout() time.Duration {
	return providers.ResolveStreamFirstByteTimeoutOverride(workbuddyStreamTTFBEnv)
}
