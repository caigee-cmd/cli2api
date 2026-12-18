package trae

import (
	"context"
	"sync/atomic"
)

// EnginePrepareObj mutates an outbound Trae chat map via exclusive Spec+Hooks.
// fn is the catalog scene (chat_v3 / solo_work_lite). Return true when handled;
// false falls through to legacy prepareBodyObj. Adapters install this from init.
type EnginePrepareObj func(ctx context.Context, body map[string]any, fn string) bool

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
