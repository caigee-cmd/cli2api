package update

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

type safetyAgent struct {
	mu          sync.Mutex
	status      AgentStatus
	applyReq    ApplyRequest
	recoverReq  RecoveryRequest
	applyCalled chan struct{}
}

func (a *safetyAgent) Status(context.Context) (AgentStatus, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status, nil
}

func (a *safetyAgent) Apply(_ context.Context, request ApplyRequest) (ApplyResponse, error) {
	a.mu.Lock()
	a.applyReq = request
	a.mu.Unlock()
	if a.applyCalled != nil {
		select {
		case a.applyCalled <- struct{}{}:
		default:
		}
	}
	return ApplyResponse{JobID: "agent-job"}, nil
}

func (a *safetyAgent) Recover(_ context.Context, request RecoveryRequest) (AgentStatus, error) {
	a.mu.Lock()
	a.recoverReq = request
	a.mu.Unlock()
	return AgentStatus{Available: true, State: HostStateRecovering, JobID: "agent-job", Revision: 9}, nil
}

func TestCoordinatorPrepareBlocksTrafficAndFailureClears(t *testing.T) {
	checker := &blockingReleaseChecker{started: make(chan struct{})}
	coordinator := &Coordinator{Checker: checker}
	rec := httptest.NewRecorder()
	coordinator.HandlePrepare(rec, httptest.NewRequest(http.MethodPost, "/api/system/update/prepare", nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("prepare = %d body=%s", rec.Code, rec.Body.String())
	}
	if !coordinator.Maintenance.Load() {
		t.Fatal("prepare did not block business traffic immediately")
	}
	select {
	case <-checker.started:
	case <-time.After(time.Second):
		t.Fatal("prepare did not start")
	}
	coordinator.Close()
	waitFor(t, func() bool { return !coordinator.Running.Load() }, "cancelled prepare did not finish")
	if coordinator.Maintenance.Load() {
		t.Fatal("failed prepare left business traffic blocked")
	}
}

func TestCoordinatorMonitorPreparedKeepsTrafficBlockedUntilReady(t *testing.T) {
	withFastUpdaterStatusPoll(t)
	steps := make([]statusStep, 20)
	for i := range steps {
		steps[i] = statusStep{status: AgentStatus{Available: true, State: HostStatePulling, JobID: "agent-job"}}
	}
	steps = append(steps, statusStep{status: AgentStatus{Available: true, State: HostStateReadyToApply, JobID: "agent-job"}})
	agent := &scriptedStatusAgent{steps: steps}
	coordinator := &Coordinator{Agent: agent, Job: &Job{JobID: "local-job", AgentJobID: "agent-job", State: CoordinatorStatePreparingImage}}
	coordinator.Running.Store(true)
	coordinator.goBackground(func() { coordinator.monitorPrepared("local-job", "agent-job") })
	waitFor(t, func() bool { return agent.calls.Load() >= 2 }, "prepare monitor did not poll")
	if !coordinator.Maintenance.Load() {
		t.Fatal("prepare phase released business traffic before ready_to_apply")
	}
	waitFor(t, func() bool {
		job := coordinator.Snapshot()
		return job != nil && job.State == CoordinatorStateReadyToApply && !coordinator.Maintenance.Load()
	}, "ready_to_apply did not release traffic")
	coordinator.Close()
}

func TestCoordinatorVerifiesBackupAndPropagatesHash(t *testing.T) {
	root := t.TempDir()
	backupPath := filepath.Join(root, "backups", "qoder-20260824T010203.000000000Z.db")
	if err := os.MkdirAll(filepath.Dir(backupPath), 0o700); err != nil {
		t.Fatal(err)
	}
	createBackupFixture(t, backupPath)
	verification, err := VerifySQLiteBackup(context.Background(), backupPath)
	if err != nil {
		t.Fatal(err)
	}
	agent := &safetyAgent{status: AgentStatus{Available: true, JobSafetyVersion: AgentJobSafetyVersion, State: HostStateSucceeded, JobID: "agent-job"}}
	coordinator := &Coordinator{
		Agent: agent, DataDir: root,
		Backup: func(context.Context, string, int) (accounts.Backup, error) {
			return accounts.Backup{Name: filepath.Base(backupPath), Path: backupPath, CreatedAt: time.Now()}, nil
		},
		Job: &Job{JobID: "local-job", State: CoordinatorStateBackingUp},
	}
	coordinator.Maintenance.Store(true)
	coordinator.submitOneShot("local-job", "v0.8.19", "v0.8.20", UpdateSourceUpstream, false)
	agent.mu.Lock()
	request := agent.applyReq
	agent.mu.Unlock()
	if request.BackupHash != verification.SHA256 {
		t.Fatalf("apply backup hash = %q, want %q", request.BackupHash, verification.SHA256)
	}
	job := coordinator.Snapshot()
	if job == nil || job.BackupHash != verification.SHA256 {
		t.Fatalf("job backup hash = %+v", job)
	}
	coordinator.Close()
}

func TestCoordinatorForwardsAuthenticatedOperatorRecovery(t *testing.T) {
	agent := &safetyAgent{status: AgentStatus{Available: true, State: HostStateInterrupted, JobID: "agent-job"}}
	coordinator := &Coordinator{Agent: agent, Job: &Job{JobID: "local-job", AgentJobID: "agent-job", State: CoordinatorStateRunning}}
	rec := httptest.NewRecorder()
	coordinator.HandleRecover(rec, httptest.NewRequest(http.MethodPost, "/api/system/update/recover", bytes.NewReader([]byte(`{"action":"retry_rollback"}`))))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("recover = %d body=%s", rec.Code, rec.Body.String())
	}
	agent.mu.Lock()
	action := agent.recoverReq.Action
	agent.mu.Unlock()
	if action != RecoveryActionRetryRollback {
		t.Fatalf("recovery action = %q", action)
	}
}

func TestCoordinatorIgnoresStaleRevision(t *testing.T) {
	agent := &safetyAgent{status: AgentStatus{Available: true, State: HostStateSucceeded, JobID: "agent-job", Revision: 4}}
	coordinator := &Coordinator{
		Agent: agent,
		Job:   &Job{JobID: "local-job", AgentJobID: "agent-job", State: CoordinatorStateRunning, Revision: 5, FencingToken: 2},
	}
	coordinator.Maintenance.Store(true)
	coordinator.Running.Store(true)
	coordinator.observeAgentStatus(agent.status)
	job := coordinator.Snapshot()
	if job.State != CoordinatorStateRunning || !coordinator.Maintenance.Load() || !coordinator.Running.Load() {
		t.Fatalf("stale revision changed job: %+v maintenance=%v running=%v", job, coordinator.Maintenance.Load(), coordinator.Running.Load())
	}
	agent.mu.Lock()
	agent.status.Revision = 6
	agent.mu.Unlock()
	coordinator.observeAgentStatus(agent.status)
	job = coordinator.Snapshot()
	if job.State != CoordinatorStateSucceeded || coordinator.Maintenance.Load() || coordinator.Running.Load() {
		t.Fatalf("new revision did not settle: %+v maintenance=%v running=%v", job, coordinator.Maintenance.Load(), coordinator.Running.Load())
	}
}

func TestHTTPAgentClientRecoverPostsAction(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/recover" {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer local-token" {
			t.Fatalf("authorization = %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"available":true,"state":"recovering","job_id":"job-1"}`))
	}))
	defer server.Close()
	status, err := NewHTTPAgentClient(server.URL, "local-token").Recover(context.Background(), RecoveryRequest{Action: RecoveryActionRetryRollback})
	if err != nil {
		t.Fatal(err)
	}
	if !status.Available || status.State != HostStateRecovering {
		t.Fatalf("status = %+v", status)
	}
}
