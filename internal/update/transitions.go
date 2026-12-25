package update

// Host updater states persisted by the host daemon. The coordinator mirrors
// these values, but the host status file is the durable source of truth.
const (
	HostStateIdle         = "idle"
	HostStateQueued       = "queued"
	HostStatePreparing    = "preparing"
	HostStatePulling      = "pulling"
	HostStateHostBinary   = "host_binary"
	HostStateImageReady   = "image_ready"
	HostStateRecreating   = "recreating"
	HostStateChecking     = "checking"
	HostStateRollingBack  = "rolling_back"
	HostStateReadyToApply = "ready_to_apply"
	HostStateSucceeded    = "succeeded"
	HostStateFailed       = "failed"
	HostStateRolledBack   = "rolled_back"
	HostStateInterrupted  = "interrupted"
	HostStateUnknown      = "unknown"
	HostStateRecovering   = "recovering"
)

var hostTransitions = map[string]map[string]struct{}{
	HostStateIdle: {
		HostStateQueued:  {},
		HostStateUnknown: {},
	},
	HostStateQueued: {
		HostStatePreparing: {}, HostStatePulling: {}, HostStateHostBinary: {}, HostStateImageReady: {},
		HostStateRecreating: {}, HostStateChecking: {}, HostStateReadyToApply: {}, HostStateSucceeded: {},
		HostStateFailed: {}, HostStateInterrupted: {}, HostStateIdle: {},
	},
	HostStatePreparing: {
		HostStatePulling: {}, HostStateHostBinary: {}, HostStateImageReady: {}, HostStateRecreating: {},
		HostStateChecking: {}, HostStateReadyToApply: {}, HostStateSucceeded: {}, HostStateFailed: {},
		HostStateInterrupted: {}, HostStateIdle: {},
	},
	HostStatePulling: {
		HostStateHostBinary: {}, HostStateImageReady: {}, HostStateRecreating: {}, HostStateChecking: {},
		HostStateReadyToApply: {}, HostStateFailed: {}, HostStateInterrupted: {}, HostStateIdle: {},
	},
	HostStateHostBinary: {
		HostStatePulling: {}, HostStateImageReady: {}, HostStateRecreating: {}, HostStateChecking: {},
		HostStateReadyToApply: {}, HostStateFailed: {}, HostStateInterrupted: {}, HostStateIdle: {},
	},
	HostStateImageReady: {
		HostStateRecreating: {}, HostStateChecking: {}, HostStateReadyToApply: {}, HostStateFailed: {},
		HostStateInterrupted: {}, HostStateIdle: {},
	},
	HostStateRecreating: {
		HostStateChecking: {}, HostStateRollingBack: {}, HostStateRolledBack: {}, HostStateFailed: {}, HostStateInterrupted: {},
	},
	HostStateChecking: {
		HostStateSucceeded: {}, HostStateRollingBack: {}, HostStateRolledBack: {}, HostStateFailed: {}, HostStateInterrupted: {},
	},
	HostStateRollingBack: {
		HostStateChecking: {}, HostStateRolledBack: {}, HostStateInterrupted: {}, HostStateFailed: {},
	},
	HostStateReadyToApply: {
		HostStateQueued: {}, HostStateIdle: {}, HostStateFailed: {}, HostStateInterrupted: {},
	},
	HostStateInterrupted: {
		HostStateRecovering: {}, HostStateFailed: {}, HostStateUnknown: {},
	},
	HostStateUnknown: {
		HostStateRecovering: {}, HostStateFailed: {}, HostStateIdle: {},
	},
	HostStateRecovering: {
		HostStateRollingBack: {}, HostStateChecking: {}, HostStateRolledBack: {}, HostStateFailed: {},
		HostStateInterrupted: {},
	},
	HostStateSucceeded:  {HostStateQueued: {}},
	HostStateFailed:     {HostStateQueued: {}, HostStateRecovering: {}},
	HostStateRolledBack: {HostStateQueued: {}},
}

// CanHostTransition reports whether a host updater state transition is
// explicitly allowed. Same-state observations are idempotent and handled by
// callers without incrementing the persisted revision.
func CanHostTransition(from, to string) bool {
	if from == "" {
		from = HostStateIdle
	}
	if to == "" {
		return false
	}
	if from == to {
		return true
	}
	next, ok := hostTransitions[from]
	if !ok {
		return false
	}
	_, ok = next[to]
	return ok
}

func IsHostTerminalState(state string) bool {
	switch state {
	case HostStateSucceeded, HostStateFailed, HostStateRolledBack:
		return true
	default:
		return false
	}
}

// IsHostActiveState includes fail-closed states that must continue to reject
// new jobs until an authenticated operator recovery completes.
func IsHostActiveState(state string) bool {
	switch state {
	case HostStateQueued, HostStatePreparing, HostStatePulling, HostStateHostBinary, HostStateImageReady,
		HostStateRecreating, HostStateChecking, HostStateRollingBack, HostStateRecovering,
		HostStateInterrupted, HostStateUnknown:
		return true
	default:
		return false
	}
}

func IsHostInProgressState(state string) bool {
	switch state {
	case HostStateQueued, HostStatePreparing, HostStatePulling, HostStateHostBinary, HostStateImageReady,
		HostStateRecreating, HostStateChecking, HostStateRollingBack, HostStateRecovering:
		return true
	default:
		return false
	}
}

func IsHostRecoverableState(state string) bool {
	return state == HostStateUnknown || state == HostStateInterrupted || state == HostStateFailed
}

func IsHostHealthCheckState(state string) bool {
	switch state {
	case HostStateRecreating, HostStateChecking, HostStateRollingBack:
		return true
	default:
		return false
	}
}

// Coordinator-local job states are projections of host jobs plus pre-submit
// phases that only exist inside the application container.
const (
	CoordinatorStatePreparing       = "preparing"
	CoordinatorStateChecking        = "checking"
	CoordinatorStateSubmitting      = "submitting"
	CoordinatorStatePreparingImage  = "preparing_image"
	CoordinatorStateReadyToApply    = "ready_to_apply"
	CoordinatorStateBackingUp       = "backing_up"
	CoordinatorStateRunning         = "running"
	CoordinatorStateApplyingUnknown = "applying_unknown"
	CoordinatorStateSucceeded       = "succeeded"
	CoordinatorStateFailed          = "failed"
	CoordinatorStateRolledBack      = "rolled_back"
	CoordinatorStateInterrupted     = "interrupted"
	CoordinatorStateUnknown         = "unknown"
	CoordinatorStateRecovering      = "recovering"
	CoordinatorStateRollingBack     = "rolling_back"
)

var coordinatorTransitions = map[string]map[string]struct{}{
	"": {
		CoordinatorStatePreparing: {}, CoordinatorStateChecking: {}, CoordinatorStateReadyToApply: {},
		CoordinatorStateRunning: {}, CoordinatorStateBackingUp: {},
	},
	CoordinatorStatePreparing: {
		CoordinatorStateChecking: {}, CoordinatorStateSubmitting: {}, CoordinatorStatePreparingImage: {},
		CoordinatorStateReadyToApply: {}, CoordinatorStateBackingUp: {}, CoordinatorStateRunning: {},
		CoordinatorStateFailed: {}, CoordinatorStateInterrupted: {},
	},
	CoordinatorStateChecking: {
		CoordinatorStateSubmitting: {}, CoordinatorStatePreparingImage: {}, CoordinatorStateReadyToApply: {},
		CoordinatorStateBackingUp: {}, CoordinatorStateRunning: {}, CoordinatorStateSucceeded: {},
		CoordinatorStateRolledBack: {}, CoordinatorStateFailed: {}, CoordinatorStateInterrupted: {},
		CoordinatorStateUnknown: {},
	},
	CoordinatorStateSubmitting: {
		CoordinatorStatePreparingImage: {}, CoordinatorStateReadyToApply: {}, CoordinatorStateBackingUp: {},
		CoordinatorStateRunning: {}, CoordinatorStateApplyingUnknown: {}, CoordinatorStateFailed: {},
		CoordinatorStateInterrupted: {},
	},
	CoordinatorStatePreparingImage: {
		CoordinatorStateReadyToApply: {}, CoordinatorStateBackingUp: {}, CoordinatorStateRunning: {},
		CoordinatorStateFailed: {}, CoordinatorStateInterrupted: {},
	},
	CoordinatorStateReadyToApply: {
		CoordinatorStateBackingUp: {}, CoordinatorStateSubmitting: {}, CoordinatorStateFailed: {},
		CoordinatorStateInterrupted: {}, CoordinatorStatePreparing: {},
	},
	CoordinatorStateBackingUp: {
		CoordinatorStateSubmitting: {}, CoordinatorStateRunning: {}, CoordinatorStateApplyingUnknown: {},
		CoordinatorStateFailed: {}, CoordinatorStateInterrupted: {},
	},
	CoordinatorStateRunning: {
		CoordinatorStateSucceeded: {}, CoordinatorStateFailed: {}, CoordinatorStateRolledBack: {},
		CoordinatorStateInterrupted: {}, CoordinatorStateUnknown: {}, CoordinatorStateApplyingUnknown: {},
		CoordinatorStateReadyToApply: {}, CoordinatorStateRecovering: {},
	},
	CoordinatorStateApplyingUnknown: {
		CoordinatorStateRunning: {}, CoordinatorStateSucceeded: {}, CoordinatorStateFailed: {},
		CoordinatorStateRolledBack: {}, CoordinatorStateInterrupted: {}, CoordinatorStateUnknown: {},
		CoordinatorStateRecovering: {}, CoordinatorStateReadyToApply: {},
	},
	CoordinatorStateInterrupted: {
		CoordinatorStateRecovering: {}, CoordinatorStateRolledBack: {}, CoordinatorStateFailed: {},
		CoordinatorStateUnknown: {},
	},
	CoordinatorStateUnknown: {
		CoordinatorStateRecovering: {}, CoordinatorStateRolledBack: {}, CoordinatorStateFailed: {},
		CoordinatorStateInterrupted: {},
	},
	CoordinatorStateRecovering: {
		CoordinatorStateRollingBack: {}, CoordinatorStateChecking: {}, CoordinatorStateRolledBack: {},
		CoordinatorStateFailed: {}, CoordinatorStateInterrupted: {},
	},
	CoordinatorStateRollingBack: {
		CoordinatorStateRolledBack: {}, CoordinatorStateFailed: {}, CoordinatorStateInterrupted: {},
		CoordinatorStateUnknown: {}, CoordinatorStateRecovering: {},
	},
	CoordinatorStateRolledBack: {CoordinatorStatePreparing: {}},
	CoordinatorStateFailed:     {CoordinatorStatePreparing: {}},
	CoordinatorStateSucceeded:  {CoordinatorStatePreparing: {}},
}

func CanCoordinatorTransition(from, to string) bool {
	if to == "" {
		return false
	}
	if from == to {
		return true
	}
	next, ok := coordinatorTransitions[from]
	if !ok {
		return false
	}
	_, ok = next[to]
	return ok
}

func IsCoordinatorTerminalState(state string) bool {
	switch state {
	case CoordinatorStateSucceeded, CoordinatorStateFailed, CoordinatorStateRolledBack:
		return true
	default:
		return false
	}
}

func IsCoordinatorActiveState(state string) bool {
	switch state {
	case CoordinatorStatePreparing, CoordinatorStateChecking, CoordinatorStateSubmitting, CoordinatorStatePreparingImage,
		CoordinatorStateReadyToApply, CoordinatorStateBackingUp, CoordinatorStateRunning,
		CoordinatorStateApplyingUnknown, CoordinatorStateInterrupted, CoordinatorStateUnknown,
		CoordinatorStateRecovering:
		return true
	default:
		return false
	}
}
