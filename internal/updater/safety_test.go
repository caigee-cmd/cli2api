package updater

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	control "github.com/caigee-cmd/cli2api/internal/update"
)

type metadataApplier struct{}

func (metadataApplier) Apply(ctx context.Context, _ string, _ ApplyRequest, progress func(string)) (bool, error) {
	control.ReportJobMetadata(ctx, control.JobMetadata{
		ArtifactDigest:    strings.Repeat("b", 64),
		BackupHash:        strings.Repeat("a", 64),
		ServiceInstanceID: "container-123",
	})
	progress(control.HostStateRecreating)
	progress(control.HostStateChecking)
	return false, nil
}

type recoveryApplier struct {
	fail bool
}

func (recoveryApplier) Apply(context.Context, string, ApplyRequest, func(string)) (bool, error) {
	return false, nil
}

func (a recoveryApplier) Recover(_ context.Context, _ string, request control.RecoveryRequest, progress func(string)) (string, error) {
	if request.BackupPath == "" || request.RollbackImage == "" || request.PreviousVersion == "" {
		return "", errors.New("recovery metadata missing")
	}
	progress(control.HostStateRollingBack)
	progress(control.HostStateChecking)
	if a.fail {
		return "", errors.New("rollback failed again")
	}
	return control.HostStateRolledBack, nil
}

func waitServiceState(t *testing.T, service *Service, want string) control.AgentStatus {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		service.mu.Lock()
		status := service.status
		service.mu.Unlock()
		if status.State == want {
			return status
		}
		time.Sleep(5 * time.Millisecond)
	}
	service.mu.Lock()
	status := service.status
	service.mu.Unlock()
	t.Fatalf("updater state = %q, want %q (status=%+v)", status.State, want, status)
	return control.AgentStatus{}
}

func TestServicePersistsRevisionFencingAndCorruptStatusFailsClosed(t *testing.T) {
	directory := t.TempDir()
	statusFile := filepath.Join(directory, "status.json")
	service := NewService(Config{StatusFile: statusFile}, blockingApplier{})
	request := ApplyRequest{
		CurrentVersion: "v0.8.19", TargetVersion: "v0.8.20",
		BackupPath: "/data/backups/qoder-20260824T010203.000000000Z.db",
		Source:     control.UpdateSourceUpstream,
	}
	response := httptest.NewRecorder()
	service.startApply(response, httptest.NewRequest(http.MethodPost, "/admin/apply", nil), request, false)
	if response.Code != http.StatusAccepted {
		t.Fatalf("start apply = %d body=%s", response.Code, response.Body.String())
	}
	service.mu.Lock()
	first := service.status
	service.mu.Unlock()
	if first.Revision == 0 || first.FencingToken == 0 || first.SchemaVersion != control.AgentStatusSchemaVersion {
		t.Fatalf("persisted job metadata = %+v", first)
	}
	if err := os.WriteFile(statusFile, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	reloaded := NewService(Config{StatusFile: statusFile}, blockingApplier{})
	reloaded.mu.Lock()
	corrupt := reloaded.status
	reloaded.mu.Unlock()
	if corrupt.State != control.HostStateUnknown || corrupt.RecoveryReason != "status_corrupt" {
		t.Fatalf("corrupt status recovery = %+v", corrupt)
	}
	matches, _ := filepath.Glob(statusFile + ".corrupt-*")
	if len(matches) == 0 {
		t.Fatal("corrupt status file was not preserved for diagnosis")
	}
}

func TestServiceOperatorRecoveryRequiresAuthenticationAndConfirmation(t *testing.T) {
	service := NewService(Config{AuthToken: "local-token"}, blockingApplier{})
	service.status.State = control.HostStateUnknown
	service.status.JobID = "job-unknown"

	unauthorized := httptest.NewRecorder()
	service.Handler().ServeHTTP(unauthorized, httptest.NewRequest(http.MethodPost, "/v1/recover", strings.NewReader(`{"action":"mark_failed","confirm":true}`)))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized recovery = %d", unauthorized.Code)
	}

	request := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/recover", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer local-token")
		rec := httptest.NewRecorder()
		service.Handler().ServeHTTP(rec, req)
		return rec
	}
	if rec := request(`{"action":"mark_failed"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("mark_failed without confirm = %d body=%s", rec.Code, rec.Body.String())
	}
	rec := request(`{"action":"mark_failed","confirm":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("mark_failed = %d body=%s", rec.Code, rec.Body.String())
	}
	var status control.AgentStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.State != control.HostStateFailed || status.RecoveryReason != "operator_mark_failed" {
		t.Fatalf("recovered status = %+v", status)
	}
}

func TestServiceRetryRollbackRecoversInterruptedJob(t *testing.T) {
	statusFile := filepath.Join(t.TempDir(), "status.json")
	service := NewService(Config{StatusFile: statusFile}, recoveryApplier{})
	service.applyDelay = 5 * time.Millisecond
	service.status = control.AgentStatus{
		SchemaVersion: control.AgentStatusSchemaVersion, ProtocolVersion: control.AgentProtocolVersion,
		Available: true, StagedUpdate: true, State: control.HostStateInterrupted, JobID: "job-1",
		CurrentVersion: "v0.8.20", TargetVersion: "v0.8.21", PreviousVersion: "v0.8.19",
		BackupPath: "/data/backups/qoder-20260824T010203.000000000Z.db", BackupHash: strings.Repeat("a", 64),
		PreviousImageID: "sha256:old", RollbackImage: "ghcr.io/caigee-cmd/cli2api:rollback-old",
		Source: control.UpdateSourceUpstream, Revision: 7, FencingToken: 3,
	}
	rec := httptest.NewRecorder()
	service.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/recover", strings.NewReader(`{"action":"retry_rollback"}`)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retry_rollback = %d body=%s", rec.Code, rec.Body.String())
	}
	status := waitServiceState(t, service, control.HostStateRolledBack)
	if status.Revision <= 7 || status.FencingToken <= 3 {
		t.Fatalf("recovery did not advance fencing/revision: %+v", status)
	}
	if status.RecoveryReason != "operator_retry_rollback" {
		t.Fatalf("recovery reason = %q", status.RecoveryReason)
	}
}

func TestServiceRetryRollbackFailureStaysInterrupted(t *testing.T) {
	statusFile := filepath.Join(t.TempDir(), "status.json")
	service := NewService(Config{StatusFile: statusFile}, recoveryApplier{fail: true})
	service.status = control.AgentStatus{
		SchemaVersion: control.AgentStatusSchemaVersion, ProtocolVersion: control.AgentProtocolVersion,
		Available: true, StagedUpdate: true, State: control.HostStateInterrupted, JobID: "job-2",
		CurrentVersion: "v0.8.20", TargetVersion: "v0.8.21", PreviousVersion: "v0.8.19",
		BackupPath: "/data/backups/qoder-20260824T010203.000000000Z.db", BackupHash: strings.Repeat("a", 64),
		PreviousImageID: "sha256:old", RollbackImage: "ghcr.io/caigee-cmd/cli2api:rollback-old",
		Source: control.UpdateSourceUpstream,
	}
	rec := httptest.NewRecorder()
	service.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/recover", strings.NewReader(`{"action":"retry_rollback"}`)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("retry_rollback = %d body=%s", rec.Code, rec.Body.String())
	}
	status := waitServiceState(t, service, control.HostStateInterrupted)
	if status.RecoveryReason != "rollback_failed" || !strings.Contains(status.Error, "rollback failed again") {
		t.Fatalf("failed recovery status = %+v", status)
	}
}

func TestServiceRejectsRollbackBelowCredentialFloor(t *testing.T) {
	service := NewService(Config{}, blockingApplier{})
	service.status.MinimumCompatibleVersion = "v0.8.19"
	request := ApplyRequest{
		CurrentVersion: "v0.8.19", TargetVersion: "v0.8.18",
		BackupPath: "/data/backups/qoder-20260824T010203.000000000Z.db",
		Source:     control.UpdateSourceUpstream, AllowDowngrade: true,
	}
	rec := httptest.NewRecorder()
	service.startApply(rec, httptest.NewRequest(http.MethodPost, "/admin/apply", nil), request, false)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "incompatible") {
		t.Fatalf("incompatible rollback = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestServicePersistsExecutorMetadataAndRejectsIllegalTransition(t *testing.T) {
	service := NewService(Config{}, metadataApplier{})
	service.applyDelay = 5 * time.Millisecond
	request := ApplyRequest{
		CurrentVersion: "v0.8.19", TargetVersion: "v0.8.20",
		BackupPath: "/data/backups/qoder-20260824T010203.000000000Z.db",
		Source:     control.UpdateSourceUpstream,
	}
	rec := httptest.NewRecorder()
	service.startApply(rec, httptest.NewRequest(http.MethodPost, "/admin/apply", nil), request, false)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start apply = %d body=%s", rec.Code, rec.Body.String())
	}
	status := waitServiceState(t, service, control.HostStateSucceeded)
	if status.ArtifactDigest != strings.Repeat("b", 64) || status.BackupHash != strings.Repeat("a", 64) || status.ServiceInstanceID != "container-123" {
		t.Fatalf("persisted metadata = %+v", status)
	}

	service.mu.Lock()
	service.status.State = control.HostStateIdle
	service.status.JobID = "illegal"
	service.mu.Unlock()
	if err := service.updateState("illegal", control.HostStateSucceeded, "", true); err == nil {
		t.Fatal("illegal idle -> succeeded transition was accepted")
	}
}

func TestServiceKeepsMinimumCompatibleVersionAfterSuccess(t *testing.T) {
	service := NewService(Config{}, metadataApplier{})
	service.applyDelay = 5 * time.Millisecond
	request := ApplyRequest{
		CurrentVersion: "v0.8.19", TargetVersion: "v0.9.0",
		BackupPath: "/data/backups/qoder-20260824T010203.000000000Z.db",
		Source:     control.UpdateSourceUpstream, MinimumCompatibleVersion: "v0.8.19",
	}
	rec := httptest.NewRecorder()
	service.startApply(rec, httptest.NewRequest(http.MethodPost, "/admin/apply", nil), request, false)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start apply = %d body=%s", rec.Code, rec.Body.String())
	}
	status := waitServiceState(t, service, control.HostStateSucceeded)
	if status.MinimumCompatibleVersion != "v0.8.19" {
		t.Fatalf("compatibility floor = %q", status.MinimumCompatibleVersion)
	}
}

func TestServiceRejectsDigestMismatchInRequest(t *testing.T) {
	request := ApplyRequest{
		CurrentVersion: "v0.8.19", TargetVersion: "v0.8.20",
		BackupPath: "/data/backups/qoder-20260824T010203.000000000Z.db",
		BackupHash: "not-a-sha256",
	}
	if err := validateApplyRequest(request); err == nil {
		t.Fatal("invalid backup hash accepted")
	}
	request.BackupHash = strings.Repeat("a", 64)
	if err := validateApplyRequest(request); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
}

type waitingPreparer struct{}

func (waitingPreparer) Prepare(ctx context.Context, _ string, _ control.PrepareRequest, _ func(string)) error {
	<-ctx.Done()
	return ctx.Err()
}

func (waitingPreparer) Apply(context.Context, string, ApplyRequest, func(string)) (bool, error) {
	return false, nil
}

func TestServiceFencingAndRevisionAdvanceAcrossJobs(t *testing.T) {
	statusFile := filepath.Join(t.TempDir(), "status.json")
	service := NewService(Config{StatusFile: statusFile}, waitingPreparer{})
	prepare := func() {
		rec := httptest.NewRecorder()
		service.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/prepare", strings.NewReader(`{"current_version":"v0.8.19","target_version":"v0.8.20"}`)))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("prepare = %d body=%s", rec.Code, rec.Body.String())
		}
	}
	prepare()
	service.mu.Lock()
	first := service.status
	service.mu.Unlock()
	cancel := httptest.NewRecorder()
	service.Handler().ServeHTTP(cancel, httptest.NewRequest(http.MethodPost, "/v1/cancel", strings.NewReader(`{}`)))
	if cancel.Code != http.StatusOK {
		t.Fatalf("cancel = %d body=%s", cancel.Code, cancel.Body.String())
	}
	prepare()
	service.mu.Lock()
	second := service.status
	service.mu.Unlock()
	if second.FencingToken <= first.FencingToken || second.Revision <= first.Revision {
		t.Fatalf("fencing/revision did not advance: first=%+v second=%+v", first, second)
	}
	data, err := os.ReadFile(statusFile)
	if err != nil {
		t.Fatal(err)
	}
	var persisted control.AgentStatus
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.FencingToken != second.FencingToken || persisted.Revision != second.Revision {
		t.Fatalf("persisted status = %+v, in-memory = %+v", persisted, second)
	}
	service.mu.Lock()
	if service.cancel != nil {
		service.cancel()
	}
	service.mu.Unlock()
	service.Wait()
}
