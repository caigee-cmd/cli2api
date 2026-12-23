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

func TestAdoptPreparedDoesNotReplaceMismatchedAgentJob(t *testing.T) {
	coordinator := &Coordinator{Job: &Job{JobID: "local-job", AgentJobID: "old-agent-job", State: "running"}}
	got := coordinator.adoptPrepared(AgentStatus{State: "ready_to_apply", JobID: "new-agent-job"})
	if got == nil || got.AgentJobID != "old-agent-job" || got.State != "running" {
		t.Fatalf("mismatched prepared status replaced local job: %+v", got)
	}
}
