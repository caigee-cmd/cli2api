package updater

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	control "github.com/caigee-cmd/cli2api/internal/update"
)

type blockingApplier struct{}

func (blockingApplier) Apply(context.Context, string, ApplyRequest, func(string)) (bool, error) {
	return false, nil
}

func TestServiceSerializesUpdateJobs(t *testing.T) {
	service := NewService(Config{}, blockingApplier{})
	body := []byte(`{"current_version":"v0.2.1","target_version":"v0.2.2","backup_path":"/data/backups/qoder-20260824T010203.000000000Z.db"}`)

	first := httptest.NewRecorder()
	service.Handler().ServeHTTP(first, httptest.NewRequest(http.MethodPost, "/v1/update", bytes.NewReader(body)))
	if first.Code != http.StatusAccepted {
		t.Fatalf("first status = %d body=%s", first.Code, first.Body.String())
	}
	second := httptest.NewRecorder()
	service.Handler().ServeHTTP(second, httptest.NewRequest(http.MethodPost, "/v1/update", bytes.NewReader(body)))
	if second.Code != http.StatusConflict {
		t.Fatalf("second status = %d body=%s", second.Code, second.Body.String())
	}
}

func TestServiceRequiresConfiguredBearerToken(t *testing.T) {
	service := NewService(Config{AuthToken: "local-token"}, blockingApplier{})

	unauthorized := httptest.NewRecorder()
	service.Handler().ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/health", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d", unauthorized.Code)
	}

	authorizedRequest := httptest.NewRequest(http.MethodGet, "/health", nil)
	authorizedRequest.Header.Set("Authorization", "Bearer local-token")
	authorized := httptest.NewRecorder()
	service.Handler().ServeHTTP(authorized, authorizedRequest)
	if authorized.Code != http.StatusOK {
		t.Fatalf("authorized status = %d body=%s", authorized.Code, authorized.Body.String())
	}
}

func TestServiceRejectsNonLoopbackTCP(t *testing.T) {
	service := NewService(Config{ListenAddress: "0.0.0.0:3011", AuthToken: "local-token"}, blockingApplier{})
	if _, _, err := service.listen(); err == nil {
		t.Fatal("non-loopback TCP listener unexpectedly accepted")
	}
}

type rollbackFailureApplier struct{}

func (rollbackFailureApplier) Apply(_ context.Context, _ string, _ ApplyRequest, progress func(string)) (bool, error) {
	progress("recreating")
	return false, errors.New("update failed: boom; rollback failed: restore sqlite")
}

type stagedApplier struct {
	prepareCalled chan struct{}
	applyCalled   chan struct{}
}

type countedStagedApplier struct {
	prepareCalls atomic.Int32
	applyCalls   atomic.Int32
}

func (a *countedStagedApplier) Prepare(context.Context, string, control.PrepareRequest, func(string)) error {
	a.prepareCalls.Add(1)
	return nil
}

func (a *countedStagedApplier) Apply(context.Context, string, ApplyRequest, func(string)) (bool, error) {
	a.applyCalls.Add(1)
	return false, nil
}

type progressPersistenceFailureApplier struct{}

func (a *progressPersistenceFailureApplier) Prepare(ctx context.Context, _ string, _ control.PrepareRequest, progress func(string)) error {
	progress("pulling")
	<-ctx.Done()
	return ctx.Err()
}

func (a *progressPersistenceFailureApplier) Apply(ctx context.Context, _ string, _ ApplyRequest, progress func(string)) (bool, error) {
	progress("recreating")
	<-ctx.Done()
	return true, context.Canceled
}

func (a *stagedApplier) Prepare(context.Context, string, control.PrepareRequest, func(string)) error {
	close(a.prepareCalled)
	return nil
}

func (a *stagedApplier) Apply(context.Context, string, ApplyRequest, func(string)) (bool, error) {
	close(a.applyCalled)
	return false, nil
}

func TestServicePreparesImageBeforeApply(t *testing.T) {
	applier := &stagedApplier{prepareCalled: make(chan struct{}), applyCalled: make(chan struct{})}
	service := NewService(Config{}, applier)
	prepareBody := []byte(`{"current_version":"v0.2.1","target_version":"v0.2.2"}`)
	prepare := httptest.NewRecorder()
	service.Handler().ServeHTTP(prepare, httptest.NewRequest(http.MethodPost, "/v1/prepare", bytes.NewReader(prepareBody)))
	if prepare.Code != http.StatusAccepted {
		t.Fatalf("prepare status = %d body=%s", prepare.Code, prepare.Body.String())
	}
	select {
	case <-applier.prepareCalled:
	case <-time.After(time.Second):
		t.Fatal("image preparation did not start")
	}
	deadline := time.Now().Add(time.Second)
	ready := false
	for time.Now().Before(deadline) {
		status := httptest.NewRecorder()
		service.Handler().ServeHTTP(status, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
		if strings.Contains(status.Body.String(), `"state":"ready_to_apply"`) {
			ready = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ready {
		t.Fatal("image preparation did not become ready")
	}
	applyBody := []byte(`{"current_version":"v0.2.1","target_version":"v0.2.2","backup_path":"/data/backups/qoder-20260824T010203.000000000Z.db"}`)
	apply := httptest.NewRecorder()
	service.Handler().ServeHTTP(apply, httptest.NewRequest(http.MethodPost, "/v1/apply", bytes.NewReader(applyBody)))
	if apply.Code != http.StatusAccepted {
		t.Fatalf("apply status = %d body=%s", apply.Code, apply.Body.String())
	}
	select {
	case <-applier.applyCalled:
	case <-time.After(3 * time.Second):
		t.Fatal("prepared update did not start")
	}
}

func TestServiceAdvertisesAndAcceptsFixedVersionRefresh(t *testing.T) {
	service := NewService(Config{}, &stagedApplier{prepareCalled: make(chan struct{}, 1), applyCalled: make(chan struct{}, 1)})
	status := httptest.NewRecorder()
	service.Handler().ServeHTTP(status, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	if !strings.Contains(status.Body.String(), `"same_version_refresh":true`) {
		t.Fatalf("status = %s", status.Body.String())
	}
	prepareBody := []byte(`{"current_version":"v0.8.19","target_version":"v0.8.19"}`)
	prepare := httptest.NewRecorder()
	service.Handler().ServeHTTP(prepare, httptest.NewRequest(http.MethodPost, "/v1/prepare", bytes.NewReader(prepareBody)))
	if prepare.Code != http.StatusAccepted {
		t.Fatalf("same-version prepare status = %d body=%s", prepare.Code, prepare.Body.String())
	}
}

func TestServiceCancelsPreparedImage(t *testing.T) {
	service := NewService(Config{}, &stagedApplier{prepareCalled: make(chan struct{}), applyCalled: make(chan struct{})})
	service.status = control.AgentStatus{ProtocolVersion: control.AgentProtocolVersion, Available: true, StagedUpdate: true, State: "ready_to_apply", JobID: "job-1", CurrentVersion: "v0.2.1", TargetVersion: "v0.2.2"}
	cancel := httptest.NewRecorder()
	service.Handler().ServeHTTP(cancel, httptest.NewRequest(http.MethodPost, "/v1/cancel", strings.NewReader(`{}`)))
	if cancel.Code != http.StatusOK {
		t.Fatalf("cancel status = %d body=%s", cancel.Code, cancel.Body.String())
	}
	status := httptest.NewRecorder()
	service.Handler().ServeHTTP(status, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	if !strings.Contains(status.Body.String(), `"state":"idle"`) {
		t.Fatalf("status = %s", status.Body.String())
	}
}

type timeoutPreparer struct{}

func (timeoutPreparer) Prepare(ctx context.Context, _ string, _ control.PrepareRequest, _ func(string)) error {
	<-ctx.Done()
	return ctx.Err()
}

func (timeoutPreparer) Apply(context.Context, string, ApplyRequest, func(string)) (bool, error) {
	return false, nil
}

func TestRunPrepareSurfacesInternalTimeout(t *testing.T) {
	service := NewService(Config{}, timeoutPreparer{})
	service.status = control.AgentStatus{
		Available: true, StagedUpdate: true, JobID: "job-timeout", State: "preparing",
		CurrentVersion: "v0.8.19", TargetVersion: "v0.8.19",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	service.runPrepare(ctx, timeoutPreparer{}, "job-timeout", control.PrepareRequest{
		CurrentVersion: "v0.8.19", TargetVersion: "v0.8.19",
	})
	service.mu.Lock()
	status := service.status
	service.mu.Unlock()
	if status.State != "failed" || !strings.Contains(strings.ToLower(status.Error), "timed out") {
		t.Fatalf("status after prepare timeout = %+v", status)
	}
}

type nilAfterTimeoutPreparer struct{}

func (nilAfterTimeoutPreparer) Prepare(ctx context.Context, _ string, _ control.PrepareRequest, _ func(string)) error {
	<-ctx.Done()
	return nil
}

func (nilAfterTimeoutPreparer) Apply(context.Context, string, ApplyRequest, func(string)) (bool, error) {
	return false, nil
}

func TestRunPrepareCannotBecomeReadyAfterDeadline(t *testing.T) {
	service := NewService(Config{}, nilAfterTimeoutPreparer{})
	service.status = control.AgentStatus{
		Available: true, StagedUpdate: true, JobID: "job-nil-timeout", State: "preparing",
		CurrentVersion: "v0.8.19", TargetVersion: "v0.8.19",
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	service.runPrepare(ctx, nilAfterTimeoutPreparer{}, "job-nil-timeout", control.PrepareRequest{
		CurrentVersion: "v0.8.19", TargetVersion: "v0.8.19",
	})
	service.mu.Lock()
	status := service.status
	service.mu.Unlock()
	if status.State != "failed" || !strings.Contains(strings.ToLower(status.Error), "timed out") {
		t.Fatalf("status after nil prepare timeout = %+v", status)
	}
}

func TestServiceRejectsApplyAndPrepareWhenStatusCannotBePersisted(t *testing.T) {
	dir := t.TempDir()
	applier := &countedStagedApplier{}
	// Start from a readable idle state, then switch to a path whose parent is a
	// file. This keeps the test focused on persistence failure instead of
	// treating an unreadable startup state as an active update on some OSes.
	service := NewService(Config{StatusFile: filepath.Join(dir, "status.json")}, applier)
	blocker := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(blocker, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	service.config.StatusFile = filepath.Join(blocker, "status.json")

	prepareBody := []byte(`{"current_version":"v0.2.1","target_version":"v0.2.2"}`)
	prepare := httptest.NewRecorder()
	service.Handler().ServeHTTP(prepare, httptest.NewRequest(http.MethodPost, "/v1/prepare", bytes.NewReader(prepareBody)))
	if prepare.Code != http.StatusInternalServerError {
		t.Fatalf("prepare status = %d body=%s, want persistence error", prepare.Code, prepare.Body.String())
	}
	if got := applier.prepareCalls.Load(); got != 0 {
		t.Fatalf("prepare started %d times after persistence failure", got)
	}

	applyBody := []byte(`{"current_version":"v0.2.1","target_version":"v0.2.2","backup_path":"/data/backups/qoder-20260824T010203.000000000Z.db"}`)
	apply := httptest.NewRecorder()
	service.Handler().ServeHTTP(apply, httptest.NewRequest(http.MethodPost, "/v1/update", bytes.NewReader(applyBody)))
	if apply.Code != http.StatusInternalServerError {
		t.Fatalf("update status = %d body=%s, want persistence error", apply.Code, apply.Body.String())
	}
	if got := applier.applyCalls.Load(); got != 0 {
		t.Fatalf("apply started %d times after persistence failure", got)
	}

	service.mu.Lock()
	service.status = control.AgentStatus{
		ProtocolVersion: control.AgentProtocolVersion, Available: true, StagedUpdate: true,
		State: "ready_to_apply", JobID: "prepared-job", CurrentVersion: "v0.2.1", TargetVersion: "v0.2.2",
	}
	service.mu.Unlock()
	preparedApply := httptest.NewRecorder()
	service.Handler().ServeHTTP(preparedApply, httptest.NewRequest(http.MethodPost, "/v1/apply", bytes.NewReader(applyBody)))
	if preparedApply.Code != http.StatusInternalServerError {
		t.Fatalf("prepared apply status = %d body=%s, want persistence error", preparedApply.Code, preparedApply.Body.String())
	}
	if got := applier.applyCalls.Load(); got != 0 {
		t.Fatalf("prepared apply started %d times after persistence failure", got)
	}
}

func TestServiceRestoresInterruptedDurableApplyAsFailClosed(t *testing.T) {
	statusFile := filepath.Join(t.TempDir(), "status.json")
	status := control.AgentStatus{
		Available: true, State: "recreating", JobID: "host-job", BackupPath: "/data/backups/qoder-20260824T010203.000000000Z.db",
	}
	data, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statusFile, data, 0o600); err != nil {
		t.Fatal(err)
	}

	service := NewService(Config{StatusFile: statusFile}, blockingApplier{})
	service.mu.Lock()
	got := service.status
	service.mu.Unlock()
	if got.State != "interrupted" || got.JobID != "host-job" || got.BackupPath == "" {
		t.Fatalf("restarted updater status = %+v", got)
	}
	if !isActiveState(got.State) {
		t.Fatal("interrupted apply must continue to reject new updater jobs")
	}
}

func TestServiceRestoresInterruptedImageReadyApplyAsFailClosed(t *testing.T) {
	statusFile := filepath.Join(t.TempDir(), "status.json")
	status := control.AgentStatus{
		Available: true, State: "image_ready", JobID: "host-job", BackupPath: "/data/backups/qoder-20260824T010203.000000000Z.db",
	}
	data, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statusFile, data, 0o600); err != nil {
		t.Fatal(err)
	}

	service := NewService(Config{StatusFile: statusFile}, blockingApplier{})
	service.mu.Lock()
	got := service.status
	service.mu.Unlock()
	if got.State != "interrupted" || got.JobID != "host-job" || got.BackupPath == "" {
		t.Fatalf("restarted image_ready status = %+v", got)
	}
	if !isActiveState(got.State) {
		t.Fatal("interrupted image_ready apply must continue to reject new updater jobs")
	}
}

func TestServiceKeepsApplyFailClosedWhenRollbackFails(t *testing.T) {
	service := NewService(Config{}, rollbackFailureApplier{})
	request := ApplyRequest{
		CurrentVersion: "v0.2.1", TargetVersion: "v0.2.2",
		BackupPath: "/data/backups/qoder-20260824T010203.000000000Z.db",
		Source:     control.UpdateSourceUpstream,
	}
	response := httptest.NewRecorder()
	service.startApply(response, httptest.NewRequest(http.MethodPost, "/admin/apply", nil), request, false)
	if response.Code != http.StatusAccepted {
		t.Fatalf("apply status = %d body=%s", response.Code, response.Body.String())
	}

	deadline := time.After(4 * time.Second)
	for {
		service.mu.Lock()
		state := service.status.State
		message := service.status.Error
		backup := service.status.BackupPath
		service.mu.Unlock()
		if state == "interrupted" {
			if !strings.Contains(message, "rollback failed") {
				t.Fatalf("rollback failure message = %q", message)
			}
			if backup != request.BackupPath {
				t.Fatalf("backup path = %q, want %q", backup, request.BackupPath)
			}
			if terminalUpdateState(state) || !isActiveState(state) {
				t.Fatalf("failed rollback must remain active/fail-closed, got %q", state)
			}
			return
		}
		select {
		case <-deadline:
			t.Fatalf("apply did not fail closed after rollback failure: state=%q error=%q", state, message)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestServiceFailsClosedWhenPrepareProgressCannotBePersisted(t *testing.T) {
	directory := t.TempDir()
	service := NewService(Config{StatusFile: filepath.Join(directory, "status.json")}, &progressPersistenceFailureApplier{})
	blocker := filepath.Join(directory, "not-a-directory")
	response := httptest.NewRecorder()
	service.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/prepare", bytes.NewReader(
		[]byte(`{"current_version":"v0.2.1","target_version":"v0.2.2"}`),
	)))
	if response.Code != http.StatusAccepted {
		t.Fatalf("prepare status = %d body=%s", response.Code, response.Body.String())
	}
	if err := os.WriteFile(blocker, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	service.mu.Lock()
	service.config.StatusFile = filepath.Join(blocker, "status.json")
	service.mu.Unlock()

	deadline := time.After(3 * time.Second)
	for {
		service.mu.Lock()
		state := service.status.State
		message := service.status.Error
		service.mu.Unlock()
		if state == "failed" && message == "could not persist updater status" {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("prepare status did not fail closed: state=%q error=%q", state, message)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestServiceKeepsMaintenanceBlockedWhenApplyProgressCannotBePersisted(t *testing.T) {
	directory := t.TempDir()
	applier := &progressPersistenceFailureApplier{}
	service := NewService(Config{StatusFile: filepath.Join(directory, "status.json")}, applier)
	request := ApplyRequest{
		CurrentVersion: "v0.2.1", TargetVersion: "v0.2.2",
		BackupPath: "/data/backups/qoder-20260824T010203.000000000Z.db",
		Source:     control.UpdateSourceUpstream,
	}
	response := httptest.NewRecorder()
	service.startApply(response, httptest.NewRequest(http.MethodPost, "/admin/apply", nil), request, false)
	if response.Code != http.StatusAccepted {
		t.Fatalf("apply status = %d body=%s", response.Code, response.Body.String())
	}
	blocker := filepath.Join(directory, "not-a-directory")
	if err := os.WriteFile(blocker, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	service.mu.Lock()
	service.config.StatusFile = filepath.Join(blocker, "status.json")
	service.mu.Unlock()

	deadline := time.After(4 * time.Second)
	for {
		service.mu.Lock()
		state := service.status.State
		message := service.status.Error
		backupPath := service.status.BackupPath
		service.mu.Unlock()
		if state == "rolled_back" && message == "could not persist updater status" {
			if backupPath != request.BackupPath {
				t.Fatalf("backup path = %q, want %q", backupPath, request.BackupPath)
			}
			return
		}
		select {
		case <-deadline:
			t.Fatalf("apply status did not preserve verified rollback: state=%q error=%q", state, message)
		case <-time.After(10 * time.Millisecond):
		}
	}
}
