package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

const AgentProtocolVersion = 3
const AgentJobSafetyVersion = 1
const maxAgentResponseBytes = 1 << 20
const AgentStatusSchemaVersion = 2

const (
	RecoveryActionRetryRollback = "retry_rollback"
	RecoveryActionMarkFailed    = "mark_failed"
)

type PrepareRequest struct {
	CurrentVersion                 string `json:"current_version"`
	TargetVersion                  string `json:"target_version"`
	Source                         string `json:"source,omitempty"`
	HostBinaryDigest               string `json:"host_binary_digest,omitempty"`
	TargetMinimumCompatibleVersion string `json:"target_minimum_compatible_version,omitempty"`
}

type ApplyRequest struct {
	CurrentVersion   string `json:"current_version"`
	TargetVersion    string `json:"target_version"`
	BackupPath       string `json:"backup_path"`
	BackupHash       string `json:"backup_hash,omitempty"`
	ArtifactDigest   string `json:"artifact_digest,omitempty"`
	HostBinaryDigest string `json:"host_binary_digest,omitempty"`
	Source           string `json:"source,omitempty"`
	SkipPull         bool   `json:"skip_pull,omitempty"`
	// MinimumCompatibleVersion is declared by the target release. Once an
	// update succeeds, older rollback targets below this floor are forbidden.
	MinimumCompatibleVersion string `json:"minimum_compatible_version,omitempty"`
	// FencingToken is assigned by the host service from its persisted status.
	FencingToken uint64 `json:"fencing_token,omitempty"`
	// AllowDowngrade is set only by the console rollback flow after it has
	// verified the target against the exposed rollback list. Normal updates and
	// prepared refreshes must never silently install an older build.
	AllowDowngrade bool `json:"allow_downgrade,omitempty"`
}

// RecoveryRequest is the authenticated operator recovery operation accepted by
// the host updater. Snapshot fields are filled by the service from its
// persisted status and are never trusted from the HTTP client.
type RecoveryRequest struct {
	Action  string `json:"action"`
	Confirm bool   `json:"confirm,omitempty"`

	JobID                    string              `json:"-"`
	Source                   string              `json:"-"`
	CurrentVersion           string              `json:"-"`
	TargetVersion            string              `json:"-"`
	BackupPath               string              `json:"-"`
	BackupHash               string              `json:"-"`
	ArtifactDigest           string              `json:"-"`
	ServiceInstanceID        string              `json:"-"`
	PreviousVersion          string              `json:"-"`
	PreviousImageID          string              `json:"-"`
	RollbackImage            string              `json:"-"`
	TargetImage              string              `json:"-"`
	HostBinaryDigest         string              `json:"-"`
	PreviousHostBinaryDigest string              `json:"-"`
	DataMountIdentity        string              `json:"-"`
	PreviousNetworks         map[string][]string `json:"-"`
	MinimumCompatibleVersion string              `json:"-"`
	FencingToken             uint64              `json:"-"`
}

type ApplyResponse struct {
	JobID string `json:"job_id"`
}

type AgentStatus struct {
	ProtocolVersion                int                 `json:"protocol_version"`
	Available                      bool                `json:"available"`
	StagedUpdate                   bool                `json:"staged_update"`
	Version                        string              `json:"version,omitempty"`
	State                          string              `json:"state"`
	JobID                          string              `json:"job_id,omitempty"`
	CurrentVersion                 string              `json:"current_version,omitempty"`
	TargetVersion                  string              `json:"target_version,omitempty"`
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
	JobSafetyVersion               int                 `json:"job_safety_version,omitempty"`
	SchemaVersion                  int                 `json:"schema_version,omitempty"`
	Revision                       uint64              `json:"revision,omitempty"`
	FencingToken                   uint64              `json:"fencing_token,omitempty"`
	RecoveryReason                 string              `json:"recovery_reason,omitempty"`
	LastTransitionAt               string              `json:"last_transition_at,omitempty"`
	Error                          string              `json:"error,omitempty"`
	StartedAt                      string              `json:"started_at,omitempty"`
	FinishedAt                     string              `json:"finished_at,omitempty"`
	Source                         string              `json:"source,omitempty"`
	GitHubRepository               string              `json:"github_repository,omitempty"`
	ImageRepository                string              `json:"image_repository,omitempty"`
	SourceConfigurable             bool                `json:"source_configurable,omitempty"`
	// SameVersionRefresh means this updater can safely replace a fixed-version
	// tag with a different build. Older daemons reject equal versions.
	SameVersionRefresh bool `json:"same_version_refresh,omitempty"`
	// AllowDowngrade means the host updater accepts an explicit rollback
	// request after the console has checked its allowlist. Older daemons reject
	// the field entirely, so callers must gate on this capability.
	AllowDowngrade bool `json:"allow_downgrade,omitempty"`
}

type Agent interface {
	Status(context.Context) (AgentStatus, error)
	Apply(context.Context, ApplyRequest) (ApplyResponse, error)
}

// RecoveryAgent is implemented by host updaters that expose authenticated
// operator recovery for unknown, interrupted, and rollback-failure states.
type RecoveryAgent interface {
	Recover(context.Context, RecoveryRequest) (AgentStatus, error)
}

// SourceUpdater is implemented by updater daemons that support a persisted,
// allowlisted release source selection. Older daemons simply do not satisfy
// this interface, so callers can keep the source picker disabled.
type SourceUpdater interface {
	SetSource(context.Context, string) (AgentStatus, error)
}

type PreparedAgent interface {
	Prepare(context.Context, PrepareRequest) (ApplyResponse, error)
	ApplyPrepared(context.Context, ApplyRequest) (ApplyResponse, error)
	Cancel(context.Context) error
}

type AgentClient struct {
	baseURL string
	token   string
	label   string
	client  *http.Client
}

func NewUnixAgentClient(socketPath string) *AgentClient {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}
	return &AgentClient{
		baseURL: "http://unix",
		label:   "socket " + socketPath,
		client:  &http.Client{Transport: transport, Timeout: 8 * time.Second},
	}
}

func NewHTTPAgentClient(baseURL, token string) *AgentClient {
	// The update agent usually listens on the Docker host (host.docker.internal),
	// which is private/loopback, so keep the shared transport and no-redirect
	// rule without the public-IP dial pin.
	client := providers.NewHTTPClientWithRedirect(8*time.Second, func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	})
	return &AgentClient{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		label:   strings.TrimSpace(baseURL),
		client:  client,
	}
}

func (c *AgentClient) Status(ctx context.Context) (AgentStatus, error) {
	var status AgentStatus
	if err := c.doJSON(ctx, http.MethodGet, "/v1/status", nil, &status); err != nil {
		return AgentStatus{Available: false, State: "unavailable", Error: err.Error()}, err
	}
	status.Available = true
	status.SourceConfigurable = status.SourceConfigurable || status.ProtocolVersion >= 3
	if status.ProtocolVersion != 0 && (status.ProtocolVersion < 1 || status.ProtocolVersion > AgentProtocolVersion) {
		return AgentStatus{Available: false, State: "unavailable", Error: fmt.Sprintf("unsupported updater protocol %d", status.ProtocolVersion)}, fmt.Errorf("unsupported updater protocol %d", status.ProtocolVersion)
	}
	return status, nil
}

func (c *AgentClient) SetSource(ctx context.Context, source string) (AgentStatus, error) {
	var status AgentStatus
	if err := c.doJSON(ctx, http.MethodPut, "/v1/source", map[string]any{"source": source}, &status); err != nil {
		return AgentStatus{}, err
	}
	status.Available = true
	status.SourceConfigurable = true
	return status, nil
}

func (c *AgentClient) Apply(ctx context.Context, request ApplyRequest) (ApplyResponse, error) {
	var response ApplyResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/update", request, &response); err != nil {
		return ApplyResponse{}, err
	}
	if strings.TrimSpace(response.JobID) == "" {
		return ApplyResponse{}, fmt.Errorf("updater returned empty job id")
	}
	return response, nil
}

func (c *AgentClient) ApplyPrepared(ctx context.Context, request ApplyRequest) (ApplyResponse, error) {
	var response ApplyResponse
	request.SkipPull = true
	if err := c.doJSON(ctx, http.MethodPost, "/v1/apply", request, &response); err != nil {
		return ApplyResponse{}, err
	}
	if strings.TrimSpace(response.JobID) == "" {
		return ApplyResponse{}, fmt.Errorf("updater returned empty job id")
	}
	return response, nil
}

func (c *AgentClient) Prepare(ctx context.Context, request PrepareRequest) (ApplyResponse, error) {
	var response ApplyResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/prepare", request, &response); err != nil {
		return ApplyResponse{}, err
	}
	if strings.TrimSpace(response.JobID) == "" {
		return ApplyResponse{}, fmt.Errorf("updater returned empty job id")
	}
	return response, nil
}

func (c *AgentClient) Cancel(ctx context.Context) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/cancel", map[string]any{}, nil)
}

func (c *AgentClient) Recover(ctx context.Context, request RecoveryRequest) (AgentStatus, error) {
	var status AgentStatus
	if err := c.doJSON(ctx, http.MethodPost, "/v1/recover", request, &status); err != nil {
		return AgentStatus{}, err
	}
	status.Available = true
	return status, nil
}

func (c *AgentClient) doJSON(ctx context.Context, method, path string, input, output any) error {
	var bodyReader *strings.Reader
	if input == nil {
		bodyReader = strings.NewReader("")
	} else {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		bodyReader = strings.NewReader(string(data))
	}
	if c.baseURL == "" {
		return fmt.Errorf("updater endpoint required")
	}
	parsed, err := url.Parse(c.baseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
		return fmt.Errorf("updater endpoint must be an http(s) URL without credentials")
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return err
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("connect updater %s: %w", c.label, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var failure struct {
			Error string `json:"error"`
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = json.Unmarshal(raw, &failure)
		if failure.Error == "" {
			failure.Error = resp.Status
		}
		return fmt.Errorf("updater: %s", failure.Error)
	}
	if output != nil {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAgentResponseBytes+1))
		if err != nil {
			return fmt.Errorf("read updater response: %w", err)
		}
		if len(raw) > maxAgentResponseBytes {
			return fmt.Errorf("updater response exceeds %d bytes", maxAgentResponseBytes)
		}
		if err := json.Unmarshal(raw, output); err != nil {
			return fmt.Errorf("decode updater response: %w", err)
		}
	}
	return nil
}
