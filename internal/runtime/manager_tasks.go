package runtime

import (
	"context"
	"time"
)

// maintenanceTask is one entry in the background maintenance registry. The
// loop only knows cadence and timeout; each task keeps its own semantics, so a
// new maintenance job (credential renewal, liveness, quota) is added in one
// place instead of another if-block in the tick body.
type maintenanceTask struct {
	name string
	// interval is the minimum wait between runs. Zero runs on every tick.
	interval time.Duration
	// initialDelay postpones the first run after the loop starts. It keeps
	// tasks that duplicate boot work (stale quota, credential renewal) from
	// firing on the same second as startup.
	initialDelay time.Duration
	// timeout bounds one run. Zero inherits the loop context.
	timeout time.Duration
	run     func(ctx context.Context, now time.Time)
}

// maintenanceTasks returns the registry in execution order. The order matches
// the historical loop so check-in scheduling still happens before the resource
// sample, and the WorkBuddy pass still runs after the scheduled check-ins.
func (manager *Manager) maintenanceTasks() []maintenanceTask {
	return []maintenanceTask{
		{
			name:     "checkin-status-sync",
			interval: checkinStatusInterval,
			// The status sync is a read-only reconciliation and may take many
			// seconds across accounts, so it keeps its own goroutine exactly as
			// before: the tick must not block behind four upstream calls.
			run: func(ctx context.Context, _ time.Time) { go manager.SyncCheckinStatuses(ctx) },
		},
		{
			name:     "scheduled-checkins",
			interval: 0,
			run:      func(ctx context.Context, now time.Time) { manager.runScheduledCheckins(ctx, now) },
		},
		{
			name:     "workbuddy-daily",
			interval: 0,
			run:      manager.keepaliveWorkBuddyTask,
		},
		{
			name:     "resources",
			interval: 30 * time.Second,
			run:      func(context.Context, time.Time) { manager.sampleResources() },
		},
		{
			name:         "worker-liveness",
			interval:     30 * time.Second,
			initialDelay: 30 * time.Second,
			run:          func(ctx context.Context, _ time.Time) { manager.probeWorkerLiveness(ctx) },
		},
		{
			name:         "stale-quota",
			interval:     staleQuotaInterval,
			initialDelay: staleQuotaInterval,
			run:          func(ctx context.Context, _ time.Time) { manager.refreshStaleQuota(ctx) },
		},
		{
			name:         "credential-refresh",
			interval:     maintenanceSweepInterval,
			initialDelay: maintenanceSweepInterval,
			run:          func(ctx context.Context, _ time.Time) { manager.refreshDueCredentials(ctx) },
		},
		{
			name:         "liveness-probe",
			interval:     maintenanceSweepInterval,
			initialDelay: maintenanceSweepInterval,
			run:          func(ctx context.Context, _ time.Time) { manager.probeDueAccounts(ctx) },
		},
		{
			name:         "quota-policy-refresh",
			interval:     maintenanceSweepInterval,
			initialDelay: maintenanceSweepInterval,
			run:          func(ctx context.Context, _ time.Time) { manager.refreshQuotaByPolicy(ctx) },
		},
	}
}

// keepaliveWorkBuddyTask keeps the historical once-after-22:00 daily pass but
// owns its state on the Manager so the registry can drive it. The cap and gap
// stay inside KeepaliveWorkBuddy; unfinished accounts simply continue on later
// ticks.
func (manager *Manager) keepaliveWorkBuddyTask(ctx context.Context, now time.Time) {
	if manager.workbuddy == nil || now.Hour() < 22 {
		return
	}
	day := now.Format("2006-01-02")
	manager.maintMu.Lock()
	if manager.workbuddyDay != day {
		manager.workbuddyDay = day
		manager.workbuddyDone = map[string]struct{}{}
	}
	done := manager.workbuddyDone
	manager.maintMu.Unlock()
	keepaliveCtx, stop := context.WithTimeout(ctx, keepaliveTickTimeout)
	manager.KeepaliveWorkBuddy(keepaliveCtx, true, done)
	stop()
}
