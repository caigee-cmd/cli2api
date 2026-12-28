package adapters_test

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/providers/freemilk"
	"github.com/caigee-cmd/cli2api/internal/providers/kimi"
	"github.com/caigee-cmd/cli2api/internal/providers/workbuddy"
	"github.com/caigee-cmd/cli2api/internal/providers/zhipu"
)

// These providers always force SSE upstream (Spec force_stream + legacy
// collectors). Advertising NativeChatNonStream made every stream=false client
// request send stream=true and then reject the SSE body as "returned a stream
// for a non-stream request". Non-stream requests must use ChatNonStream.
func TestStreamOnlyProvidersDoNotAdvertiseNativeNonStream(t *testing.T) {
	cases := []struct {
		id      string
		adapter providers.Adapter
	}{
		{"workbuddy", workbuddy.NewClient(nil).Adapter()},
		{"kimi", kimi.NewClient(nil).Adapter()},
		{"zhipu", zhipu.NewClient(nil).Adapter()},
		{"freemilk", freemilk.NewClient(nil).Adapter()},
	}
	for _, tc := range cases {
		if tc.adapter.PreferNativeChatNonStream() {
			t.Errorf("%s advertises NativeChatNonStream but its outbound path forces SSE", tc.id)
		}
		if tc.adapter.NativeChatNonStream != nil {
			t.Errorf("%s has NativeChatNonStream wired", tc.id)
		}
	}
}
