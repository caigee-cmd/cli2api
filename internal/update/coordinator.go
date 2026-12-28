package update

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

type ReleaseChecker interface {
	Check(context.Context, bool) (Info, error)
}

// Coordinator dependencies are injected before serving requests and must not
// be replaced while requests or background update tasks are running.
type Coordinator struct {
	Checker ReleaseChecker
	Agent   Agent
	Backup  func(context.Context, string, int) (accounts.Backup, error)
	DataDir string

	Maintenance atomic.Bool
	// UpdateProbe allows the host updater's readiness check to pass while
	// Maintenance keeps business traffic blocked during a startup health check
	// or rollback. It must never be used to bypass Maintenance for /api or /v1.
	UpdateProbe  atomic.Bool
	Running      atomic.Bool
	mu           sync.Mutex
	Job          *Job
	lastRevision uint64

	// Background update jobs (prepare/apply/monitor) share one lifecycle so
	// App.Close can cancel in-flight HTTP/SQLite work and wait for it before
	// the store closes.
	lifecycleMu sync.Mutex
	bgCtx       context.Context
	bgCancel    context.CancelFunc
	bgClosed    bool
	bgWG        sync.WaitGroup
}

const updaterStatusRequestTimeout = 3 * time.Second
const updaterRestartedDuringOperation = "updater restarted during an active operation"

var updaterStatusPollInterval = 2 * time.Second

func (c *Coordinator) backgroundContext() context.Context {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	if c.bgCtx == nil {
		c.bgCtx, c.bgCancel = context.WithCancel(context.Background())
	}
	return c.bgCtx
}

func (c *Coordinator) goBackground(fn func()) {
	if c == nil || fn == nil {
		return
	}
	c.lifecycleMu.Lock()
	if c.bgClosed {
		c.lifecycleMu.Unlock()
		return
	}
	if c.bgCtx == nil {
		c.bgCtx, c.bgCancel = context.WithCancel(context.Background())
	}
	c.bgWG.Add(1)
	c.lifecycleMu.Unlock()
	go func() {
		defer c.bgWG.Done()
		fn()
	}()
}

// Close cancels and waits for background update work. Safe to call more than
// once and on a zero-value Coordinator.
func (c *Coordinator) Close() {
	if c == nil {
		return
	}
	c.lifecycleMu.Lock()
	c.bgClosed = true
	if c.bgCancel != nil {
		c.bgCancel()
	}
	c.lifecycleMu.Unlock()
	c.bgWG.Wait()
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    "api_error",
			"code":    code,
		},
	})
}

type preparedUpdateAgent interface {
	Prepare(context.Context, PrepareRequest) (ApplyResponse, error)
	ApplyPrepared(context.Context, ApplyRequest) (ApplyResponse, error)
}

type cancellableUpdateAgent interface {
	Cancel(context.Context) error
}

type repositoryReleaseChecker interface {
	SetRepository(string)
}

type Job struct {
	JobID                          string              `json:"job_id"`
	AgentJobID                     string              `json:"agent_job_id,omitempty"`
	State                          string              `json:"state"`
	CurrentVersion                 string              `json:"current_version,omitempty"`
	TargetVersion                  string              `json:"target_version,omitempty"`
	Source                         string              `json:"source,omitempty"`
	BackupPath                     string              `json:"backup_path,omitempty"`
	BackupHash                     string              `json:"backup_hash,omitempty"`
	ArtifactDigest                 string              `json:"artifact_digest,omitempty"`
	ServiceInstanceID              string              `json:"service_instance_id,omitempty"`
	PreviousVersion                string              `json:"previous_version,omitempty"`
	PreviousImageID                string              `json:"previous_image_id,omitempty"`
	RollbackImage                  string              `json:"rollback_image,omitempty"`
	TargetImage                    string              `json:"target_image,omitempty"`
	HostBinaryDigest               string              `json:"host_binary_digest,omitempty"`
	PreviousHostBinaryDigest       string              `json:"previous_host_binary_digest,omitempty"`
	DataMountIdentity              string              `json:"data_mount_identity,omitempty"`
	PreviousNetworks               map[string][]string `json:"previous_networks,omitempty"`
	MinimumCompatibleVersion       string              `json:"minimum_compatible_version,omitempty"`
	TargetMinimumCompatibleVersion string              `json:"target_minimum_compatible_version,omitempty"`
	Revision                       uint64              `json:"revision,omitempty"`
	FencingToken                   uint64              `json:"fencing_token,omitempty"`
	RecoveryReason                 string              `json:"recovery_reason,omitempty"`
	LastTransitionAt               string              `json:"last_transition_at,omitempty"`
	Error                          string              `json:"error,omitempty"`
	StartedAt                      string              `json:"started_at,omitempty"`
	FinishedAt                     string              `json:"finished_at,omitempty"`
}

func copyAgentStatusFields(job *Job, status AgentStatus) {
	if job == nil {
		return
	}
	if status.BackupPath != "" {
		job.BackupPath = status.BackupPath
	}
	if status.BackupHash != "" {
		job.BackupHash = status.BackupHash
	}
	if status.ArtifactDigest != "" {
		job.ArtifactDigest = status.ArtifactDigest
	}
	if status.ServiceInstanceID != "" {
		job.ServiceInstanceID = status.ServiceInstanceID
	}
	if status.PreviousVersion != "" {
		job.PreviousVersion = status.PreviousVersion
	}
	if status.PreviousImageID != "" {
		job.PreviousImageID = status.PreviousImageID
	}
	if status.RollbackImage != "" {
		job.RollbackImage = status.RollbackImage
	}
	if status.TargetImage != "" {
		job.TargetImage = status.TargetImage
	}
	if status.HostBinaryDigest != "" {
		job.HostBinaryDigest = status.HostBinaryDigest
	}
	if status.PreviousHostBinaryDigest != "" {
		job.PreviousHostBinaryDigest = status.PreviousHostBinaryDigest
	}
	if status.DataMountIdentity != "" {
		job.DataMountIdentity = status.DataMountIdentity
	}
	if len(status.PreviousNetworks) > 0 {
		job.PreviousNetworks = cloneNetworks(status.PreviousNetworks)
	}
	if status.MinimumCompatibleVersion != "" {
		job.MinimumCompatibleVersion = status.MinimumCompatibleVersion
	}
	if status.TargetMinimumCompatibleVersion != "" {
		job.TargetMinimumCompatibleVersion = status.TargetMinimumCompatibleVersion
	}
	if status.Revision > job.Revision {
		job.Revision = status.Revision
	}
	if status.FencingToken > job.FencingToken {
		job.FencingToken = status.FencingToken
	}
	if status.RecoveryReason != "" {
		job.RecoveryReason = status.RecoveryReason
	}
	if status.LastTransitionAt != "" {
		job.LastTransitionAt = status.LastTransitionAt
	}
}

func cloneNetworks(in map[string][]string) map[string][]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string][]string, len(in))
	for name, aliases := range in {
		out[name] = append([]string(nil), aliases...)
	}
	return out
}

func (c *Coordinator) acceptRevisionLocked(status AgentStatus) bool {
	if status.Revision == 0 {
		// Unversioned legacy host status (and status scripts that predate the
		// revision field) are accepted as observations; the job identity and
		// terminal/active state checks still fence them.
		return true
	}
	if status.Revision < c.lastRevision {
		return false
	}
	c.lastRevision = status.Revision
	return true
}

func (c *Coordinator) acceptRevision(status AgentStatus) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.acceptRevisionLocked(status)
}

type systemUpdateInfo struct {
	Info
	Agent   AgentStatus        `json:"agent"`
	Update  *Job               `json:"update,omitempty"`
	Sources []UpdateSourceInfo `json:"sources"`
}

func (c *Coordinator) agentStatus(ctx context.Context) (AgentStatus, error) {
	if c.Agent == nil {
		err := fmt.Errorf("updater daemon is unavailable")
		return AgentStatus{Available: false, State: "unavailable", Error: err.Error()}, err
	}
	return c.Agent.Status(ctx)
}

// RestoreStatus reconciles the container's readiness with the host updater's
// durable status before the server starts accepting requests. A failed or
// incomplete probe keeps maintenance enabled and retries until a trustworthy
// status becomes available.
func (c *Coordinator) RestoreStatus(ctx context.Context) {
	if c == nil || c.Agent == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.Maintenance.Store(true)
	c.UpdateProbe.Store(false)
	c.Running.Store(true)
	statusCtx, cancel := context.WithTimeout(ctx, updaterStatusRequestTimeout)
	status, err := c.agentStatus(statusCtx)
	cancel()
	if err == nil && c.restoreAgentStatus(status) {
		return
	}
	c.goBackground(c.monitorRestoredStatus)
}

func (c *Coordinator) monitorRestoredStatus() {
	ctx := c.backgroundContext()
	for ctx.Err() == nil {
		statusCtx, cancel := context.WithTimeout(ctx, updaterStatusRequestTimeout)
		status, err := c.agentStatus(statusCtx)
		cancel()
		if err == nil && c.restoreAgentStatus(status) {
			return
		}
		c.Maintenance.Store(true)
		c.UpdateProbe.Store(false)
		c.Running.Store(true)
		if !sleepContext(ctx, updaterStatusPollInterval) {
			return
		}
	}
}

// restoreAgentStatus returns true when the host's status is complete enough to
// adopt. An interrupted apply is deliberately left fail-closed because a host
// updater restart cannot prove that its Docker child stopped.
func (c *Coordinator) restoreAgentStatus(status AgentStatus) bool {
	return c.restoreAgentStatusForJobMode("", status, true)
}

func (c *Coordinator) restoreAgentStatusForJob(expectedJobID string, status AgentStatus) bool {
	return c.restoreAgentStatusForJobMode(expectedJobID, status, false)
}

func transitionCoordinatorJob(job *Job, to, message, finishedAt string) bool {
	if job == nil || to == "" {
		return false
	}
	if job.State != "" && job.State != to && !CanCoordinatorTransition(job.State, to) {
		return false
	}
	job.State = to
	job.Error = message
	if finishedAt != "" {
		job.FinishedAt = finishedAt
	}
	return true
}

func (c *Coordinator) restoreAgentStatusForJobMode(expectedJobID string, status AgentStatus, startup bool) bool {
	if !status.Available || strings.TrimSpace(status.State) == "" {
		return false
	}
	c.mu.Lock()
	if !c.acceptRevisionLocked(status) {
		c.mu.Unlock()
		return false
	}
	if expectedJobID != "" && (c.Job == nil || c.Job.JobID != expectedJobID || terminalAgentState(c.Job.State)) {
		c.mu.Unlock()
		return false
	}
	if c.Job != nil && !agentStatusMatchesJob(c.Job, status) {
		c.mu.Unlock()
		return false
	}
	if c.Job != nil && status.JobID != "" && (c.Job.AgentJobID == "" || c.Job.AgentJobID != status.JobID) {
		c.Job.AgentJobID = status.JobID
	}
	if c.Job != nil && status.State != "idle" {
		if status.State != HostStateUnknown && status.State != HostStateInterrupted {
			if !transitionCoordinatorJob(c.Job, status.State, status.Error, status.FinishedAt) && c.Job.State != status.State {
				c.mu.Unlock()
				return false
			}
		}
		if status.CurrentVersion != "" {
			c.Job.CurrentVersion = status.CurrentVersion
		}
		if status.TargetVersion != "" {
			c.Job.TargetVersion = status.TargetVersion
		}
		if status.Source != "" {
			c.Job.Source = status.Source
		}
		copyAgentStatusFields(c.Job, status)
	}
	c.mu.Unlock()
	c.configureSource(status)
	if updaterStateActive(status.State) {
		if strings.TrimSpace(status.JobID) == "" {
			return false
		}
		c.mu.Lock()
		if c.Job == nil {
			c.Job = jobFromAgentStatus(status)
		}
		local := *c.Job
		c.mu.Unlock()
		if local.AgentJobID != status.JobID {
			return false
		}
		c.Running.Store(true)
		if status.State == "ready_to_apply" {
			c.Maintenance.Store(false)
			c.UpdateProbe.Store(false)
			return true
		}
		// The new container starts while the host updater is still recreating or
		// actively checking it. Keep business traffic blocked, but allow the
		// updater's readiness probe to observe a healthy, version-matched
		// process so the host can either commit the update or roll it back.
		if startup && updaterHealthCheckState(status.State) {
			c.Maintenance.Store(true)
			c.UpdateProbe.Store(true)
			c.goBackground(func() { c.monitorStartupHealthCheck(local.JobID, status.JobID) })
			return true
		}
		if updaterApplyActive(status) {
			c.Maintenance.Store(true)
			c.UpdateProbe.Store(false)
			c.goBackground(func() { c.monitor(local.JobID, status.JobID) })
		} else {
			// Preparation is part of the maintenance window: business traffic
			// stays blocked until the image is explicitly ready_to_apply.
			c.Maintenance.Store(true)
			c.UpdateProbe.Store(false)
			c.goBackground(func() { c.monitorPrepared(local.JobID, status.JobID) })
		}
		return true
	}
	if isUpdaterRestartInterruption(status) {
		c.mu.Lock()
		if c.Job == nil {
			c.Job = jobFromAgentStatus(status)
		} else {
			copyAgentStatusFields(c.Job, status)
			_ = transitionCoordinatorJob(c.Job, status.State, status.Error, status.FinishedAt)
		}
		c.mu.Unlock()
		c.Maintenance.Store(true)
		c.UpdateProbe.Store(false)
		c.Running.Store(true)
		return false
	}
	if status.State == "idle" || terminalAgentState(status.State) {
		c.mu.Lock()
		if c.Job == nil && strings.TrimSpace(status.JobID) != "" {
			c.Job = jobFromAgentStatus(status)
		} else if c.Job != nil && status.State == "idle" {
			c.Job.State = "failed"
			c.Job.Error = "Updater reports no active job"
			c.Job.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		} else if c.Job != nil {
			copyAgentStatusFields(c.Job, status)
			if !transitionCoordinatorJob(c.Job, status.State, status.Error, status.FinishedAt) && c.Job.State != status.State {
				c.mu.Unlock()
				return false
			}
		}
		c.mu.Unlock()
		c.Maintenance.Store(false)
		c.UpdateProbe.Store(false)
		c.Running.Store(false)
		return true
	}
	return false
}

func agentStatusMatchesJob(job *Job, status AgentStatus) bool {
	if job == nil {
		return true
	}
	if job.FencingToken != 0 && status.FencingToken != 0 && job.FencingToken != status.FencingToken {
		return false
	}
	if status.Revision != 0 && job.Revision != 0 && status.Revision < job.Revision {
		return false
	}
	if job.AgentJobID != "" && job.AgentJobID == status.JobID {
		return true
	}
	if status.State == "idle" && status.JobID == "" {
		return true
	}
	if job.BackupPath == "" || status.BackupPath == "" || job.BackupPath != status.BackupPath {
		return false
	}
	if job.CurrentVersion == "" || job.CurrentVersion != status.CurrentVersion || job.TargetVersion == "" || job.TargetVersion != status.TargetVersion {
		return false
	}
	return job.Source == "" || status.Source == "" || job.Source == status.Source
}

func jobFromAgentStatus(status AgentStatus) *Job {
	job := &Job{
		JobID:          "agent-" + status.JobID,
		AgentJobID:     status.JobID,
		State:          status.State,
		CurrentVersion: status.CurrentVersion,
		TargetVersion:  status.TargetVersion,
		Source:         status.Source,
		BackupPath:     status.BackupPath,
		Error:          status.Error,
		StartedAt:      status.StartedAt,
		FinishedAt:     status.FinishedAt,
	}
	copyAgentStatusFields(job, status)
	return job
}

func (c *Coordinator) observeAgentStatus(status AgentStatus) {
	if c == nil || !status.Available || strings.TrimSpace(status.JobID) == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Job == nil || c.Job.AgentJobID == "" || c.Job.AgentJobID != status.JobID || terminalAgentState(c.Job.State) {
		return
	}
	if status.Revision != 0 && c.Job.Revision != 0 && status.Revision < c.Job.Revision {
		return
	}
	if !c.acceptRevisionLocked(status) {
		return
	}
	copyAgentStatusFields(c.Job, status)
	if isUpdaterRestartInterruption(status) {
		c.Maintenance.Store(true)
		c.UpdateProbe.Store(false)
		c.Running.Store(true)
		return
	}
	if terminalAgentState(status.State) {
		if !transitionCoordinatorJob(c.Job, status.State, status.Error, status.FinishedAt) {
			c.Maintenance.Store(true)
			c.UpdateProbe.Store(false)
			c.Running.Store(true)
			return
		}
		c.Maintenance.Store(false)
		c.UpdateProbe.Store(false)
		c.Running.Store(false)
		return
	}
	if status.State == "ready_to_apply" {
		if !transitionCoordinatorJob(c.Job, status.State, status.Error, status.FinishedAt) {
			return
		}
		c.Maintenance.Store(false)
		c.UpdateProbe.Store(false)
		c.Running.Store(true)
		return
	}
	if updaterApplyActive(status) {
		c.Running.Store(true)
		// Business traffic stays blocked through every active apply phase. The
		// dedicated UpdateProbe gate is the only thing that lets /ready succeed
		// while the host updater checks a newly recreated container.
		c.Maintenance.Store(true)
		if !updaterHealthCheckState(status.State) || !c.UpdateProbe.Load() {
			c.UpdateProbe.Store(false)
		}
	}
}

func (c *Coordinator) monitorJobCurrent(jobID, agentJobID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Job != nil && c.Job.JobID == jobID && c.Job.AgentJobID == agentJobID && !terminalAgentState(c.Job.State)
}

func (c *Coordinator) localJobCurrent(jobID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Job != nil && c.Job.JobID == jobID && !terminalAgentState(c.Job.State)
}

func (c *Coordinator) setLocalJobMaintenance(jobID string, maintenance bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Job == nil || c.Job.JobID != jobID || terminalAgentState(c.Job.State) {
		return false
	}
	c.Maintenance.Store(maintenance)
	c.UpdateProbe.Store(false)
	c.Running.Store(true)
	return true
}

func (c *Coordinator) setMonitoredMaintenance(jobID, agentJobID string, maintenance bool) bool {
	return c.setMonitoredReadiness(jobID, agentJobID, maintenance, false)
}

func (c *Coordinator) setMonitoredReadiness(jobID, agentJobID string, maintenance, updateProbe bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Job == nil || c.Job.JobID != jobID || c.Job.AgentJobID != agentJobID || terminalAgentState(c.Job.State) {
		return false
	}
	c.Maintenance.Store(maintenance)
	c.UpdateProbe.Store(updateProbe)
	c.Running.Store(true)
	return true
}

func (c *Coordinator) mutateMonitoredJob(jobID, agentJobID string, mutate func(*Job)) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Job == nil || c.Job.JobID != jobID || c.Job.AgentJobID != agentJobID || terminalAgentState(c.Job.State) {
		return false
	}
	mutate(c.Job)
	return true
}

func (c *Coordinator) finishMonitoredJob(jobID, agentJobID, state, message string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Job == nil || c.Job.JobID != jobID || c.Job.AgentJobID != agentJobID || terminalAgentState(c.Job.State) {
		return false
	}
	c.Job.State = state
	c.Job.Error = message
	c.Job.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	c.Maintenance.Store(false)
	c.UpdateProbe.Store(false)
	c.Running.Store(false)
	return true
}

func isUpdaterRestartInterruption(status AgentStatus) bool {
	return status.State == "interrupted" ||
		(status.State == "failed" && strings.Contains(status.Error, updaterRestartedDuringOperation))
}

func terminalAgentState(state string) bool {
	switch state {
	case "succeeded", "failed", "rolled_back":
		return true
	default:
		return false
	}
}

func (c *Coordinator) configureSource(status AgentStatus) string {
	source, err := NormalizeUpdateSource(status.Source)
	if err != nil {
		source = UpdateSourceUpstream
	}
	info, _ := UpdateSourceInfoFor(source)
	repository := strings.TrimSpace(status.GitHubRepository)
	if repository == "" {
		repository = info.GitHubRepository
	}
	if checker, ok := c.Checker.(repositoryReleaseChecker); ok {
		checker.SetRepository(repository)
	}
	return source
}

func applySourceInfo(info *Info, status AgentStatus, source string) {
	info.Source = source
	info.GitHubRepository = strings.TrimSpace(status.GitHubRepository)
	info.ImageRepository = strings.TrimSpace(status.ImageRepository)
	if info.GitHubRepository == "" || info.ImageRepository == "" {
		sourceInfo, _ := UpdateSourceInfoFor(source)
		if info.GitHubRepository == "" {
			info.GitHubRepository = sourceInfo.GitHubRepository
		}
		if info.ImageRepository == "" {
			info.ImageRepository = sourceInfo.ImageRepository
		}
	}
	info.SourceConfigurable = status.SourceConfigurable || status.ProtocolVersion >= 3
}

func (c *Coordinator) Handle(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		c.HandleInfo(w, r)
	case http.MethodPost:
		c.HandleApplyNow(w, r)
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET or POST only")
	}
}

func (c *Coordinator) HandlePrepare(w http.ResponseWriter, r *http.Request) {
	if r == nil || r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	if !c.Running.CompareAndSwap(false, true) {
		writeErr(w, http.StatusConflict, "update_in_progress", "An update is already in progress")
		return
	}
	jobID, err := newSystemUpdateJobID()
	if err != nil {
		c.Running.Store(false)
		writeErr(w, http.StatusInternalServerError, "update_job_failed", err.Error())
		return
	}
	c.mu.Lock()
	c.Job = &Job{JobID: jobID, State: "preparing", StartedAt: time.Now().UTC().Format(time.RFC3339)}
	c.mu.Unlock()
	c.Maintenance.Store(true)
	c.UpdateProbe.Store(false)
	c.goBackground(func() { c.prepareImage(jobID) })
	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID})
}

func (c *Coordinator) HandleRollback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	var body struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", "version is required")
		return
	}
	target := strings.TrimSpace(body.Version)
	if target == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "version is required")
		return
	}
	if !c.Running.CompareAndSwap(false, true) {
		writeErr(w, http.StatusConflict, "update_in_progress", "An update is already in progress")
		return
	}
	jobID, err := newSystemUpdateJobID()
	if err != nil {
		c.Running.Store(false)
		writeErr(w, http.StatusInternalServerError, "update_job_failed", err.Error())
		return
	}
	c.mu.Lock()
	c.Job = &Job{JobID: jobID, State: "preparing", TargetVersion: target, StartedAt: time.Now().UTC().Format(time.RFC3339)}
	c.mu.Unlock()
	c.Maintenance.Store(true)
	c.UpdateProbe.Store(false)
	c.goBackground(func() { c.rollback(jobID, target) })
	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "target_version": target})
}

// HandleRecover forwards an authenticated operator recovery action to the host
// updater. The host status file remains authoritative; this method never
// invents a recovered state locally.
func (c *Coordinator) HandleRecover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	var body struct {
		Action  string `json:"action"`
		Confirm bool   `json:"confirm,omitempty"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	body.Action = strings.TrimSpace(body.Action)
	switch body.Action {
	case RecoveryActionRetryRollback, RecoveryActionMarkFailed:
	default:
		writeErr(w, http.StatusBadRequest, "invalid_recovery_action", "action must be retry_rollback or mark_failed")
		return
	}
	statusCtx, cancel := context.WithTimeout(r.Context(), updaterStatusRequestTimeout)
	status, statusErr := c.agentStatus(statusCtx)
	cancel()
	if statusErr != nil || !status.Available {
		message := "Updater daemon is unavailable"
		if statusErr != nil {
			message = statusErr.Error()
		}
		writeErr(w, http.StatusBadGateway, "updater_unavailable", message)
		return
	}
	if !IsHostRecoverableState(status.State) {
		writeErr(w, http.StatusConflict, "update_not_recoverable", "updater is not in a recoverable state")
		return
	}
	agent, ok := c.Agent.(RecoveryAgent)
	if !ok {
		writeErr(w, http.StatusConflict, "update_recovery_unsupported", "installed host updater does not support operator recovery")
		return
	}
	recoverCtx, recoverCancel := context.WithTimeout(r.Context(), 10*time.Second)
	updated, err := agent.Recover(recoverCtx, RecoveryRequest{Action: body.Action, Confirm: body.Confirm})
	recoverCancel()
	if err != nil {
		writeErr(w, http.StatusBadGateway, "update_recovery_failed", err.Error())
		return
	}
	c.observeAgentStatus(updated)
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "agent": updated})
}

func (c *Coordinator) HandleSource(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut && r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "PUT only")
		return
	}
	var body struct {
		Source string `json:"source"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	source, err := NormalizeUpdateSource(body.Source)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_source", err.Error())
		return
	}
	statusCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	status, statusErr := c.agentStatus(statusCtx)
	cancel()
	if statusErr != nil || !status.Available {
		message := "Updater daemon is unavailable"
		if statusErr != nil {
			message = statusErr.Error()
		}
		writeErr(w, http.StatusBadGateway, "updater_unavailable", message)
		return
	}
	if c.Running.Load() || updaterStateActive(status.State) || status.State == "ready_to_apply" {
		writeErr(w, http.StatusConflict, "update_in_progress", "The update source cannot change while an update is prepared or running")
		return
	}
	updater, ok := c.Agent.(SourceUpdater)
	if !ok || (status.ProtocolVersion != 0 && status.ProtocolVersion < 3) {
		writeErr(w, http.StatusConflict, "updater_source_unsupported", "The installed host updater does not support source selection")
		return
	}
	updateCtx, updateCancel := context.WithTimeout(r.Context(), 8*time.Second)
	updated, err := updater.SetSource(updateCtx, source)
	updateCancel()
	if err != nil {
		writeErr(w, http.StatusBadGateway, "update_source_failed", err.Error())
		return
	}
	updated.Source = source
	c.configureSource(updated)
	info, _ := UpdateSourceInfoFor(source)
	writeJSON(w, http.StatusOK, map[string]any{
		"source": source, "github_repository": info.GitHubRepository,
		"image_repository": info.ImageRepository, "sources": SupportedUpdateSources(),
	})
}

func (c *Coordinator) HandleCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	statusCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	status, statusErr := c.agentStatus(statusCtx)
	cancel()
	if statusErr != nil || !status.Available {
		message := "Updater daemon is unavailable"
		if statusErr != nil {
			message = statusErr.Error()
		}
		writeErr(w, http.StatusBadGateway, "updater_unavailable", message)
		return
	}
	job := c.Snapshot()
	if applyingPreparedUpdate(job) || updaterApplyActive(status) {
		writeErr(w, http.StatusConflict, "update_in_progress", "An update is already in progress")
		return
	}
	if !cancellablePreparedUpdate(job, status) {
		writeErr(w, http.StatusConflict, "update_not_cancellable", "No staged update is waiting to be cancelled")
		return
	}
	if hostCancellable(status) {
		agent, ok := c.Agent.(cancellableUpdateAgent)
		if !ok {
			writeErr(w, http.StatusConflict, "update_not_cancellable", "Host updater does not support cancelling staged updates")
			return
		}
		cancelCtx, cancelReq := context.WithTimeout(r.Context(), 8*time.Second)
		err := agent.Cancel(cancelCtx)
		cancelReq()
		if err != nil {
			writeErr(w, http.StatusBadGateway, "update_cancel_failed", err.Error())
			return
		}
	}
	if job != nil {
		c.Finish(job.JobID, "failed", "Update cancelled", true)
	}
	c.Running.Store(false)
	c.Maintenance.Store(false)
	c.UpdateProbe.Store(false)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (c *Coordinator) HandleApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	statusCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	status, _ := c.agentStatus(statusCtx)
	cancel()
	job := c.adoptPrepared(status)
	if job == nil || job.State != "ready_to_apply" {
		writeErr(w, http.StatusConflict, "update_not_ready", "The target image is not ready to apply")
		return
	}
	jobID := job.JobID
	if !c.Running.Load() {
		writeErr(w, http.StatusConflict, "update_not_ready", "The update preparation has expired")
		return
	}
	c.Maintenance.Store(true)
	c.UpdateProbe.Store(false)
	c.Mutate(jobID, func(job *Job) { job.State = "backing_up" })
	c.goBackground(func() { c.applyPrepared(jobID) })
	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID})
}

func (c *Coordinator) HandleInfo(w http.ResponseWriter, r *http.Request) {
	statusCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	status, statusErr := c.agentStatus(statusCtx)
	cancel()
	if statusErr != nil {
		status = AgentStatus{Available: false, State: "unavailable", Error: statusErr.Error()}
	} else {
		c.observeAgentStatus(status)
	}
	source := c.configureSource(status)
	info, err := c.Checker.Check(r.Context(), r.URL.Query().Get("force") == "1")
	if err != nil {
		writeErr(w, http.StatusBadGateway, "update_check_failed", err.Error())
		return
	}
	applySourceInfo(&info, status, source)
	job := c.adoptPrepared(status)
	if job == nil && status.State == "succeeded" && strings.TrimSpace(status.JobID) != "" {
		job = &Job{JobID: "agent-" + status.JobID, AgentJobID: status.JobID, State: "succeeded", CurrentVersion: status.CurrentVersion, TargetVersion: status.TargetVersion, Source: status.Source, StartedAt: status.StartedAt, FinishedAt: status.FinishedAt}
	}
	writeJSON(w, http.StatusOK, systemUpdateInfo{Info: info, Agent: status, Update: job, Sources: SupportedUpdateSources()})
}

func (c *Coordinator) HandleApplyNow(w http.ResponseWriter, _ *http.Request) {
	if !c.Running.CompareAndSwap(false, true) {
		writeErr(w, http.StatusConflict, "update_in_progress", "An update is already in progress")
		return
	}
	jobID, err := newSystemUpdateJobID()
	if err != nil {
		c.Running.Store(false)
		writeErr(w, http.StatusInternalServerError, "update_job_failed", err.Error())
		return
	}

	c.mu.Lock()
	c.Job = &Job{JobID: jobID, State: "preparing", StartedAt: time.Now().UTC().Format(time.RFC3339)}
	c.mu.Unlock()
	c.Maintenance.Store(true)
	c.UpdateProbe.Store(false)
	c.goBackground(func() { c.prepareOneShot(jobID) })

	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID})
}

func (c *Coordinator) prepareImage(jobID string) {
	ctx := c.backgroundContext()
	setUpdateState := func(state string) {
		c.Mutate(jobID, func(job *Job) { job.State = state })
	}
	fail := func(message string) {
		c.Mutate(jobID, func(job *Job) {
			job.State = "failed"
			job.Error = message
			job.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		})
		c.Maintenance.Store(false)
		c.UpdateProbe.Store(false)
		c.Running.Store(false)
	}

	setUpdateState("checking")
	if c.Agent == nil {
		_, err := c.Checker.Check(ctx, true)
		if err != nil {
			fail(err.Error())
		} else {
			fail("Updater daemon is unavailable")
		}
		return
	}
	statusCtx, statusCancel := context.WithTimeout(ctx, 3*time.Second)
	status, err := c.agentStatus(statusCtx)
	statusCancel()
	if err != nil || !status.Available {
		message := "Updater daemon is unavailable"
		if err != nil {
			message = err.Error()
		}
		fail(message)
		return
	}
	source := c.configureSource(status)
	if updaterStateActive(status.State) || status.State == "ready_to_apply" {
		fail("Updater daemon is busy")
		return
	}
	info, err := c.Checker.Check(ctx, true)
	if err != nil {
		fail(err.Error())
		return
	}
	if !info.Managed {
		fail("Development builds cannot update from the console")
		return
	}
	if !info.HasUpdate || strings.TrimSpace(info.NextVersion) == "" {
		fail("No next release is available")
		return
	}
	if info.SameVersion && !status.SameVersionRefresh {
		fail("The host updater is too old to refresh a fixed-version release; update the host updater first")
		return
	}
	c.Mutate(jobID, func(job *Job) {
		job.CurrentVersion = info.CurrentVersion
		job.TargetVersion = info.NextVersion
		job.Source = source
		job.TargetMinimumCompatibleVersion = info.MinCompatibleVersion
	})
	if !status.StagedUpdate {
		c.Maintenance.Store(true)
		c.UpdateProbe.Store(false)
		c.submitOneShot(jobID, info.CurrentVersion, info.NextVersion, source, false)
		return
	}
	agent, ok := c.Agent.(preparedUpdateAgent)
	if !ok {
		c.Maintenance.Store(true)
		c.UpdateProbe.Store(false)
		c.submitOneShot(jobID, info.CurrentVersion, info.NextVersion, source, false)
		return
	}

	setUpdateState("submitting")
	request := PrepareRequest{CurrentVersion: info.CurrentVersion, TargetVersion: info.NextVersion, Source: source}
	if status.JobSafetyVersion >= AgentJobSafetyVersion {
		request.TargetMinimumCompatibleVersion = info.MinCompatibleVersion
	}
	prepareCtx, prepareCancel := context.WithTimeout(ctx, 8*time.Second)
	response, err := agent.Prepare(prepareCtx, request)
	prepareCancel()
	if err != nil {
		fail(err.Error())
		return
	}
	c.Mutate(jobID, func(job *Job) {
		job.State = "preparing_image"
		job.AgentJobID = response.JobID
	})
	c.goBackground(func() { c.monitorPrepared(jobID, response.JobID) })
}

func (c *Coordinator) prepareOneShot(jobID string) {
	ctx := c.backgroundContext()
	setUpdateState := func(state string) {
		c.Mutate(jobID, func(job *Job) { job.State = state })
	}
	fail := func(message string) {
		c.Mutate(jobID, func(job *Job) {
			job.State = "failed"
			job.Error = message
			job.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		})
		c.Maintenance.Store(false)
		c.UpdateProbe.Store(false)
		c.Running.Store(false)
	}

	setUpdateState("checking")
	if c.Agent == nil {
		_, err := c.Checker.Check(ctx, true)
		if err != nil {
			fail(err.Error())
		} else {
			fail("Updater daemon is unavailable")
		}
		return
	}
	statusCtx, statusCancel := context.WithTimeout(ctx, 3*time.Second)
	status, err := c.agentStatus(statusCtx)
	statusCancel()
	if err != nil || !status.Available {
		message := "Updater daemon is unavailable"
		if err != nil {
			message = err.Error()
		}
		fail(message)
		return
	}
	source := c.configureSource(status)
	if updaterStateActive(status.State) || status.State == "ready_to_apply" {
		fail("Updater daemon is busy")
		return
	}
	info, err := c.Checker.Check(ctx, true)
	if err != nil {
		fail(err.Error())
		return
	}
	if !info.Managed {
		fail("Development builds cannot update from the console")
		return
	}
	if !info.HasUpdate || strings.TrimSpace(info.NextVersion) == "" {
		fail("No next release is available")
		return
	}
	if info.SameVersion && !status.SameVersionRefresh {
		fail("The host updater is too old to refresh a fixed-version release; update the host updater first")
		return
	}
	c.Mutate(jobID, func(job *Job) {
		job.CurrentVersion = info.CurrentVersion
		job.TargetVersion = info.NextVersion
		job.Source = source
		job.TargetMinimumCompatibleVersion = info.MinCompatibleVersion
	})

	c.submitOneShot(jobID, info.CurrentVersion, info.NextVersion, source, false)
}

func (c *Coordinator) rollback(jobID, targetVersion string) {
	ctx := c.backgroundContext()
	fail := func(message string) {
		c.Finish(jobID, "failed", message, true)
		c.Maintenance.Store(false)
		c.UpdateProbe.Store(false)
		c.Running.Store(false)
	}
	c.Mutate(jobID, func(job *Job) { job.State = "checking" })
	if c.Agent == nil {
		_, err := c.Checker.Check(ctx, true)
		if err != nil {
			fail(err.Error())
		} else {
			fail("Updater daemon is unavailable")
		}
		return
	}
	statusCtx, statusCancel := context.WithTimeout(ctx, 3*time.Second)
	status, err := c.agentStatus(statusCtx)
	statusCancel()
	if err != nil || !status.Available {
		message := "Updater daemon is unavailable"
		if err != nil {
			message = err.Error()
		}
		fail(message)
		return
	}
	source := c.configureSource(status)
	if updaterStateActive(status.State) || status.State == "ready_to_apply" {
		fail("Updater daemon is busy")
		return
	}
	info, err := c.Checker.Check(ctx, true)
	if err != nil {
		fail(err.Error())
		return
	}
	if !info.Managed {
		fail("Development builds cannot update from the console")
		return
	}
	if !status.AllowDowngrade {
		fail("The host updater is too old to roll back safely; update the host updater first")
		return
	}
	allowed := false
	for _, release := range info.RollbackVersions {
		if release.TagName == targetVersion {
			allowed = true
			break
		}
	}
	if !allowed {
		fail("version is not in the allowed rollback list")
		return
	}
	if err := validateRollbackCompatibility(targetVersion, status, info); err != nil {
		fail(err.Error())
		return
	}
	c.Mutate(jobID, func(job *Job) {
		job.CurrentVersion = info.CurrentVersion
		job.TargetVersion = targetVersion
		job.Source = source
	})
	c.submitOneShot(jobID, info.CurrentVersion, targetVersion, source, true)
}

func validateRollbackCompatibility(target string, status AgentStatus, info Info) error {
	targetVersion, err := ParseVersion(target)
	if err != nil {
		return fmt.Errorf("invalid rollback target version")
	}
	if err := validateRollbackEvidence(target, status.MinimumCompatibleVersion, status.BackupPath); err != nil {
		return err
	}
	for _, release := range info.RollbackVersions {
		if release.TagName != target {
			continue
		}
		minimum, markerErr := ReleaseMinimumCompatibleVersion(release)
		if markerErr != nil {
			return markerErr
		}
		if minimum == "" {
			return nil
		}
		parsed, parseErr := ParseVersion(minimum)
		if parseErr != nil || targetVersion.Compare(parsed) < 0 {
			return fmt.Errorf("rollback target %s does not satisfy its own compatibility floor %s", target, minimum)
		}
		return nil
	}
	return nil
}

func (c *Coordinator) createVerifiedBackup(ctx context.Context) (string, string, error) {
	if c.Backup == nil {
		return "", "", fmt.Errorf("backup unavailable")
	}
	keep, err := BackupRetentionFromEnv()
	if err != nil {
		return "", "", err
	}
	backup, err := c.Backup(ctx, filepath.Join(c.DataDir, "backups"), keep)
	if err != nil {
		return "", "", err
	}
	backupPath := strings.TrimSpace(backup.Path)
	if backupPath == "" && strings.TrimSpace(backup.Name) != "" {
		backupPath = filepath.Join(c.DataDir, "backups", backup.Name)
	}
	if backupPath == "" {
		return "", "", fmt.Errorf("backup returned no path")
	}
	verification, err := VerifySQLiteBackup(ctx, backupPath)
	if err != nil {
		return "", "", fmt.Errorf("verify pre-update sqlite backup: %w", err)
	}
	name := strings.TrimSpace(backup.Name)
	if name == "" {
		name = filepath.Base(backupPath)
	}
	return filepath.Join("/data/backups", name), verification.SHA256, nil
}

func (c *Coordinator) submitOneShot(jobID, currentVersion, targetVersion, source string, allowDowngrade bool) {
	ctx := c.backgroundContext()
	fail := func(message string) {
		c.Finish(jobID, "failed", message, true)
		c.Maintenance.Store(false)
		c.UpdateProbe.Store(false)
		c.Running.Store(false)
	}
	c.Mutate(jobID, func(job *Job) { job.State = "backing_up" })
	backupPath, backupHash, err := c.createVerifiedBackup(ctx)
	if err != nil {
		fail(err.Error())
		return
	}
	var minimumCompatible string
	c.mu.Lock()
	if c.Job != nil && c.Job.JobID == jobID {
		minimumCompatible = c.Job.TargetMinimumCompatibleVersion
	}
	c.mu.Unlock()
	c.Mutate(jobID, func(job *Job) {
		job.BackupPath = backupPath
		job.BackupHash = backupHash
		job.State = "submitting"
	})
	status, _ := c.agentStatus(ctx)
	hardened := status.JobSafetyVersion >= AgentJobSafetyVersion
	request := ApplyRequest{
		CurrentVersion: currentVersion,
		TargetVersion:  targetVersion,
		BackupPath:     backupPath,
		Source:         source,
		AllowDowngrade: allowDowngrade,
	}
	if hardened {
		request.BackupHash = backupHash
		request.MinimumCompatibleVersion = minimumCompatible
	}
	applyCtx, applyCancel := context.WithTimeout(ctx, 8*time.Second)
	if c.Agent == nil {
		applyCancel()
		c.Mutate(jobID, func(job *Job) {
			job.State = "failed"
			job.Error = "managed updater is disabled"
		})
		c.Finish(jobID, "failed", "managed updater is disabled", true)
		return
	}
	response, err := c.Agent.Apply(applyCtx, request)
	applyCancel()
	if err != nil {
		c.Mutate(jobID, func(job *Job) {
			job.State = "applying_unknown"
			job.Error = err.Error()
		})
		c.setLocalJobMaintenance(jobID, true)
		c.goBackground(func() { c.monitorAmbiguousApply(jobID) })
		return
	}
	c.Mutate(jobID, func(job *Job) {
		job.State = "running"
		job.AgentJobID = response.JobID
	})
	c.goBackground(func() { c.monitor(jobID, response.JobID) })
}

func (c *Coordinator) applyPrepared(jobID string) {
	job := c.Snapshot()
	if job == nil || job.JobID != jobID {
		c.Finish(jobID, "failed", "Update preparation was lost", true)
		c.Maintenance.Store(false)
		c.UpdateProbe.Store(false)
		c.Running.Store(false)
		return
	}
	agent, ok := c.Agent.(preparedUpdateAgent)
	if !ok {
		c.Finish(jobID, "failed", "Host updater does not support staged updates", true)
		c.Maintenance.Store(false)
		c.UpdateProbe.Store(false)
		c.Running.Store(false)
		return
	}
	ctx := c.backgroundContext()
	backupPath, backupHash, err := c.createVerifiedBackup(ctx)
	if err != nil {
		c.Finish(jobID, "failed", err.Error(), true)
		c.Maintenance.Store(false)
		c.UpdateProbe.Store(false)
		c.Running.Store(false)
		return
	}
	c.Mutate(jobID, func(job *Job) {
		job.BackupPath = backupPath
		job.BackupHash = backupHash
		job.State = "submitting"
	})
	status, statusErr := c.agentStatus(ctx)
	if statusErr != nil {
		c.Finish(jobID, "failed", statusErr.Error(), true)
		c.Maintenance.Store(false)
		c.UpdateProbe.Store(false)
		c.Running.Store(false)
		return
	}
	request := ApplyRequest{
		CurrentVersion: job.CurrentVersion,
		TargetVersion:  job.TargetVersion,
		BackupPath:     backupPath,
		Source:         job.Source,
	}
	if status.JobSafetyVersion >= AgentJobSafetyVersion {
		request.BackupHash = backupHash
		request.HostBinaryDigest = job.HostBinaryDigest
		request.MinimumCompatibleVersion = job.TargetMinimumCompatibleVersion
	}
	applyCtx, applyCancel := context.WithTimeout(ctx, 8*time.Second)
	response, err := agent.ApplyPrepared(applyCtx, request)
	applyCancel()
	if err != nil {
		c.Mutate(jobID, func(job *Job) {
			job.State = "applying_unknown"
			job.Error = err.Error()
		})
		c.setLocalJobMaintenance(jobID, true)
		c.goBackground(func() { c.monitorAmbiguousApply(jobID) })
		return
	}
	c.Mutate(jobID, func(job *Job) {
		job.State = "running"
		job.AgentJobID = response.JobID
	})
	c.goBackground(func() { c.monitor(jobID, response.JobID) })
}

func (c *Coordinator) monitorPrepared(jobID, agentJobID string) {
	ctx := c.backgroundContext()
	for {
		if !c.monitorJobCurrent(jobID, agentJobID) {
			return
		}
		if ctx.Err() != nil {
			return
		}
		statusCtx, cancel := context.WithTimeout(ctx, updaterStatusRequestTimeout)
		status, err := c.agentStatus(statusCtx)
		cancel()
		if err == nil && status.Available && !c.acceptRevision(status) {
			if !sleepContext(ctx, updaterStatusPollInterval) {
				return
			}
			continue
		}
		if err == nil && status.Available && status.State == "idle" && status.JobID == "" {
			c.finishMonitoredJob(jobID, agentJobID, "failed", "Update cancelled")
			return
		}
		if err == nil && status.Available && status.JobID == agentJobID {
			// Keep the coordinator's local projection in step with the host's
			// durable status. Earlier code only updated it after the switch below
			// for preparation states, so a direct ready_to_apply observation left
			// the local job in preparing_image and the monitor loop could never
			// settle. copyAgentStatusFieldsForMonitor is revision-gated and keeps
			// the local job ID.
			c.mu.Lock()
			if c.Job != nil && c.Job.JobID == jobID && c.Job.AgentJobID == agentJobID && !terminalAgentState(c.Job.State) {
				if status.Revision == 0 || c.Job.Revision == 0 || status.Revision >= c.Job.Revision {
					c.copyAgentStatusFieldsForMonitor(c.Job, status)
				}
			}
			c.mu.Unlock()
			switch status.State {
			case "ready_to_apply":
				// The host job is the single durable fact source. The coordinator
				// projection is derived from the host observation; validate it as an
				// allowed projection edge (or an idempotent ready state) and reject
				// stale revisions, but never invent readiness from an unknown state.
				c.mu.Lock()
				if c.Job == nil || c.Job.JobID != jobID || c.Job.AgentJobID != agentJobID || terminalAgentState(c.Job.State) {
					c.mu.Unlock()
					return
				}
				if status.Revision != 0 && c.Job.Revision != 0 && status.Revision < c.Job.Revision {
					c.mu.Unlock()
					continue
				}
				if c.Job.State != CoordinatorStateReadyToApply && !canHostReadyProjection(c.Job.State) {
					c.mu.Unlock()
					c.setMonitoredMaintenance(jobID, agentJobID, true)
					if !sleepContext(ctx, updaterStatusPollInterval) {
						return
					}
					continue
				}
				c.acceptRevisionLocked(status)
				c.Job.State = CoordinatorStateReadyToApply
				copyAgentStatusFields(c.Job, status)
				c.Job.Error = ""
				c.Maintenance.Store(false)
				c.UpdateProbe.Store(false)
				c.Running.Store(true)
				c.mu.Unlock()
				return
			case "succeeded", "failed", "rolled_back":
				if c.finishMonitoredJobFromStatus(jobID, agentJobID, status) {
					return
				}
			}
			if updaterApplyActive(status) {
				c.mu.Lock()
				if c.Job == nil || c.Job.JobID != jobID || c.Job.AgentJobID != agentJobID || terminalAgentState(c.Job.State) {
					c.mu.Unlock()
					return
				}
				if !c.acceptRevisionLocked(status) {
					c.mu.Unlock()
					continue
				}
				c.Job.State = CoordinatorStateRunning
				c.Job.BackupPath = status.BackupPath
				copyAgentStatusFields(c.Job, status)
				c.Maintenance.Store(true)
				c.UpdateProbe.Store(false)
				c.Running.Store(true)
				c.mu.Unlock()
				c.goBackground(func() { c.monitor(jobID, agentJobID) })
				return
			}
			// Preparation phases keep business traffic blocked until the image
			// is ready_to_apply or the job reaches a terminal state.
			c.mu.Lock()
			if c.Job != nil && c.Job.JobID == jobID && c.Job.AgentJobID == agentJobID && !terminalAgentState(c.Job.State) && c.acceptRevisionLocked(status) {
				c.copyAgentStatusFieldsForMonitor(c.Job, status)
				c.Maintenance.Store(true)
				c.UpdateProbe.Store(false)
				c.Running.Store(true)
			}
			c.mu.Unlock()
		} else {
			// A different job ID or a failed status read cannot prove the
			// container safe; keep maintenance fail-closed.
			c.setMonitoredMaintenance(jobID, agentJobID, true)
		}
		if !sleepContext(ctx, updaterStatusPollInterval) {
			return
		}
	}
}

// canHostReadyProjection reports whether a coordinator-local projection may
// adopt the host's durable ready_to_apply observation. The host state file is
// the source of truth; these are the legal pre-apply local phases.
func canHostReadyProjection(state string) bool {
	switch state {
	case "", CoordinatorStatePreparing, CoordinatorStateChecking, CoordinatorStateSubmitting,
		CoordinatorStatePreparingImage, CoordinatorStateBackingUp, CoordinatorStateRunning,
		CoordinatorStateApplyingUnknown, CoordinatorStateRecovering:
		return true
	default:
		return false
	}
}

// finishMonitoredJobFromStatus applies the host terminal state and revision in
// one critical section. Stale revisions never settle a job.
func (c *Coordinator) finishMonitoredJobFromStatus(jobID, agentJobID string, status AgentStatus) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Job == nil || c.Job.JobID != jobID || c.Job.AgentJobID != agentJobID || terminalAgentState(c.Job.State) {
		return false
	}
	if !c.acceptRevisionLocked(status) {
		return false
	}
	if !transitionCoordinatorJob(c.Job, status.State, status.Error, status.FinishedAt) {
		return false
	}
	copyAgentStatusFields(c.Job, status)
	c.Maintenance.Store(false)
	c.UpdateProbe.Store(false)
	c.Running.Store(false)
	return true
}

// copyAgentStatusFieldsForMonitor copies host-owned fields while preserving
// local job identity and only advancing monotonic revision tokens.
func (c *Coordinator) copyAgentStatusFieldsForMonitor(job *Job, status AgentStatus) {
	if job == nil {
		return
	}
	if status.Revision >= job.Revision {
		job.Revision = status.Revision
	}
	if status.FencingToken >= job.FencingToken {
		job.FencingToken = status.FencingToken
	}
	if status.State != "" {
		job.State = status.State
	}
	if status.Error != "" || terminalAgentState(status.State) || status.State == "ready_to_apply" {
		job.Error = status.Error
	}
}
func (c *Coordinator) adoptPrepared(status AgentStatus) *Job {
	if status.State != "ready_to_apply" || strings.TrimSpace(status.JobID) == "" {
		return c.Snapshot()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Job != nil {
		if c.Job.AgentJobID == "" || c.Job.AgentJobID != status.JobID || terminalAgentState(c.Job.State) {
			copy := *c.Job
			return &copy
		}
		if applyingPreparedUpdate(c.Job) {
			copy := *c.Job
			return &copy
		}
		if c.Job.State != "" && c.Job.State != CoordinatorStateReadyToApply && !CanCoordinatorTransition(c.Job.State, CoordinatorStateReadyToApply) {
			copy := *c.Job
			return &copy
		}
		c.Job.State = CoordinatorStateReadyToApply
		c.Job.AgentJobID = status.JobID
		if c.Job.CurrentVersion == "" {
			c.Job.CurrentVersion = status.CurrentVersion
		}
		if c.Job.TargetVersion == "" {
			c.Job.TargetVersion = status.TargetVersion
		}
		if c.Job.Source == "" {
			c.Job.Source = status.Source
		}
		copyAgentStatusFields(c.Job, status)
		c.Job.Error = ""
		c.Running.Store(true)
		copy := *c.Job
		return &copy
	}
	job := jobFromAgentStatus(status)
	job.State = "ready_to_apply"
	c.Job = job
	c.Running.Store(true)
	copy := *job
	return &copy
}

func applyingPreparedUpdate(job *Job) bool {
	if job == nil {
		return false
	}
	switch job.State {
	case "backing_up", "running", "applying_unknown":
		return true
	case "submitting":
		return job.BackupPath != ""
	default:
		return false
	}
}

func updaterHealthCheckState(state string) bool {
	switch state {
	case "recreating", "checking", "rolling_back":
		return true
	default:
		return false
	}
}

func updaterApplyActive(status AgentStatus) bool {
	switch status.State {
	case "recreating", "rolling_back", "interrupted":
		return true
	case "queued", "preparing", "pulling", "host_binary", "image_ready", "checking":
		return status.BackupPath != ""
	default:
		return false
	}
}

func cancellablePreparedUpdate(job *Job, status AgentStatus) bool {
	if applyingPreparedUpdate(job) || updaterApplyActive(status) {
		return false
	}
	if status.State == "ready_to_apply" {
		return true
	}
	if job != nil {
		switch job.State {
		case "preparing", "checking", "submitting", "preparing_image":
			return job.BackupPath == ""
		}
	}
	switch status.State {
	case "queued", "pulling", "host_binary", "preparing", "image_ready":
		return status.BackupPath == ""
	default:
		return false
	}
}

func hostCancellable(status AgentStatus) bool {
	if status.State == "ready_to_apply" {
		return true
	}
	switch status.State {
	case "queued", "pulling", "host_binary", "preparing", "image_ready":
		return status.BackupPath == ""
	default:
		return false
	}
}

func (c *Coordinator) ReplaceJob(job *Job) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Job = job
}

func (c *Coordinator) Snapshot() *Job {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Job == nil {
		return nil
	}
	copy := *c.Job
	return &copy
}

func (c *Coordinator) Mutate(jobID string, mutate func(*Job)) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Job == nil || c.Job.JobID != jobID {
		return false
	}
	mutate(c.Job)
	return true
}

// monitorStartupHealthCheck keeps the host updater's readiness probe green
// while business traffic stays in maintenance during a recreate/check/rollback
// probe. It then adopts the terminal result so a later update can start.
func (c *Coordinator) monitorStartupHealthCheck(jobID, agentJobID string) {
	ctx := c.backgroundContext()
	probeReady := true
	for ctx.Err() == nil {
		if !c.monitorJobCurrent(jobID, agentJobID) {
			return
		}
		statusCtx, cancel := context.WithTimeout(ctx, updaterStatusRequestTimeout)
		status, err := c.agentStatus(statusCtx)
		cancel()
		if err != nil || !status.Available {
			// Preserve the last readiness decision across transient control-plane
			// failures so this container cannot fail the health check it is serving.
			if !sleepContext(ctx, updaterStatusPollInterval) {
				return
			}
			continue
		}
		if status.State == "idle" && status.JobID == "" {
			c.finishMonitoredJob(jobID, agentJobID, "failed", "Update cancelled")
			return
		}
		if status.JobID != agentJobID {
			// A different or missing job cannot prove this container safe. Keep
			// traffic blocked and keep monitoring instead of dropping the tracker.
			probeReady = false
			c.setMonitoredReadiness(jobID, agentJobID, true, false)
			if !sleepContext(ctx, updaterStatusPollInterval) {
				return
			}
			continue
		}
		if isUpdaterRestartInterruption(status) {
			probeReady = false
			c.setMonitoredReadiness(jobID, agentJobID, true, false)
			if !sleepContext(ctx, updaterStatusPollInterval) {
				return
			}
			continue
		}
		if !updaterStateActive(status.State) || status.State == "ready_to_apply" {
			if c.restoreAgentStatusForJob(jobID, status) {
				return
			}
			// Incomplete or unsafe states stay fail-closed, and the monitor must
			// remain alive until a trustworthy outcome arrives.
			probeReady = false
			c.setMonitoredReadiness(jobID, agentJobID, true, false)
			if !sleepContext(ctx, updaterStatusPollInterval) {
				return
			}
			continue
		}
		switch {
		case updaterHealthCheckState(status.State) && probeReady:
			c.setMonitoredReadiness(jobID, agentJobID, true, true)
		case updaterApplyActive(status):
			probeReady = false
			c.setMonitoredReadiness(jobID, agentJobID, true, false)
		default:
			// Preparation states do not prove the apply is safe, but they also do
			// not require us to discard a still-valid probe window. Keep traffic
			// blocked and retain the current readiness decision.
			c.setMonitoredReadiness(jobID, agentJobID, true, probeReady)
		}
		if !sleepContext(ctx, updaterStatusPollInterval) {
			return
		}
	}
}

func (c *Coordinator) monitor(jobID, agentJobID string) {
	ctx := c.backgroundContext()
	for {
		if !c.monitorJobCurrent(jobID, agentJobID) {
			return
		}
		if ctx.Err() != nil {
			return
		}
		statusCtx, cancel := context.WithTimeout(ctx, updaterStatusRequestTimeout)
		status, err := c.agentStatus(statusCtx)
		cancel()
		if err == nil && status.Available && !c.acceptRevision(status) {
			if !sleepContext(ctx, updaterStatusPollInterval) {
				return
			}
			continue
		}
		if err == nil && status.Available && status.State == "idle" && status.JobID == "" {
			c.finishMonitoredJob(jobID, agentJobID, "failed", "Update cancelled")
			return
		}
		if err == nil && status.Available && status.JobID == agentJobID {
			if isUpdaterRestartInterruption(status) {
				c.setMonitoredMaintenance(jobID, agentJobID, true)
				if !sleepContext(ctx, updaterStatusPollInterval) {
					return
				}
				continue
			}
			if status.State == "failed" {
				c.finishMonitoredJob(jobID, agentJobID, "failed", status.Error)
				return
			}
			if status.State == "rolled_back" {
				c.finishMonitoredJob(jobID, agentJobID, "rolled_back", status.Error)
				return
			}
			if status.State == "succeeded" {
				c.finishMonitoredJob(jobID, agentJobID, "succeeded", "")
				return
			}
			if status.State == "ready_to_apply" {
				c.mutateMonitoredJob(jobID, agentJobID, func(job *Job) { job.State = "ready_to_apply" })
				c.setMonitoredMaintenance(jobID, agentJobID, false)
				return
			}
			c.setMonitoredMaintenance(jobID, agentJobID, true)
		} else {
			// A failed status read or a different job ID cannot prove that the
			// container is safe to receive traffic.
			c.setMonitoredMaintenance(jobID, agentJobID, true)
		}
		if !sleepContext(ctx, updaterStatusPollInterval) {
			return
		}
	}
}

func (c *Coordinator) monitorAmbiguousApply(jobID string) {
	ctx := c.backgroundContext()
	for ctx.Err() == nil {
		if !c.localJobCurrent(jobID) {
			return
		}
		statusCtx, cancel := context.WithTimeout(ctx, updaterStatusRequestTimeout)
		status, err := c.agentStatus(statusCtx)
		cancel()
		if err == nil && status.Available && !c.acceptRevision(status) {
			if !sleepContext(ctx, updaterStatusPollInterval) {
				return
			}
			continue
		}
		if err == nil && c.restoreAgentStatusForJob(jobID, status) {
			return
		}
		c.setLocalJobMaintenance(jobID, true)
		if !sleepContext(ctx, updaterStatusPollInterval) {
			return
		}
	}
}

func (c *Coordinator) Finish(jobID, state, message string, finished bool) {
	c.Mutate(jobID, func(job *Job) {
		job.State = state
		job.Error = message
		if finished {
			job.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		}
	})
}

func newSystemUpdateJobID() (string, error) {
	value := make([]byte, 8)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("generate update job id: %w", err)
	}
	return "update-" + hex.EncodeToString(value), nil
}

func updaterStateActive(state string) bool {
	switch state {
	case "queued", "preparing", "pulling", "host_binary", "image_ready", "recreating", "checking", "rolling_back", "ready_to_apply", "interrupted":
		return true
	default:
		return false
	}
}

func BlocksDuringUpdate(path string) bool {
	if path == "/api/system/update" || path == "/api/system/update/prepare" || path == "/api/system/update/apply" || path == "/api/system/update/cancel" || path == "/api/system/update/rollback" || path == "/api/system/update/recover" || path == "/health" {
		return false
	}
	return strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/v1/")
}
