package update

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type statusStep struct {
	status AgentStatus
	err    error
}

type scriptedStatusAgent struct {
	mu    sync.Mutex
	steps []statusStep
	calls atomic.Int32
}

func (a *scriptedStatusAgent) Status(context.Context) (AgentStatus, error) {
	call := int(a.calls.Add(1)) - 1
	a.mu.Lock()
	defer a.mu.Unlock()
	if call >= len(a.steps) {
		call = len(a.steps) - 1
	}
	if call < 0 {
		return AgentStatus{}, errors.New("no scripted status")
	}
	return a.steps[call].status, a.steps[call].err
}

func (a *scriptedStatusAgent) Apply(context.Context, ApplyRequest) (ApplyResponse, error) {
	return ApplyResponse{}, nil
}

func withFastUpdaterStatusPoll(t *testing.T) {
	t.Helper()
	previous := updaterStatusPollInterval
	updaterStatusPollInterval = time.Millisecond
	t.Cleanup(func() { updaterStatusPollInterval = previous })
}

func waitFor(t *testing.T, condition func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal(message)
}

func TestRestoreStatusFailsClosedAndRecoversOnLaterStatus(t *testing.T) {
	withFastUpdaterStatusPoll(t)
	agent := &scriptedStatusAgent{steps: []statusStep{
		{err: errors.New("host updater is restarting")},
		{status: AgentStatus{Available: true, State: "idle"}},
	}}
	coordinator := &Coordinator{Agent: agent}
	coordinator.RestoreStatus(context.Background())
	if !coordinator.Maintenance.Load() || !coordinator.Running.Load() {
		t.Fatal("failed startup status probe did not fail closed")
	}
	waitFor(t, func() bool { return !coordinator.Maintenance.Load() && !coordinator.Running.Load() }, "later idle status did not restore readiness")
	coordinator.Close()
	if agent.calls.Load() < 2 {
		t.Fatalf("status probes = %d, want initial failure and later recovery", agent.calls.Load())
	}
}

func TestMonitorIgnoresMismatchedTerminalStatus(t *testing.T) {
	withFastUpdaterStatusPoll(t)
	agent := &scriptedStatusAgent{steps: []statusStep{{status: AgentStatus{
		Available: true, State: "succeeded", JobID: "another-job",
	}}}}
	coordinator := &Coordinator{Agent: agent, Job: &Job{JobID: "update-job", AgentJobID: "expected-job", State: "running"}}
	coordinator.Maintenance.Store(true)
	coordinator.Running.Store(true)
	coordinator.goBackground(func() { coordinator.monitor("update-job", "expected-job") })
	waitFor(t, func() bool { return agent.calls.Load() >= 3 }, "monitor stopped polling a mismatched job")
	job := coordinator.Snapshot()
	if job == nil || job.State != "running" || !coordinator.Maintenance.Load() || !coordinator.Running.Load() {
		t.Fatalf("mismatched terminal status changed lifecycle: job=%+v maintenance=%v running=%v", job, coordinator.Maintenance.Load(), coordinator.Running.Load())
	}
	coordinator.Close()
}

func TestMonitorKeepsMaintenanceAcrossLongActiveApply(t *testing.T) {
	withFastUpdaterStatusPoll(t)
	steps := make([]statusStep, 30)
	for i := range steps {
		steps[i] = statusStep{status: AgentStatus{Available: true, State: "recreating", JobID: "host-job"}}
	}
	steps = append(steps, statusStep{status: AgentStatus{Available: true, State: "succeeded", JobID: "host-job"}})
	agent := &scriptedStatusAgent{steps: steps}
	coordinator := &Coordinator{Agent: agent, Job: &Job{JobID: "update-job", AgentJobID: "host-job", State: "running"}}
	coordinator.Maintenance.Store(true)
	coordinator.Running.Store(true)
	coordinator.goBackground(func() { coordinator.monitor("update-job", "host-job") })
	waitFor(t, func() bool { return coordinator.Snapshot().State == "succeeded" }, "long-running apply did not finish after terminal status")
	if agent.calls.Load() < 31 || coordinator.Maintenance.Load() || coordinator.Running.Load() {
		t.Fatalf("monitor calls=%d flags maintenance:%v running:%v", agent.calls.Load(), coordinator.Maintenance.Load(), coordinator.Running.Load())
	}
	coordinator.Close()
}

func TestMonitorKeepsMaintenanceWhenHostUpdaterRestartsDuringApply(t *testing.T) {
	withFastUpdaterStatusPoll(t)
	agent := &scriptedStatusAgent{steps: []statusStep{{status: AgentStatus{
		Available: true, State: "interrupted", JobID: "host-job", BackupPath: "/data/backups/qoder-20261223T010203.000000000Z.db",
	}}}}
	coordinator := &Coordinator{Agent: agent, Job: &Job{JobID: "update-job", AgentJobID: "host-job", State: "running"}}
	coordinator.Maintenance.Store(true)
	coordinator.Running.Store(true)
	coordinator.goBackground(func() { coordinator.monitor("update-job", "host-job") })
	waitFor(t, func() bool { return agent.calls.Load() >= 3 }, "interrupted apply status was not rechecked")
	job := coordinator.Snapshot()
	if job == nil || job.State != "running" || !coordinator.Maintenance.Load() || !coordinator.Running.Load() {
		t.Fatalf("host restart released maintenance: job=%+v maintenance=%v running=%v", job, coordinator.Maintenance.Load(), coordinator.Running.Load())
	}
	coordinator.Close()
}

func TestRestoreStatusKeepsMaintenanceForRestartedActiveJobWithoutBackup(t *testing.T) {
	withFastUpdaterStatusPoll(t)
	agent := &scriptedStatusAgent{steps: []statusStep{{status: AgentStatus{
		Available: true, State: "failed", JobID: "host-job", Error: updaterRestartedDuringOperation,
	}}}}
	coordinator := &Coordinator{Agent: agent}
	coordinator.RestoreStatus(context.Background())
	if !coordinator.Maintenance.Load() || !coordinator.Running.Load() {
		t.Fatalf("restart failure without backup released maintenance: maintenance=%v running=%v", coordinator.Maintenance.Load(), coordinator.Running.Load())
	}
	job := coordinator.Snapshot()
	if job == nil || job.AgentJobID != "host-job" {
		t.Fatalf("interrupted host job was not adopted: %+v", job)
	}
	coordinator.Close()
}

func TestRestoreStatusAllowsUpdaterProbeWhileBlockingTraffic(t *testing.T) {
	withFastUpdaterStatusPoll(t)
	steps := make([]statusStep, 40)
	for i := range steps {
		steps[i] = statusStep{status: AgentStatus{
			Available: true, State: "checking", JobID: "host-job",
			CurrentVersion: "v0.8.20", TargetVersion: "v0.8.20", Source: "fork",
		}}
	}
	steps = append(steps, statusStep{status: AgentStatus{
		Available: true, State: "succeeded", JobID: "host-job",
		CurrentVersion: "v0.8.20", TargetVersion: "v0.8.20", Source: "fork",
	}})
	coordinator := &Coordinator{Agent: &scriptedStatusAgent{steps: steps}}
	coordinator.RestoreStatus(context.Background())
	if !coordinator.Maintenance.Load() || !coordinator.UpdateProbe.Load() {
		t.Fatalf("startup health-check gates = maintenance:%v probe:%v", coordinator.Maintenance.Load(), coordinator.UpdateProbe.Load())
	}
	if !coordinator.Running.Load() {
		t.Fatal("startup health-check reconciliation did not keep the update job running")
	}
	job := coordinator.Snapshot()
	if job == nil || job.State != "checking" {
		t.Fatalf("adopted startup job = %+v", job)
	}
	waitFor(t, func() bool {
		job := coordinator.Snapshot()
		return job != nil && job.State == "succeeded" && !coordinator.Running.Load() && !coordinator.Maintenance.Load() && !coordinator.UpdateProbe.Load()
	}, "startup health-check status did not settle at succeeded")
	coordinator.Close()
}

func TestRestoreStatusHealthCheckFailsClosedOnUpdaterRestart(t *testing.T) {
	withFastUpdaterStatusPoll(t)
	agent := &scriptedStatusAgent{steps: []statusStep{
		{status: AgentStatus{Available: true, State: "checking", JobID: "host-job", BackupPath: "/data/backups/qoder-20261223T010203.000000000Z.db"}},
		{status: AgentStatus{Available: true, State: "interrupted", JobID: "host-job", BackupPath: "/data/backups/qoder-20261223T010203.000000000Z.db"}},
	}}
	coordinator := &Coordinator{Agent: agent}
	coordinator.RestoreStatus(context.Background())
	waitFor(t, func() bool {
		return agent.calls.Load() >= 3 && coordinator.Maintenance.Load() && !coordinator.UpdateProbe.Load()
	}, "interrupted apply did not fail closed while keeping the monitor alive")
	if !coordinator.Running.Load() {
		t.Fatal("interrupted apply released the running job")
	}
	coordinator.Close()
}

func TestRestoreStatusHealthCheckFailsClosedOnRestartFailure(t *testing.T) {
	withFastUpdaterStatusPoll(t)
	agent := &scriptedStatusAgent{steps: []statusStep{
		{status: AgentStatus{Available: true, State: "checking", JobID: "host-job"}},
		{status: AgentStatus{Available: true, State: "failed", JobID: "host-job", Error: updaterRestartedDuringOperation}},
	}}
	coordinator := &Coordinator{Agent: agent}
	coordinator.RestoreStatus(context.Background())
	waitFor(t, func() bool {
		return agent.calls.Load() >= 4 && coordinator.Maintenance.Load() && !coordinator.UpdateProbe.Load() && coordinator.Running.Load()
	}, "restart failure stopped monitoring or released fail-closed maintenance")
	coordinator.Close()
}

func TestRestoreStatusHealthCheckCancelsWhenUpdaterBecomesIdle(t *testing.T) {
	withFastUpdaterStatusPoll(t)
	agent := &scriptedStatusAgent{steps: []statusStep{
		{status: AgentStatus{Available: true, State: "checking", JobID: "host-job"}},
		{status: AgentStatus{Available: true, State: "idle"}},
	}}
	coordinator := &Coordinator{Agent: agent}
	coordinator.RestoreStatus(context.Background())
	waitFor(t, func() bool {
		job := coordinator.Snapshot()
		return job != nil && job.State == "failed" && job.Error == "Update cancelled" &&
			!coordinator.Maintenance.Load() && !coordinator.UpdateProbe.Load() && !coordinator.Running.Load()
	}, "idle updater did not finish the startup job and release running")
	coordinator.Close()
}

func TestRestoreStatusHealthCheckFailsClosedOnMismatchedJobAndRecovers(t *testing.T) {
	withFastUpdaterStatusPoll(t)
	steps := []statusStep{{status: AgentStatus{Available: true, State: "checking", JobID: "host-job"}}}
	for i := 0; i < 40; i++ {
		steps = append(steps, statusStep{status: AgentStatus{Available: true, State: "succeeded", JobID: "other-job"}})
	}
	steps = append(steps, statusStep{status: AgentStatus{Available: true, State: "succeeded", JobID: "host-job"}})
	agent := &scriptedStatusAgent{steps: steps}
	coordinator := &Coordinator{Agent: agent}
	coordinator.RestoreStatus(context.Background())
	waitFor(t, func() bool {
		return agent.calls.Load() >= 3 && coordinator.Maintenance.Load() && !coordinator.UpdateProbe.Load() && coordinator.Running.Load()
	}, "mismatched job did not fail closed")
	waitFor(t, func() bool {
		job := coordinator.Snapshot()
		return job != nil && job.State == "succeeded" && !coordinator.Maintenance.Load() && !coordinator.UpdateProbe.Load() && !coordinator.Running.Load()
	}, "matching terminal status did not recover from mismatched job")
	coordinator.Close()
}

func TestRestoreStatusHealthCheckFailsClosedOnUnknownAndKeepsMonitoring(t *testing.T) {
	withFastUpdaterStatusPoll(t)
	steps := []statusStep{{status: AgentStatus{Available: true, State: "checking", JobID: "host-job"}}}
	for i := 0; i < 40; i++ {
		steps = append(steps, statusStep{status: AgentStatus{Available: true, State: "unknown", JobID: "host-job"}})
	}
	steps = append(steps, statusStep{status: AgentStatus{Available: true, State: "succeeded", JobID: "host-job"}})
	agent := &scriptedStatusAgent{steps: steps}
	coordinator := &Coordinator{Agent: agent}
	coordinator.RestoreStatus(context.Background())
	waitFor(t, func() bool {
		return agent.calls.Load() >= 3 && coordinator.Maintenance.Load() && !coordinator.UpdateProbe.Load() && coordinator.Running.Load()
	}, "unknown updater status did not fail closed")
	waitFor(t, func() bool {
		job := coordinator.Snapshot()
		return job != nil && job.State == "succeeded" && !coordinator.Maintenance.Load() && !coordinator.UpdateProbe.Load() && !coordinator.Running.Load()
	}, "unknown updater status stopped monitoring before terminal recovery")
	coordinator.Close()
}

func TestRestoreStatusRollingBackAllowsProbeThenUnblocksAfterRollback(t *testing.T) {
	withFastUpdaterStatusPoll(t)
	steps := make([]statusStep, 40)
	for i := range steps {
		steps[i] = statusStep{status: AgentStatus{Available: true, State: "rolling_back", JobID: "host-job", BackupPath: "/data/backups/qoder-20261223T010203.000000000Z.db"}}
	}
	steps = append(steps, statusStep{status: AgentStatus{Available: true, State: "rolled_back", JobID: "host-job", BackupPath: "/data/backups/qoder-20261223T010203.000000000Z.db"}})
	coordinator := &Coordinator{Agent: &scriptedStatusAgent{steps: steps}}
	coordinator.RestoreStatus(context.Background())
	if !coordinator.Maintenance.Load() || !coordinator.UpdateProbe.Load() || !coordinator.Running.Load() {
		t.Fatalf("rollback gates = maintenance:%v probe:%v running:%v", coordinator.Maintenance.Load(), coordinator.UpdateProbe.Load(), coordinator.Running.Load())
	}
	waitFor(t, func() bool {
		job := coordinator.Snapshot()
		return job != nil && job.State == "rolled_back" && !coordinator.Maintenance.Load() && !coordinator.UpdateProbe.Load() && !coordinator.Running.Load()
	}, "rollback did not settle at rolled_back")
	coordinator.Close()
}

func TestRestoreStatusKeepsMaintenanceForImageReadyApply(t *testing.T) {
	withFastUpdaterStatusPoll(t)
	agent := &scriptedStatusAgent{steps: []statusStep{{status: AgentStatus{
		Available: true, State: "image_ready", JobID: "host-job",
		BackupPath: "/data/backups/qoder-20261223T010203.000000000Z.db",
	}}}}
	coordinator := &Coordinator{Agent: agent}
	coordinator.RestoreStatus(context.Background())
	if !coordinator.Maintenance.Load() || coordinator.UpdateProbe.Load() || !coordinator.Running.Load() {
		t.Fatalf("image_ready apply gates = maintenance:%v probe:%v running:%v", coordinator.Maintenance.Load(), coordinator.UpdateProbe.Load(), coordinator.Running.Load())
	}
	if job := coordinator.Snapshot(); job == nil || job.State != "image_ready" {
		t.Fatalf("image_ready job = %+v", job)
	}
	coordinator.Close()
}

func TestObserveAgentStatusKeepsTrafficBlockedAndProbeOpenDuringHealthCheck(t *testing.T) {
	coordinator := &Coordinator{Job: &Job{JobID: "local-job", AgentJobID: "host-job", State: "checking"}}
	coordinator.Maintenance.Store(true)
	coordinator.UpdateProbe.Store(true)
	coordinator.Running.Store(true)
	coordinator.observeAgentStatus(AgentStatus{Available: true, State: "checking", JobID: "host-job"})
	if !coordinator.Maintenance.Load() || !coordinator.UpdateProbe.Load() || !coordinator.Running.Load() {
		t.Fatalf("health-check observation changed gates: maintenance=%v probe=%v running=%v", coordinator.Maintenance.Load(), coordinator.UpdateProbe.Load(), coordinator.Running.Load())
	}
	coordinator.observeAgentStatus(AgentStatus{Available: true, State: "interrupted", JobID: "host-job"})
	if !coordinator.Maintenance.Load() || coordinator.UpdateProbe.Load() || !coordinator.Running.Load() {
		t.Fatalf("interrupted observation did not fail closed: maintenance=%v probe=%v running=%v", coordinator.Maintenance.Load(), coordinator.UpdateProbe.Load(), coordinator.Running.Load())
	}
	coordinator.observeAgentStatus(AgentStatus{Available: true, State: "succeeded", JobID: "host-job"})
	if coordinator.Maintenance.Load() || coordinator.UpdateProbe.Load() || coordinator.Running.Load() {
		t.Fatalf("terminal observation left gates set: maintenance=%v probe=%v running=%v", coordinator.Maintenance.Load(), coordinator.UpdateProbe.Load(), coordinator.Running.Load())
	}
}

func TestObserveAgentStatusIgnoresStaleActiveStatusAfterTerminal(t *testing.T) {
	coordinator := &Coordinator{Job: &Job{JobID: "local-job", AgentJobID: "host-job", State: "succeeded"}}
	coordinator.observeAgentStatus(AgentStatus{Available: true, State: "checking", JobID: "host-job"})
	if coordinator.Maintenance.Load() || coordinator.UpdateProbe.Load() || coordinator.Running.Load() {
		t.Fatalf("stale active status revived terminal job: maintenance=%v probe=%v running=%v", coordinator.Maintenance.Load(), coordinator.UpdateProbe.Load(), coordinator.Running.Load())
	}
	if job := coordinator.Snapshot(); job == nil || job.State != "succeeded" {
		t.Fatalf("stale active status changed job: %+v", job)
	}
}

func TestAdoptPreparedDoesNotReplaceMismatchedAgentJob(t *testing.T) {
	coordinator := &Coordinator{Job: &Job{JobID: "local-job", AgentJobID: "old-agent-job", State: "running"}}
	got := coordinator.adoptPrepared(AgentStatus{State: "ready_to_apply", JobID: "new-agent-job"})
	if got == nil || got.AgentJobID != "old-agent-job" || got.State != "running" {
		t.Fatalf("mismatched prepared status replaced local job: %+v", got)
	}
}

// A deployment without a managed updater must serve traffic. RestoreStatus
// must not enable maintenance when there is no agent to reconcile with, or the
// gateway would block every request forever while it retries an unreachable
// updater socket.
func TestRestoreStatusWithoutAgentNeverEntersMaintenance(t *testing.T) {
	coordinator := &Coordinator{}
	coordinator.RestoreStatus(context.Background())
	if coordinator.Maintenance.Load() {
		t.Fatal("maintenance must stay disabled without a managed updater agent")
	}
	if coordinator.Running.Load() {
		t.Fatal("no update job should be running without a managed updater agent")
	}
	if coordinator.UpdateProbe.Load() {
		t.Fatal("update probe must stay disabled without a managed updater agent")
	}
}

// An unreachable agent must not be confused with a disabled one: it still
// reports the daemon as unavailable rather than panicking.
func TestAgentStatusWithoutAgentReportsUnavailable(t *testing.T) {
	coordinator := &Coordinator{}
	status, err := coordinator.agentStatus(context.Background())
	if err == nil {
		t.Fatal("expected an error when no agent is configured")
	}
	if status.Available {
		t.Fatal("status must not claim availability without an agent")
	}
}
