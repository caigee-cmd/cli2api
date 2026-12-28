package openaicompat

import (
	"context"
	"sync/atomic"
)

// EnginePrepareObj mutates an outbound chat map via exclusive Spec+Hooks.
type EnginePrepareObj func(ctx context.Context, body map[string]any) bool

var enginePrepare atomic.Value // EnginePrepareObj

// SetEnginePrepare installs the Spec+Hooks prepare seam. nil clears it.
func SetEnginePrepare(fn EnginePrepareObj) {
	if fn == nil {
		enginePrepare.Store(EnginePrepareObj(nil))
		return
	}
	enginePrepare.Store(fn)
}

func loadEnginePrepare() EnginePrepareObj {
	v := enginePrepare.Load()
	if v == nil {
		return nil
	}
	fn, _ := v.(EnginePrepareObj)
	return fn
}
