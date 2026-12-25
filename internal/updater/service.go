package updater

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/buildinfo"
	control "github.com/caigee-cmd/cli2api/internal/update"
)

type ApplyRequest = control.ApplyRequest

type applier interface {
	Apply(context.Context, string, ApplyRequest, func(string)) (bool, error)
}

type preparer interface {
	Prepare(context.Context, string, control.PrepareRequest, func(string)) error
}

type hostBinaryUpdater interface {
	RestartHost()
}

type recoverer interface {
	Recover(context.Context, string, control.RecoveryRequest, func(string)) (string, error)
}

type Config struct {
	SocketPath    string
	ListenAddress string
	AuthToken     string
	StatusFile    string
	Source        string
}

// prepareTimeout bounds the full image + host-binary preparation job. It is a
// variable so tests can exercise timeout state transitions without waiting.
var prepareTimeout = 15 * time.Minute

type Service struct {
	config     Config
	applier    applier
	source     string
	mu         sync.Mutex
	status     control.AgentStatus
	cancel     context.CancelFunc
	applyDelay time.Duration
	jobs       sync.WaitGroup
}

var backupNamePattern = regexp.MustCompile(`^qoder-[0-9]{8}T[0-9]{6}\.[0-9]{9}Z\.db$`)

const updaterRestartedDuringOperation = "updater restarted during an active operation"

func NewService(config Config, applier applier) *Service {
	source := control.UpdateSourceUpstream
	if normalized, err := control.NormalizeUpdateSource(config.Source); err == nil {
		source = normalized
	}
	service := &Service{
		config: config, applier: applier, source: source, applyDelay: 1500 * time.Millisecond,
		status: control.AgentStatus{
			SchemaVersion:    control.AgentStatusSchemaVersion,
			JobSafetyVersion: control.AgentJobSafetyVersion,
			ProtocolVersion:  control.AgentProtocolVersion,
			Available:        true, StagedUpdate: true, State: control.HostStateIdle, Source: source,
		},
	}
	service.loadStatus()
	if normalized, err := control.NormalizeUpdateSource(service.status.Source); err == nil {
		service.source = normalized
	}
	service.status = withSourceInfo(service.status, service.source)
	return service
}

func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/v1/status", s.handleStatus)
	mux.HandleFunc("/v1/source", s.handleSource)
	mux.HandleFunc("/v1/prepare", s.handlePrepare)
	mux.HandleFunc("/v1/apply", s.handleApply)
	mux.HandleFunc("/v1/cancel", s.handleCancel)
	mux.HandleFunc("/v1/recover", s.handleRecover)
	mux.HandleFunc("/v1/update", s.handleUpdate)
	if strings.TrimSpace(s.config.AuthToken) == "" {
		return mux
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provided := r.Header.Get("Authorization")
		expected := "Bearer " + s.config.AuthToken
		if subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
			writeError(w, http.StatusUnauthorized, "invalid updater token")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Service) startJob(run func()) {
	s.jobs.Add(1)
	go func() {
		defer s.jobs.Done()
		run()
	}()
}

// Wait blocks until all asynchronous prepare/apply/recovery jobs finish.
func (s *Service) Wait() {
	s.jobs.Wait()
}

func (s *Service) Serve(ctx context.Context) error {
	listener, socketPath, err := s.listen()
	if err != nil {
		return err
	}
	defer listener.Close()
	if socketPath != "" {
		defer func() { _ = os.Remove(socketPath) }()
		if err := os.Chmod(socketPath, 0o660); err != nil {
			return err
		}
	}
	server := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		s.mu.Lock()
		if s.cancel != nil {
			s.cancel()
		}
		s.mu.Unlock()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	err = server.Serve(listener)
	if err == http.ErrServerClosed {
		s.Wait()
		return nil
	}
	return err
}

func (s *Service) listen() (net.Listener, string, error) {
	if address := strings.TrimSpace(s.config.ListenAddress); address != "" {
		if strings.TrimSpace(s.config.AuthToken) == "" {
			return nil, "", fmt.Errorf("auth token required for TCP updater")
		}
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return nil, "", fmt.Errorf("invalid listen address: %w", err)
		}
		ip := net.ParseIP(strings.Trim(host, "[]"))
		if !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
			return nil, "", fmt.Errorf("TCP updater must listen on loopback")
		}
		listener, err := net.Listen("tcp", address)
		return listener, "", err
	}

	socketPath := strings.TrimSpace(s.config.SocketPath)
	if socketPath == "" {
		return nil, "", fmt.Errorf("socket path or listen address required")
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o750); err != nil {
		return nil, "", err
	}
	if info, err := os.Lstat(socketPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, "", fmt.Errorf("refusing to replace non-socket %s", socketPath)
		}
		if err := os.Remove(socketPath); err != nil {
			return nil, "", err
		}
	} else if !os.IsNotExist(err) {
		return nil, "", err
	}
	listener, err := net.Listen("unix", socketPath)
	return listener, socketPath, err
}

func (s *Service) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "protocol_version": control.AgentProtocolVersion})
}

func withSourceInfo(status control.AgentStatus, source string) control.AgentStatus {
	info := control.UpdateSourceInfoOrDefault(source)
	status.JobSafetyVersion = control.AgentJobSafetyVersion
	status.Source = info.ID
	status.GitHubRepository = info.GitHubRepository
	status.ImageRepository = info.ImageRepository
	status.SourceConfigurable = true
	status.SameVersionRefresh = true
	return status
}

func (s *Service) handleSource(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.mu.Lock()
		status := withSourceInfo(s.status, s.source)
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, status)
	case http.MethodPut, http.MethodPost:
		var request struct {
			Source string `json:"source"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		source, err := control.NormalizeUpdateSource(request.Source)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.mu.Lock()
		if isActiveState(s.status.State) || s.status.State == "ready_to_apply" {
			s.mu.Unlock()
			writeError(w, http.StatusConflict, "update already in progress")
			return
		}
		previousSource := s.source
		previousStatus := s.status
		s.source = source
		s.status.Source = source
		s.status = withSourceInfo(s.status, source)
		if err := s.persistStatusLocked(); err != nil {
			s.source = previousSource
			s.status = previousStatus
			s.mu.Unlock()
			writeError(w, http.StatusInternalServerError, "could not persist updater status")
			return
		}
		status := withSourceInfo(s.status, source)
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, status)
	default:
		writeError(w, http.StatusMethodNotAllowed, "GET or PUT only")
	}
}

func (s *Service) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	s.mu.Lock()
	status := s.status
	source := s.source
	s.mu.Unlock()
	status.SchemaVersion = control.AgentStatusSchemaVersion
	status.ProtocolVersion = control.AgentProtocolVersion
	status.JobSafetyVersion = control.AgentJobSafetyVersion
	status.Available = true
	status.StagedUpdate = true
	status.AllowDowngrade = true
	status.Version = buildinfo.Version
	status = withSourceInfo(status, source)
	writeJSON(w, http.StatusOK, status)
}

func (s *Service) resolveRequestSource(value string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(value) == "" {
		return s.source, nil
	}
	source, err := control.NormalizeUpdateSource(value)
	if err != nil {
		return "", err
	}
	if source != s.source {
		return "", fmt.Errorf("update source %q is not selected", source)
	}
	return source, nil
}

func (s *Service) handleUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	var request ApplyRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	source, err := s.resolveRequestSource(request.Source)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	request.Source = source
	if err := validateApplyRequest(request); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	request.SkipPull = false
	s.startApply(w, r, request, false)
}

func (s *Service) handlePrepare(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	var request control.PrepareRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	source, err := s.resolveRequestSource(request.Source)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	request.Source = source
	if err := validatePrepareRequest(request); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	worker, ok := s.applier.(preparer)
	if !ok {
		writeError(w, http.StatusNotImplemented, "image preparation is not supported by this updater")
		return
	}

	s.mu.Lock()
	if isActiveState(s.status.State) || s.status.State == "ready_to_apply" {
		s.mu.Unlock()
		writeError(w, http.StatusConflict, "update already in progress")
		return
	}
	jobID, err := newJobID()
	if err != nil {
		s.mu.Unlock()
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	ctx, cancel := context.WithTimeout(context.Background(), prepareTimeout)
	previousStatus := s.status
	revision, fencing := nextJobRevision(previousStatus)
	s.status = control.AgentStatus{
		SchemaVersion: control.AgentStatusSchemaVersion, ProtocolVersion: control.AgentProtocolVersion,
		Available: true, StagedUpdate: true, State: control.HostStateQueued, JobID: jobID,
		CurrentVersion: request.CurrentVersion, TargetVersion: request.TargetVersion,
		Source: request.Source, StartedAt: now, Revision: revision, FencingToken: fencing,
		LastTransitionAt: now, MinimumCompatibleVersion: previousStatus.MinimumCompatibleVersion,
		TargetMinimumCompatibleVersion: request.TargetMinimumCompatibleVersion,
	}
	if err := s.persistStatusLocked(); err != nil {
		s.status = previousStatus
		s.mu.Unlock()
		cancel()
		writeError(w, http.StatusInternalServerError, "could not persist updater status")
		return
	}
	s.cancel = cancel
	s.mu.Unlock()

	writeJSON(w, http.StatusAccepted, control.ApplyResponse{JobID: jobID})
	s.startJob(func() { s.runPrepare(ctx, worker, jobID, request) })
}

func (s *Service) handleCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !cancellableStatus(s.status) {
		writeError(w, http.StatusConflict, "update cannot be cancelled")
		return
	}
	if !control.CanHostTransition(s.status.State, control.HostStateIdle) {
		writeError(w, http.StatusConflict, "update cannot be cancelled from the current state")
		return
	}
	previousStatus := s.status
	previousCancel := s.cancel
	revision := previousStatus.Revision
	if revision < ^uint64(0) {
		revision++
	}
	now := time.Now().UTC().Format(time.RFC3339)
	s.status = withSourceInfo(control.AgentStatus{
		SchemaVersion: control.AgentStatusSchemaVersion, ProtocolVersion: control.AgentProtocolVersion,
		Available: true, StagedUpdate: true, State: control.HostStateIdle, Source: s.source,
		FinishedAt: now, Revision: revision, FencingToken: previousStatus.FencingToken,
		LastTransitionAt: now, MinimumCompatibleVersion: previousStatus.MinimumCompatibleVersion,
	}, s.source)
	if err := s.persistStatusLocked(); err != nil {
		s.status = previousStatus
		writeError(w, http.StatusInternalServerError, "could not persist updater status")
		return
	}
	s.cancel = nil
	if previousCancel != nil {
		previousCancel()
	}
	writeJSON(w, http.StatusOK, s.status)
}

func (s *Service) handleRecover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	var request control.RecoveryRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	request.Action = strings.TrimSpace(request.Action)
	switch request.Action {
	case control.RecoveryActionRetryRollback, control.RecoveryActionMarkFailed:
	default:
		writeError(w, http.StatusBadRequest, "action must be retry_rollback or mark_failed")
		return
	}
	if request.Action == control.RecoveryActionMarkFailed {
		if !request.Confirm {
			writeError(w, http.StatusBadRequest, "confirm=true is required to mark an untrusted update as failed")
			return
		}
		s.mu.Lock()
		if s.status.State != control.HostStateUnknown && s.status.State != control.HostStateInterrupted {
			state := s.status.State
			s.mu.Unlock()
			writeError(w, http.StatusConflict, fmt.Sprintf("update state %s cannot be marked failed", state))
			return
		}
		if err := s.transitionLocked(s.status.JobID, control.HostStateFailed, "operator marked update failed", "operator_mark_failed", true); err != nil {
			s.mu.Unlock()
			writeError(w, http.StatusInternalServerError, "could not persist updater status")
			return
		}
		status := s.status
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, status)
		return
	}

	worker, ok := s.applier.(recoverer)
	if !ok {
		writeError(w, http.StatusNotImplemented, "rollback recovery is not supported by this updater")
		return
	}
	s.mu.Lock()
	recoverable := s.status.State == control.HostStateInterrupted || s.status.State == control.HostStateUnknown ||
		(s.status.State == control.HostStateFailed && s.status.RecoveryReason == "rollback_failed")
	if !recoverable {
		state := s.status.State
		s.mu.Unlock()
		writeError(w, http.StatusConflict, fmt.Sprintf("update state %s is not recoverable", state))
		return
	}
	if !control.CanHostTransition(s.status.State, control.HostStateRecovering) {
		state := s.status.State
		s.mu.Unlock()
		writeError(w, http.StatusConflict, fmt.Sprintf("update state %s cannot start rollback recovery", state))
		return
	}
	if s.status.BackupPath == "" || s.status.PreviousVersion == "" || s.status.PreviousImageID == "" || s.status.RollbackImage == "" {
		s.mu.Unlock()
		writeError(w, http.StatusConflict, "rollback snapshot is incomplete; use mark_failed after manual recovery")
		return
	}
	if err := control.ValidateRollbackTargetVersion(s.status.PreviousVersion, s.status.MinimumCompatibleVersion); err != nil {
		s.mu.Unlock()
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	jobID := s.status.JobID
	if jobID == "" {
		jobID = "recover-" + time.Now().UTC().Format("20060102T150405Z")
	}
	request.JobID = jobID
	request.Source = s.status.Source
	request.CurrentVersion = s.status.CurrentVersion
	request.TargetVersion = s.status.TargetVersion
	request.BackupPath = s.status.BackupPath
	request.BackupHash = s.status.BackupHash
	request.ArtifactDigest = s.status.ArtifactDigest
	request.ServiceInstanceID = s.status.ServiceInstanceID
	request.PreviousVersion = s.status.PreviousVersion
	request.PreviousImageID = s.status.PreviousImageID
	request.RollbackImage = s.status.RollbackImage
	request.TargetImage = s.status.TargetImage
	request.HostBinaryDigest = s.status.HostBinaryDigest
	request.PreviousHostBinaryDigest = s.status.PreviousHostBinaryDigest
	request.DataMountIdentity = s.status.DataMountIdentity
	request.PreviousNetworks = s.status.PreviousNetworks
	request.MinimumCompatibleVersion = s.status.MinimumCompatibleVersion
	previous := s.status
	s.status.JobID = jobID
	s.status.State = control.HostStateRecovering
	s.status.Error = ""
	s.status.RecoveryReason = "operator_retry_rollback"
	s.status.FinishedAt = ""
	request.FencingToken = s.nextFencingTokenLocked()
	s.nextRevisionLocked()
	if err := s.persistStatusLocked(); err != nil {
		s.status = previous
		s.mu.Unlock()
		writeError(w, http.StatusInternalServerError, "could not persist updater status")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	s.cancel = cancel
	status := s.status
	s.mu.Unlock()
	writeJSON(w, http.StatusAccepted, status)
	s.startJob(func() { s.runRecovery(ctx, worker, jobID, request) })
}

func (s *Service) runRecovery(ctx context.Context, worker recoverer, jobID string, request control.RecoveryRequest) {
	defer func() {
		s.mu.Lock()
		if s.status.JobID == jobID {
			s.cancel = nil
		}
		s.mu.Unlock()
	}()
	var callbackMu sync.Mutex
	var progressErr error
	var metadataErr error
	runCtx := control.WithJobMetadataReporter(ctx, func(metadata control.JobMetadata) {
		callbackMu.Lock()
		defer callbackMu.Unlock()
		if metadataErr != nil {
			return
		}
		if err := s.applyMetadata(jobID, metadata); err != nil {
			metadataErr = err
			s.cancelJob(jobID)
		}
	})
	finalState, err := worker.Recover(runCtx, jobID, request, func(state string) {
		callbackMu.Lock()
		defer callbackMu.Unlock()
		if progressErr != nil {
			return
		}
		if err := s.updateState(jobID, state, "", false); err != nil {
			progressErr = err
			s.cancelJob(jobID)
		}
	})
	callbackMu.Lock()
	statusErr := progressErr
	if statusErr == nil {
		statusErr = metadataErr
	}
	callbackMu.Unlock()
	if statusErr != nil {
		s.setUnpersistedState(jobID, control.HostStateInterrupted, "could not persist updater status", false)
		return
	}
	if err != nil {
		if statusErr := s.updateStateWithReason(jobID, control.HostStateInterrupted, err.Error(), "rollback_failed", true); statusErr != nil {
			s.setUnpersistedState(jobID, control.HostStateInterrupted, "could not persist updater status", false)
		}
		return
	}
	if finalState == "" {
		finalState = control.HostStateRolledBack
	}
	if statusErr := s.updateStateWithReason(jobID, finalState, "", "operator_retry_rollback", true); statusErr != nil {
		s.setUnpersistedState(jobID, control.HostStateInterrupted, "could not persist updater status", false)
	}
}

func (s *Service) handleApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	var request ApplyRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	source, err := s.resolveRequestSource(request.Source)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	request.Source = source
	if err := validateApplyRequest(request); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	request.SkipPull = true
	s.startApply(w, r, request, true)
}

func (s *Service) startApply(w http.ResponseWriter, r *http.Request, request ApplyRequest, requireReady bool) {
	s.mu.Lock()
	if requireReady {
		if s.status.State != control.HostStateReadyToApply || s.status.TargetVersion != request.TargetVersion || s.status.CurrentVersion != request.CurrentVersion || (s.status.Source != "" && s.status.Source != request.Source) {
			s.mu.Unlock()
			writeError(w, http.StatusConflict, "target image is not prepared")
			return
		}
		if request.BackupHash == "" {
			request.BackupHash = s.status.BackupHash
		}
		if request.HostBinaryDigest == "" {
			request.HostBinaryDigest = s.status.HostBinaryDigest
		}
		if request.MinimumCompatibleVersion == "" {
			request.MinimumCompatibleVersion = s.status.TargetMinimumCompatibleVersion
		}
	} else if isActiveState(s.status.State) || s.status.State == control.HostStateReadyToApply {
		s.mu.Unlock()
		writeError(w, http.StatusConflict, "update already in progress")
		return
	}
	if err := validateApplyRequest(request); err != nil {
		s.mu.Unlock()
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := control.ValidateRollbackTargetVersion(request.TargetVersion, s.status.MinimumCompatibleVersion); err != nil {
		s.mu.Unlock()
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	jobID, err := newJobID()
	if err != nil {
		s.mu.Unlock()
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	previousStatus := s.status
	revision, fencing := nextJobRevision(previousStatus)
	s.status = control.AgentStatus{
		SchemaVersion: control.AgentStatusSchemaVersion, ProtocolVersion: control.AgentProtocolVersion,
		Available: true, StagedUpdate: true, State: control.HostStateQueued, JobID: jobID,
		CurrentVersion: request.CurrentVersion, TargetVersion: request.TargetVersion, Source: request.Source,
		BackupPath: request.BackupPath, BackupHash: request.BackupHash, HostBinaryDigest: request.HostBinaryDigest,
		StartedAt: now, Revision: revision, FencingToken: fencing, LastTransitionAt: now,
		MinimumCompatibleVersion:       previousStatus.MinimumCompatibleVersion,
		TargetMinimumCompatibleVersion: request.MinimumCompatibleVersion,
	}
	request.FencingToken = fencing
	if err := s.persistStatusLocked(); err != nil {
		s.status = previousStatus
		s.mu.Unlock()
		cancel()
		writeError(w, http.StatusInternalServerError, "could not persist updater status")
		return
	}
	s.cancel = cancel
	s.mu.Unlock()

	writeJSON(w, http.StatusAccepted, control.ApplyResponse{JobID: jobID})
	s.startJob(func() { s.run(ctx, jobID, request) })
}

func nextJobRevision(status control.AgentStatus) (uint64, uint64) {
	revision := status.Revision
	if revision < ^uint64(0) {
		revision++
	}
	fencing := status.FencingToken
	if fencing < ^uint64(0) {
		fencing++
	}
	return revision, fencing
}

func (s *Service) runPrepare(ctx context.Context, worker preparer, jobID string, request control.PrepareRequest) {
	defer func() {
		s.mu.Lock()
		if s.status.JobID == jobID {
			s.cancel = nil
		}
		s.mu.Unlock()
	}()
	failTimeout := func() {
		// A user cancellation resets the status to idle and must not be
		// converted into a timeout. Any still-current job is an internal
		// preparation deadline and must never remain queued or become ready.
		s.mu.Lock()
		stillCurrent := s.status.JobID == jobID && s.status.State != control.HostStateIdle
		s.mu.Unlock()
		if stillCurrent {
			if err := s.updateState(jobID, control.HostStateFailed, "update preparation timed out", true); err != nil {
				s.setUnpersistedState(jobID, control.HostStateFailed, "could not persist updater status", true)
			}
		}
	}
	select {
	case <-ctx.Done():
		failTimeout()
		return
	case <-time.After(250 * time.Millisecond):
	}
	var callbackMu sync.Mutex
	var progressErr error
	var metadataErr error
	runCtx := control.WithJobMetadataReporter(ctx, func(metadata control.JobMetadata) {
		callbackMu.Lock()
		defer callbackMu.Unlock()
		if metadataErr != nil {
			return
		}
		if err := s.applyMetadata(jobID, metadata); err != nil {
			metadataErr = err
			s.cancelJob(jobID)
		}
	})
	err := worker.Prepare(runCtx, jobID, request, func(state string) {
		callbackMu.Lock()
		defer callbackMu.Unlock()
		if progressErr != nil {
			return
		}
		if err := s.updateState(jobID, state, "", false); err != nil {
			progressErr = err
			s.cancelJob(jobID)
		}
	})
	callbackMu.Lock()
	statusErr := progressErr
	if statusErr == nil {
		statusErr = metadataErr
	}
	callbackMu.Unlock()
	if statusErr != nil {
		s.setUnpersistedState(jobID, control.HostStateFailed, "could not persist updater status", true)
		return
	}
	if ctx.Err() != nil {
		failTimeout()
		return
	}
	if err != nil {
		if statusErr := s.updateState(jobID, control.HostStateFailed, err.Error(), true); statusErr != nil {
			s.setUnpersistedState(jobID, control.HostStateFailed, "could not persist updater status", true)
		}
		return
	}
	if statusErr := s.updateState(jobID, control.HostStateReadyToApply, "", false); statusErr != nil {
		s.setUnpersistedState(jobID, control.HostStateFailed, "could not persist updater status", true)
	}
}

func (s *Service) run(ctx context.Context, jobID string, request ApplyRequest) {
	defer func() {
		s.mu.Lock()
		if s.status.JobID == jobID {
			s.cancel = nil
		}
		s.mu.Unlock()
	}()
	s.mu.Lock()
	delay := s.applyDelay
	s.mu.Unlock()
	if delay <= 0 {
		delay = 1500 * time.Millisecond
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		if err := s.updateState(jobID, control.HostStateFailed, "update timed out before apply", true); err != nil {
			s.setUnpersistedState(jobID, control.HostStateFailed, "could not persist updater status", true)
		}
		return
	case <-timer.C:
	}
	var callbackMu sync.Mutex
	var progressErr error
	var metadataErr error
	applyStarted := false
	runCtx := control.WithJobMetadataReporter(ctx, func(metadata control.JobMetadata) {
		callbackMu.Lock()
		defer callbackMu.Unlock()
		if metadataErr != nil {
			return
		}
		if err := s.applyMetadata(jobID, metadata); err != nil {
			metadataErr = err
			s.cancelJob(jobID)
		}
	})
	rolledBack, err := s.applier.Apply(runCtx, jobID, request, func(state string) {
		callbackMu.Lock()
		defer callbackMu.Unlock()
		if state == control.HostStateRecreating {
			applyStarted = true
		}
		if progressErr != nil {
			return
		}
		if err := s.updateState(jobID, state, "", false); err != nil {
			progressErr = err
			s.setUnpersistedState(jobID, control.HostStateInterrupted, "could not persist updater status", false)
			s.cancelJob(jobID)
		}
	})
	callbackMu.Lock()
	statusErr := progressErr
	if statusErr == nil {
		statusErr = metadataErr
	}
	started := applyStarted
	callbackMu.Unlock()
	if statusErr != nil {
		state := control.HostStateInterrupted
		if rolledBack {
			state = control.HostStateRolledBack
		}
		s.setUnpersistedState(jobID, state, "could not persist updater status", rolledBack)
		return
	}
	if err == nil {
		if err := s.finishApplySuccess(jobID, request); err != nil {
			s.setUnpersistedState(jobID, control.HostStateInterrupted, "could not persist updater status", false)
			return
		}
		if host, ok := s.applier.(hostBinaryUpdater); ok {
			go func() {
				time.Sleep(100 * time.Millisecond)
				host.RestartHost()
			}()
		}
		return
	}
	state := control.HostStateFailed
	reason := ""
	if rolledBack {
		state = control.HostStateRolledBack
	} else if started {
		// Once the container was recreated, a failed rollback leaves the data
		// plane unproven. Keep the updater fail-closed instead of reporting a
		// terminal failure that would let the coordinator reopen traffic.
		state = control.HostStateInterrupted
		reason = "rollback_failed"
	}
	if statusErr := s.updateStateWithReason(jobID, state, err.Error(), reason, true); statusErr != nil {
		unpersistedState := control.HostStateInterrupted
		if rolledBack {
			unpersistedState = control.HostStateRolledBack
		}
		s.setUnpersistedState(jobID, unpersistedState, "could not persist updater status", rolledBack)
	}
}

func (s *Service) finishApplySuccess(jobID string, request ApplyRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status.JobID != jobID {
		return nil
	}
	if terminalUpdateState(s.status.State) {
		return nil
	}
	from := s.status.State
	if from == "" {
		from = control.HostStateIdle
	}
	if from != control.HostStateSucceeded && !control.CanHostTransition(from, control.HostStateSucceeded) {
		return fmt.Errorf("invalid updater state transition %s -> %s", from, control.HostStateSucceeded)
	}
	previous := s.status
	s.status.State = control.HostStateSucceeded
	s.status.Error = ""
	if minimum := strings.TrimSpace(request.MinimumCompatibleVersion); minimum != "" {
		targetMinimum, err := control.ParseVersion(minimum)
		if err != nil {
			return err
		}
		floor := targetMinimum
		if current := strings.TrimSpace(s.status.MinimumCompatibleVersion); current != "" {
			parsed, err := control.ParseVersion(current)
			if err != nil {
				return err
			}
			if parsed.Compare(targetMinimum) > 0 {
				floor = parsed
			}
		}
		s.status.MinimumCompatibleVersion = floor.String()
	}
	s.nextRevisionLocked()
	s.status.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	if err := s.persistStatusLocked(); err != nil {
		s.status = previous
		return err
	}
	return nil
}
func (s *Service) cancelJob(jobID string) {
	s.mu.Lock()
	if s.status.JobID != jobID {
		s.mu.Unlock()
		return
	}
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// setUnpersistedState exposes a bounded in-memory outcome when the durable
// status file itself is unavailable. Apply outcomes without a verified
// rollback remain interrupted so the coordinator keeps maintenance enabled.
func (s *Service) setUnpersistedState(jobID, state, message string, finished bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status.JobID != jobID || terminalUpdateState(s.status.State) {
		return
	}
	s.status.State = state
	s.status.Error = message
	if finished {
		s.status.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	}
}

func terminalUpdateState(state string) bool {
	return control.IsHostTerminalState(state)
}

func (s *Service) nextRevisionLocked() uint64 {
	if s.status.Revision < ^uint64(0) {
		s.status.Revision++
	}
	s.status.LastTransitionAt = time.Now().UTC().Format(time.RFC3339)
	return s.status.Revision
}

func (s *Service) nextFencingTokenLocked() uint64 {
	if s.status.FencingToken < ^uint64(0) {
		s.status.FencingToken++
	}
	return s.status.FencingToken
}

func (s *Service) transitionLocked(jobID, state, message, recoveryReason string, finished bool) error {
	if jobID != "" && s.status.JobID != jobID {
		return nil
	}
	if state == "" {
		return fmt.Errorf("updater state required")
	}
	from := s.status.State
	if from == "" {
		from = control.HostStateIdle
	}
	// A late worker callback after timeout/cancel must not resurrect a job
	// from a terminal state or move it back to an in-progress phase.
	if terminalUpdateState(s.status.State) && state != s.status.State {
		return nil
	}
	if from != state && !control.CanHostTransition(from, state) {
		return fmt.Errorf("invalid updater state transition %s -> %s", from, state)
	}
	previous := s.status
	s.status.State = state
	s.status.Error = message
	if recoveryReason != "" {
		s.status.RecoveryReason = recoveryReason
	}
	s.nextRevisionLocked()
	if finished {
		s.status.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if err := s.persistStatusLocked(); err != nil {
		s.status = previous
		return err
	}
	return nil
}

func (s *Service) updateState(jobID, state, message string, finished bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.transitionLocked(jobID, state, message, "", finished)
}

func (s *Service) updateStateWithReason(jobID, state, message, reason string, finished bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.transitionLocked(jobID, state, message, reason, finished)
}

func (s *Service) applyMetadata(jobID string, metadata control.JobMetadata) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status.JobID != jobID {
		return nil
	}
	previous := s.status
	if metadata.ArtifactDigest != "" {
		s.status.ArtifactDigest = metadata.ArtifactDigest
	}
	if metadata.BackupHash != "" {
		s.status.BackupHash = metadata.BackupHash
	}
	if metadata.ServiceInstanceID != "" {
		s.status.ServiceInstanceID = metadata.ServiceInstanceID
	}
	if metadata.PreviousVersion != "" {
		s.status.PreviousVersion = metadata.PreviousVersion
	}
	if metadata.PreviousImageID != "" {
		s.status.PreviousImageID = metadata.PreviousImageID
	}
	if metadata.RollbackImage != "" {
		s.status.RollbackImage = metadata.RollbackImage
	}
	if metadata.TargetImage != "" {
		s.status.TargetImage = metadata.TargetImage
	}
	if metadata.HostBinaryDigest != "" {
		s.status.HostBinaryDigest = metadata.HostBinaryDigest
	}
	if metadata.PreviousHostBinaryDigest != "" {
		s.status.PreviousHostBinaryDigest = metadata.PreviousHostBinaryDigest
	}
	if metadata.DataMountIdentity != "" {
		s.status.DataMountIdentity = metadata.DataMountIdentity
	}
	if len(metadata.PreviousNetworks) > 0 {
		networks := make(map[string][]string, len(metadata.PreviousNetworks))
		for name, aliases := range metadata.PreviousNetworks {
			networks[name] = append([]string(nil), aliases...)
		}
		s.status.PreviousNetworks = networks
	}
	if metadata.MinimumCompatibleVersion != "" {
		s.status.MinimumCompatibleVersion = metadata.MinimumCompatibleVersion
	}
	if metadata.TargetMinimumCompatibleVersion != "" {
		s.status.TargetMinimumCompatibleVersion = metadata.TargetMinimumCompatibleVersion
	}
	s.nextRevisionLocked()
	if err := s.persistStatusLocked(); err != nil {
		s.status = previous
		return err
	}
	return nil
}

func validateApplyRequest(request ApplyRequest) error {
	current, err := control.ParseVersion(request.CurrentVersion)
	if err != nil {
		return fmt.Errorf("invalid current version")
	}
	target, err := control.ParseVersion(request.TargetVersion)
	if err != nil || (target.Compare(current) < 0 && !request.AllowDowngrade) {
		return fmt.Errorf("target version must be current or newer unless rollback is explicitly allowed")
	}
	clean := path.Clean(request.BackupPath)
	if clean != request.BackupPath || path.Dir(clean) != "/data/backups" || !backupNamePattern.MatchString(path.Base(clean)) {
		return fmt.Errorf("invalid sqlite backup path")
	}
	for name, value := range map[string]string{
		"backup hash":        request.BackupHash,
		"artifact digest":    request.ArtifactDigest,
		"host binary digest": request.HostBinaryDigest,
	} {
		if strings.TrimSpace(value) == "" {
			continue
		}
		if _, err := control.ValidateSHA256(value); err != nil {
			return fmt.Errorf("invalid %s: %w", name, err)
		}
	}
	if minimum := strings.TrimSpace(request.MinimumCompatibleVersion); minimum != "" {
		floor, err := control.ParseVersion(minimum)
		if err != nil {
			return fmt.Errorf("invalid minimum compatible version")
		}
		if target.Compare(floor) < 0 {
			return fmt.Errorf("target version %s is below its minimum compatible version %s", target.String(), floor.String())
		}
	}
	return nil
}

func validatePrepareRequest(request control.PrepareRequest) error {
	current, err := control.ParseVersion(request.CurrentVersion)
	if err != nil {
		return fmt.Errorf("invalid current version")
	}
	target, err := control.ParseVersion(request.TargetVersion)
	if err != nil || target.Compare(current) < 0 {
		return fmt.Errorf("target version must be current or newer")
	}
	if minimum := strings.TrimSpace(request.TargetMinimumCompatibleVersion); minimum != "" {
		floor, err := control.ParseVersion(minimum)
		if err != nil {
			return fmt.Errorf("invalid minimum compatible version")
		}
		if target.Compare(floor) < 0 {
			return fmt.Errorf("target version %s is below its minimum compatible version %s", target.String(), floor.String())
		}
	}
	if digest := strings.TrimSpace(request.HostBinaryDigest); digest != "" {
		if _, err := control.ValidateSHA256(digest); err != nil {
			return fmt.Errorf("invalid host binary digest")
		}
	}
	return nil
}

func isActiveState(state string) bool {
	return control.IsHostActiveState(state)
}

func isKnownHostState(state string) bool {
	switch state {
	case control.HostStateIdle, control.HostStateQueued, control.HostStatePreparing,
		control.HostStatePulling, control.HostStateHostBinary, control.HostStateImageReady,
		control.HostStateRecreating, control.HostStateChecking, control.HostStateRollingBack,
		control.HostStateReadyToApply, control.HostStateSucceeded, control.HostStateFailed,
		control.HostStateRolledBack, control.HostStateInterrupted, control.HostStateUnknown,
		control.HostStateRecovering:
		return true
	default:
		return false
	}
}

func cancellableStatus(status control.AgentStatus) bool {
	switch status.State {
	case "ready_to_apply":
		return true
	case "queued", "pulling", "host_binary", "preparing", "image_ready":
		return status.BackupPath == ""
	default:
		return false
	}
}

func newJobID() (string, error) {
	value := make([]byte, 8)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func (s *Service) markStatusUntrusted(message string) {
	statusFile := strings.TrimSpace(s.config.StatusFile)
	if statusFile != "" {
		backup := statusFile + ".corrupt-" + time.Now().UTC().Format("20060102T150405Z")
		_ = os.Rename(statusFile, backup)
	}
	s.status = control.AgentStatus{
		SchemaVersion: control.AgentStatusSchemaVersion, JobSafetyVersion: control.AgentJobSafetyVersion,
		ProtocolVersion: control.AgentProtocolVersion,
		Available:       true, StagedUpdate: true, State: control.HostStateUnknown,
		Error: message, RecoveryReason: "status_corrupt",
		Revision: 1, LastTransitionAt: time.Now().UTC().Format(time.RFC3339),
	}
	_ = s.persistStatusLocked()
}

func (s *Service) loadStatus() {
	if strings.TrimSpace(s.config.StatusFile) == "" {
		return
	}
	data, err := os.ReadFile(s.config.StatusFile)
	if err != nil {
		if !os.IsNotExist(err) {
			s.markStatusUntrusted("updater status could not be read")
		}
		return
	}
	var status control.AgentStatus
	if json.Unmarshal(data, &status) != nil {
		s.markStatusUntrusted("updater status is invalid")
		return
	}
	if status.SchemaVersion > control.AgentStatusSchemaVersion {
		s.markStatusUntrusted("updater status schema is newer than this binary")
		return
	}
	if status.SchemaVersion == 0 {
		status.SchemaVersion = control.AgentStatusSchemaVersion
	}
	if status.State == "" {
		status.State = control.HostStateIdle
	}
	if !isKnownHostState(status.State) {
		s.markStatusUntrusted("updater status has an unknown state")
		return
	}
	if status.MinimumCompatibleVersion != "" {
		if _, err := control.ParseVersion(status.MinimumCompatibleVersion); err != nil {
			s.markStatusUntrusted("updater status has an invalid compatibility floor")
			return
		}
	}
	status.ProtocolVersion = control.AgentProtocolVersion
	status.JobSafetyVersion = control.AgentJobSafetyVersion
	status.Available = true
	status.StagedUpdate = true
	if control.IsHostInProgressState(status.State) {
		previousState := status.State
		status.State = control.HostStateFailed
		if status.BackupPath != "" || previousState == control.HostStateRecreating ||
			previousState == control.HostStateChecking || previousState == control.HostStateRollingBack ||
			previousState == control.HostStateRecovering {
			status.State = control.HostStateInterrupted
		}
		status.Error = updaterRestartedDuringOperation
		status.RecoveryReason = "restart_during_" + previousState
		status.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		if status.Revision < ^uint64(0) {
			status.Revision++
		}
		status.LastTransitionAt = time.Now().UTC().Format(time.RFC3339)
		s.status = status
		if err := s.persistStatusLocked(); err != nil {
			s.status.Error = "updater restarted during an active operation; status could not be persisted"
		}
		return
	}
	s.status = status
}

func (s *Service) persistStatusLocked() error {
	if strings.TrimSpace(s.config.StatusFile) == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.config.StatusFile), 0o700); err != nil {
		return fmt.Errorf("create updater status directory: %w", err)
	}
	s.status.SchemaVersion = control.AgentStatusSchemaVersion
	data, err := json.MarshalIndent(s.status, "", "  ")
	if err != nil {
		return fmt.Errorf("encode updater status: %w", err)
	}
	if err := writeEnvFileAtomic(s.config.StatusFile, 0o600, append(data, '\n')); err != nil {
		return fmt.Errorf("write updater status: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
