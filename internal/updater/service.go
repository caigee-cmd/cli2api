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
	config  Config
	applier applier
	source  string
	mu      sync.Mutex
	status  control.AgentStatus
	cancel  context.CancelFunc
}

var backupNamePattern = regexp.MustCompile(`^qoder-[0-9]{8}T[0-9]{6}\.[0-9]{9}Z\.db$`)

func NewService(config Config, applier applier) *Service {
	source := control.UpdateSourceUpstream
	if normalized, err := control.NormalizeUpdateSource(config.Source); err == nil {
		source = normalized
	}
	service := &Service{
		config: config, applier: applier, source: source,
		status: control.AgentStatus{ProtocolVersion: control.AgentProtocolVersion, Available: true, StagedUpdate: true, State: "idle", Source: source},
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
	status.ProtocolVersion = control.AgentProtocolVersion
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
	s.startApply(w, request, false)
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
	s.status = control.AgentStatus{ProtocolVersion: control.AgentProtocolVersion, Available: true, StagedUpdate: true, State: "queued", JobID: jobID, CurrentVersion: request.CurrentVersion, TargetVersion: request.TargetVersion, Source: request.Source, StartedAt: now}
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
	go s.runPrepare(ctx, worker, jobID, request)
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
	previousStatus := s.status
	previousCancel := s.cancel
	s.status = withSourceInfo(control.AgentStatus{ProtocolVersion: control.AgentProtocolVersion, Available: true, StagedUpdate: true, State: "idle", Source: s.source, FinishedAt: time.Now().UTC().Format(time.RFC3339)}, s.source)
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
	s.startApply(w, request, true)
}

func (s *Service) startApply(w http.ResponseWriter, request ApplyRequest, requireReady bool) {
	s.mu.Lock()
	if requireReady {
		if s.status.State != "ready_to_apply" || s.status.TargetVersion != request.TargetVersion || s.status.CurrentVersion != request.CurrentVersion || (s.status.Source != "" && s.status.Source != request.Source) {
			s.mu.Unlock()
			writeError(w, http.StatusConflict, "target image is not prepared")
			return
		}
	} else if isActiveState(s.status.State) || s.status.State == "ready_to_apply" {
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
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	previousStatus := s.status
	s.status = control.AgentStatus{
		ProtocolVersion: control.AgentProtocolVersion,
		Available:       true, StagedUpdate: true, State: "queued", JobID: jobID,
		CurrentVersion: request.CurrentVersion, TargetVersion: request.TargetVersion, Source: request.Source,
		BackupPath: request.BackupPath, StartedAt: now,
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
	go s.run(ctx, jobID, request)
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
		stillCurrent := s.status.JobID == jobID && s.status.State != "idle"
		s.mu.Unlock()
		if stillCurrent {
			if err := s.updateState(jobID, "failed", "update preparation timed out", true); err != nil {
				s.setUnpersistedState(jobID, "failed", "could not persist updater status", true)
			}
		}
	}
	select {
	case <-ctx.Done():
		failTimeout()
		return
	case <-time.After(250 * time.Millisecond):
	}
	var progressMu sync.Mutex
	var progressErr error
	err := worker.Prepare(ctx, jobID, request, func(state string) {
		progressMu.Lock()
		defer progressMu.Unlock()
		if progressErr != nil {
			return
		}
		if err := s.updateState(jobID, state, "", false); err != nil {
			progressErr = err
			s.cancelJob(jobID)
		}
	})
	progressMu.Lock()
	statusErr := progressErr
	progressMu.Unlock()
	if statusErr != nil {
		s.setUnpersistedState(jobID, "failed", "could not persist updater status", true)
		return
	}
	if ctx.Err() != nil {
		failTimeout()
		return
	}
	if err != nil {
		if statusErr := s.updateState(jobID, "failed", err.Error(), true); statusErr != nil {
			s.setUnpersistedState(jobID, "failed", "could not persist updater status", true)
		}
		return
	}
	if statusErr := s.updateState(jobID, "ready_to_apply", "", false); statusErr != nil {
		s.setUnpersistedState(jobID, "failed", "could not persist updater status", true)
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
	timer := time.NewTimer(1500 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}
	var progressMu sync.Mutex
	var progressErr error
	applyStarted := false
	rolledBack, err := s.applier.Apply(ctx, jobID, request, func(state string) {
		progressMu.Lock()
		defer progressMu.Unlock()
		if state == "recreating" {
			applyStarted = true
		}
		if progressErr != nil {
			return
		}
		if err := s.updateState(jobID, state, "", false); err != nil {
			progressErr = err
			s.setUnpersistedState(jobID, "interrupted", "could not persist updater status", false)
			s.cancelJob(jobID)
		}
	})
	progressMu.Lock()
	statusErr := progressErr
	started := applyStarted
	progressMu.Unlock()
	if statusErr != nil {
		state := "interrupted"
		if rolledBack {
			state = "rolled_back"
		}
		s.setUnpersistedState(jobID, state, "could not persist updater status", rolledBack)
		return
	}
	if err == nil {
		if err := s.updateState(jobID, "succeeded", "", true); err != nil {
			s.setUnpersistedState(jobID, "interrupted", "could not persist updater status", false)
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
	state := "failed"
	if rolledBack {
		state = "rolled_back"
	} else if started {
		// Once the container was recreated, a failed rollback leaves the data
		// plane unproven. Keep the updater fail-closed instead of reporting a
		// terminal failure that would let the coordinator reopen traffic.
		state = "interrupted"
	}
	if statusErr := s.updateState(jobID, state, err.Error(), true); statusErr != nil {
		unpersistedState := "interrupted"
		if rolledBack {
			unpersistedState = "rolled_back"
		}
		s.setUnpersistedState(jobID, unpersistedState, "could not persist updater status", rolledBack)
	}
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
	switch state {
	case "succeeded", "failed", "rolled_back":
		return true
	default:
		return false
	}
}
func (s *Service) updateState(jobID, state, message string, finished bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status.JobID != jobID {
		return nil
	}
	// A late worker callback after timeout/cancel must not resurrect a job
	// from a terminal state or move it back to an in-progress phase.
	if terminalUpdateState(s.status.State) {
		return nil
	}
	previous := s.status
	s.status.State = state
	s.status.Error = message
	if finished {
		s.status.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	}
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
	return nil
}

func isActiveState(state string) bool {
	switch state {
	case "queued", "preparing", "pulling", "host_binary", "image_ready", "recreating", "checking", "rolling_back", "interrupted", "unknown":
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

func (s *Service) loadStatus() {
	if strings.TrimSpace(s.config.StatusFile) == "" {
		return
	}
	data, err := os.ReadFile(s.config.StatusFile)
	if err != nil {
		if !os.IsNotExist(err) {
			s.status.State = "unknown"
			s.status.Error = "updater status could not be read"
		}
		return
	}
	var status control.AgentStatus
	if json.Unmarshal(data, &status) != nil {
		s.status.State = "unknown"
		s.status.Error = "updater status is invalid"
		return
	}
	status.ProtocolVersion = control.AgentProtocolVersion
	status.Available = true
	status.StagedUpdate = true
	if isActiveState(status.State) {
		status.State = "failed"
		if status.BackupPath != "" {
			status.State = "interrupted"
		}
		status.Error = "updater restarted during an active operation"
		status.FinishedAt = time.Now().UTC().Format(time.RFC3339)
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
