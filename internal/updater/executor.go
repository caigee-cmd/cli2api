package updater

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
	control "github.com/caigee-cmd/cli2api/internal/update"
)

type ExecutorConfig struct {
	ComposeFile     string
	EnvFile         string
	ServiceName     string
	ContainerName   string
	ImageRepository string
	HealthURL       string
	HealthTimeout   time.Duration
	HostBinaryPath  string
	GitHubRepo      string
	Source          string
	GitHubToken     string
	RestartCommand  []string
}

type Executor struct {
	config   ExecutorConfig
	runner   commandRunner
	client   *http.Client
	download *http.Client
	fetch    func(context.Context, string, string) ([]byte, error)
	assetURL func(string, string, string) string

	// Test seams. Production paths use the defaults implemented below.
	verifyBackup          func(context.Context, dataMount, string, string, string) (string, error)
	verifyRestoredSQLite  func(context.Context, dataMount, string, string, string) (control.BackupVerification, error)
	copyFromContainerFile func(context.Context, dataMount, string, string, string) (string, func(), error)
	readBackupMigration   func(context.Context, string) (control.CredentialMigrationState, error)
}

type commandRunner interface {
	Run(context.Context, string, ...string) ([]byte, error)
}

type execCommandRunner struct{}

func (execCommandRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return output, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return output, nil
}

type containerInspect struct {
	ID     string `json:"Id"`
	Image  string `json:"Image"`
	Mounts []struct {
		Type        string `json:"Type"`
		Name        string `json:"Name"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
	} `json:"Mounts"`
	NetworkSettings struct {
		Networks map[string]struct {
			Aliases []string `json:"Aliases"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

type dataMount struct {
	Type   string
	Name   string
	Source string
}

func newDownloadHTTPClient() *http.Client {
	// Asset downloads 302 to objects.githubusercontent.com; follow redirects
	// but validate every redirect target against the trusted GitHub release
	// hosts, strip Authorization off api.github.com, and pin public-IP dials.
	return providers.ApplyCloudDialGuard(providers.NewHTTPClientWithRedirect(10*time.Minute, func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("too many download redirects")
		}
		if req == nil || req.URL == nil {
			return fmt.Errorf("invalid download redirect")
		}
		if err := validateHostBinaryURL(req.URL.String()); err != nil {
			return err
		}
		if !isTrustedGitHubAPIHost(req.URL) {
			req.Header.Del("Authorization")
		}
		return nil
	}))
}

func NewExecutor(config ExecutorConfig) *Executor {
	if config.ServiceName == "" {
		config.ServiceName = "qoder-api-proxy"
	}
	if config.ContainerName == "" {
		config.ContainerName = "qoder-api-proxy"
	}
	if config.ImageRepository == "" {
		config.ImageRepository = "ghcr.io/caigee-cmd/cli2api"
	}
	if config.HealthURL == "" {
		config.HealthURL = "http://127.0.0.1:3010/ready"
	}
	config.HealthURL = readinessURL(config.HealthURL)
	if config.HealthTimeout <= 0 {
		config.HealthTimeout = 120 * time.Second
	}
	if strings.TrimSpace(config.GitHubRepo) == "" {
		config.GitHubRepo = "caigee-cmd/cli2api"
	}
	if strings.TrimSpace(config.Source) == "" {
		config.Source = control.UpdateSourceUpstream
	}
	return &Executor{
		config: config,
		runner: execCommandRunner{},
		// Health checks dial the local container/loopback endpoint, so this
		// client refuses redirects but is intentionally not public-IP pinned.
		client: providers.NewHTTPClientWithRedirect(3*time.Second, func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}),
		// Asset downloads 302 to objects.githubusercontent.com; follow redirects
		// but strip Authorization off api.github.com and pin public-IP dials.
		download: newDownloadHTTPClient(),
	}
}

func (e *Executor) repositoryForSource(source string) (string, string, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		source = e.config.Source
	}
	info, err := control.UpdateSourceInfoFor(source)
	if err != nil {
		return "", "", err
	}
	imageRepository := info.ImageRepository
	githubRepository := info.GitHubRepository
	upstream, _ := control.UpdateSourceInfoFor(control.UpdateSourceUpstream)
	fork, _ := control.UpdateSourceInfoFor(control.UpdateSourceFork)
	// Explicit repository flags are retained as a downstream mirror override.
	// The two built-in source repositories are not overrides, so the console can
	// switch between them without being pinned by the installer's initial choice.
	if strings.TrimSpace(e.config.ImageRepository) != "" && e.config.ImageRepository != upstream.ImageRepository && e.config.ImageRepository != fork.ImageRepository {
		imageRepository = e.config.ImageRepository
	}
	if strings.TrimSpace(e.config.GitHubRepo) != "" && e.config.GitHubRepo != upstream.GitHubRepository && e.config.GitHubRepo != fork.GitHubRepository {
		githubRepository = e.config.GitHubRepo
	}
	return imageRepository, githubRepository, nil
}

func isTrustedGitHubAPIHost(value *url.URL) bool {
	return value != nil && value.Scheme == "https" && value.User == nil && strings.EqualFold(value.Host, "api.github.com")
}

func (e *Executor) Prepare(ctx context.Context, _ string, request control.PrepareRequest, progress func(string)) error {
	if err := e.validateConfig(); err != nil {
		return err
	}
	if _, err := control.ParseVersion(request.CurrentVersion); err != nil {
		return fmt.Errorf("invalid current version")
	}
	if _, err := control.ParseVersion(request.TargetVersion); err != nil {
		return fmt.Errorf("invalid target version")
	}
	imageRepository, githubRepository, err := e.repositoryForSource(request.Source)
	if err != nil {
		return err
	}
	targetImage := imageRepository + ":" + request.TargetVersion
	progress(control.HostStatePulling)
	if _, err := e.runner.Run(ctx, "docker", "pull", targetImage); err != nil {
		return fmt.Errorf("pull target image: %w", err)
	}
	prepareCtx := withExpectedHostBinaryDigest(ctx, request.HostBinaryDigest)
	if err := e.stageHostBinaryFromRepo(prepareCtx, githubRepository, request.TargetVersion, progress); err != nil {
		log.Printf("host updater asset unavailable during prepare; will use the verified image copy: %v", err)
	} else if err := e.verifyStagedHostBinary(request.HostBinaryDigest); err != nil {
		return err
	}
	return nil
}

func (e *Executor) Apply(ctx context.Context, _ string, request ApplyRequest, progress func(string)) (bool, error) {
	if err := e.validateConfig(); err != nil {
		return false, err
	}
	if _, err := control.ParseVersion(request.CurrentVersion); err != nil {
		return false, fmt.Errorf("invalid current version")
	}
	if _, err := control.ParseVersion(request.TargetVersion); err != nil {
		return false, fmt.Errorf("invalid target version")
	}
	before, err := e.inspectContainer(ctx)
	if err != nil {
		return false, err
	}
	mount, err := findDataMount(before)
	if err != nil {
		return false, err
	}
	_, envMode, err := readEnvFile(e.config.EnvFile)
	if err != nil {
		return false, err
	}
	previousHostDigest, err := hostBinaryDigestIfPresent(e.config.HostBinaryPath)
	if err != nil {
		return false, fmt.Errorf("hash current host updater: %w", err)
	}

	imageRepository, githubRepository, err := e.repositoryForSource(request.Source)
	if err != nil {
		return false, err
	}
	currentImage := imageRepository + ":" + request.CurrentVersion
	targetImage := imageRepository + ":" + request.TargetVersion
	progress(control.HostStatePreparing)
	rollbackImage, err := e.preserveCurrentImage(ctx, imageRepository, before.Image, currentImage, targetImage)
	if err != nil {
		return false, err
	}
	backupHash, err := e.verifyBackupArtifact(ctx, mount, rollbackImage, request.BackupPath, request.BackupHash, request.CurrentVersion, request.MinimumCompatibleVersion)
	if err != nil {
		return false, err
	}

	control.ReportJobMetadata(ctx, control.JobMetadata{
		BackupHash: backupHash, PreviousVersion: request.CurrentVersion, PreviousImageID: before.Image,
		RollbackImage: rollbackImage, TargetImage: targetImage, DataMountIdentity: mountIdentity(mount),
		ServiceInstanceID: before.ID, PreviousNetworks: networksFromInspect(before),
		PreviousHostBinaryDigest: previousHostDigest,
	})
	if request.SkipPull {
		progress(control.HostStateImageReady)
		if _, err := e.runner.Run(ctx, "docker", "image", "inspect", targetImage); err != nil {
			return false, fmt.Errorf("prepared image is unavailable: %w", err)
		}
	} else {
		progress(control.HostStatePulling)
		if _, err := e.runner.Run(ctx, "docker", "pull", targetImage); err != nil {
			return false, err
		}
	}
	// The release-host asset is an optimization for updating the host daemon
	// before the container is recreated. A transient GitHub download failure
	// must not invalidate an otherwise prepared and verified image; Apply can
	// copy the same updater binary from the recreated container instead.
	downloadCtx := withExpectedHostBinaryDigest(ctx, request.HostBinaryDigest)
	if err := e.stageHostBinaryFromRepo(downloadCtx, githubRepository, request.TargetVersion, progress); err != nil {
		log.Printf("host updater asset unavailable during apply; will use the verified image copy: %v", err)
	} else if err := e.verifyStagedHostBinary(request.HostBinaryDigest); err != nil {
		return false, err
	}
	targetImageID, err := e.inspectImageID(ctx, targetImage)
	if err != nil {
		return false, err
	}
	if request.ArtifactDigest != "" {
		expected, err := control.ValidateSHA256(request.ArtifactDigest)
		if err != nil {
			return false, fmt.Errorf("invalid artifact digest: %w", err)
		}
		actual, err := control.ValidateSHA256(targetImageID)
		if err != nil || actual != expected {
			return false, fmt.Errorf("target image digest mismatch: got %s, want %s", targetImageID, expected)
		}
	}
	control.ReportJobMetadata(ctx, control.JobMetadata{ArtifactDigest: targetImageID, TargetImage: targetImage})
	if currentImage == targetImage && targetImageID == before.Image {
		return false, fmt.Errorf("fixed-version release does not contain a newer image")
	}
	if err := setEnvValueAtomic(e.config.EnvFile, envMode, "CLI2API_IMAGE", targetImage); err != nil {
		return false, err
	}

	progress(control.HostStateRecreating)
	if err := e.compose(ctx, "up", "-d", "--no-deps", "--force-recreate", e.config.ServiceName); err != nil {
		return e.rollback(request, before, mount, rollbackImage, currentImage, targetImage, targetImageID, backupHash, previousHostDigest, envMode, err, progress)
	}
	after, err := e.inspectContainer(ctx)
	if err != nil {
		return e.rollback(request, before, mount, rollbackImage, currentImage, targetImage, targetImageID, backupHash, previousHostDigest, envMode, err, progress)
	}
	if after.Image != targetImageID {
		return e.rollback(request, before, mount, rollbackImage, currentImage, targetImage, targetImageID, backupHash, previousHostDigest, envMode,
			fmt.Errorf("recreated container uses image %s, want %s", after.Image, targetImageID), progress)
	}
	if strings.TrimSpace(after.ID) == "" {
		return e.rollback(request, before, mount, rollbackImage, currentImage, targetImage, targetImageID, backupHash, previousHostDigest, envMode,
			fmt.Errorf("recreated container has no service instance id"), progress)
	}
	if err := e.restoreNetworks(ctx, before, after); err != nil {
		return e.rollback(request, before, mount, rollbackImage, currentImage, targetImage, targetImageID, backupHash, previousHostDigest, envMode, err, progress)
	}
	progress(control.HostStateChecking)
	if err := e.waitForVersion(ctx, request.TargetVersion); err != nil {
		return e.rollback(request, before, mount, rollbackImage, currentImage, targetImage, targetImageID, backupHash, previousHostDigest, envMode, err, progress)
	}
	afterMount, err := findDataMount(after)
	if err != nil || mountIdentity(afterMount) != mountIdentity(mount) {
		if err == nil {
			err = fmt.Errorf("/data mount changed during update")
		}
		return e.rollback(request, before, mount, rollbackImage, currentImage, targetImage, targetImageID, backupHash, previousHostDigest, envMode, err, progress)
	}
	control.ReportJobMetadata(ctx, control.JobMetadata{ServiceInstanceID: after.ID, DataMountIdentity: mountIdentity(afterMount)})
	if hostPath := strings.TrimSpace(e.config.HostBinaryPath); hostPath != "" {
		if _, statErr := os.Stat(hostPath + ".new"); os.IsNotExist(statErr) {
			if err := e.refreshStagedHostBinaryFromContainer(ctx); err != nil {
				return e.rollback(request, before, mount, rollbackImage, currentImage, targetImage, targetImageID, backupHash, previousHostDigest, envMode, fmt.Errorf("copy host updater from container: %w", err), progress)
			}
		} else if statErr != nil {
			return e.rollback(request, before, mount, rollbackImage, currentImage, targetImage, targetImageID, backupHash, previousHostDigest, envMode, fmt.Errorf("inspect staged host updater: %w", statErr), progress)
		}
	}
	if err := e.verifyStagedHostBinary(request.HostBinaryDigest); err != nil {
		return e.rollback(request, before, mount, rollbackImage, currentImage, targetImage, targetImageID, backupHash, previousHostDigest, envMode, err, progress)
	}
	if err := e.CommitHostBinary(); err != nil {
		return e.rollback(request, before, mount, rollbackImage, currentImage, targetImage, targetImageID, backupHash, previousHostDigest, envMode, err, progress)
	}
	e.clearHostBinaryBackup()
	if rollbackImage != targetImage {
		_, _ = e.runner.Run(ctx, "docker", "image", "rm", rollbackImage)
	}
	return false, nil
}
func (e *Executor) preserveCurrentImage(ctx context.Context, imageRepository, imageID, currentImage, targetImage string) (string, error) {
	rollbackImage := currentImage
	if currentImage == targetImage {
		digest := strings.TrimPrefix(strings.TrimSpace(imageID), "sha256:")
		if len(digest) > 12 {
			digest = digest[:12]
		}
		rollbackImage = imageRepository + ":rollback-" + digest
	}
	if _, err := e.runner.Run(ctx, "docker", "image", "tag", imageID, rollbackImage); err != nil {
		return "", fmt.Errorf("preserve current image: %w", err)
	}
	return rollbackImage, nil
}

func (e *Executor) inspectImageID(ctx context.Context, image string) (string, error) {
	output, err := e.runner.Run(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", image)
	if err != nil {
		return "", fmt.Errorf("inspect target image: %w", err)
	}
	id := strings.TrimSpace(string(output))
	if id == "" {
		return "", fmt.Errorf("inspect target image: empty image id")
	}
	return id, nil
}

func (e *Executor) rollback(request ApplyRequest, before containerInspect, mount dataMount, rollbackImage, canonicalCurrentImage, targetImage, targetImageID, backupHash, previousHostDigest string, envMode os.FileMode, cause error, progress func(string)) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	progress(control.HostStateRollingBack)
	e.discardStagedHostBinary()
	verifiedHash, err := e.verifyBackupArtifact(ctx, mount, rollbackImage, request.BackupPath, backupHash, request.CurrentVersion, request.MinimumCompatibleVersion)
	if err != nil {
		return false, rollbackFailed(cause, err)
	}
	if backupHash == "" {
		backupHash = verifiedHash
	}
	if err := e.compose(ctx, "stop", e.config.ServiceName); err != nil {
		return false, rollbackFailed(cause, err)
	}
	if err := setEnvValueAtomic(e.config.EnvFile, envMode, "CLI2API_IMAGE", rollbackImage); err != nil {
		return false, rollbackFailed(cause, err)
	}
	if err := e.restoreSQLite(ctx, mount, rollbackImage, request.BackupPath); err != nil {
		return false, rollbackFailed(cause, err)
	}
	if _, err := e.verifyRestoredSQLiteArtifact(ctx, mount, rollbackImage, e.config.ContainerName, backupHash); err != nil {
		return false, rollbackFailed(cause, err)
	}
	if _, err := e.restoreHostBinary(previousHostDigest); err != nil {
		return false, rollbackFailed(cause, err)
	}
	if err := e.verifyHostBinaryDigest(previousHostDigest); err != nil {
		return false, rollbackFailed(cause, err)
	}
	if err := e.compose(ctx, "up", "-d", "--no-deps", "--force-recreate", e.config.ServiceName); err != nil {
		return false, rollbackFailed(cause, err)
	}
	after, err := e.inspectContainer(ctx)
	if err != nil {
		return false, rollbackFailed(cause, err)
	}
	if after.Image != before.Image {
		return false, rollbackFailed(cause, fmt.Errorf("rolled-back container uses image %s, want %s", after.Image, before.Image))
	}
	if strings.TrimSpace(after.ID) == "" {
		return false, rollbackFailed(cause, fmt.Errorf("rolled-back container has no service instance id"))
	}
	if err := e.restoreNetworks(ctx, before, after); err != nil {
		return false, rollbackFailed(cause, err)
	}
	if err := e.waitForVersion(ctx, request.CurrentVersion); err != nil {
		return false, rollbackFailed(cause, err)
	}
	afterMount, err := findDataMount(after)
	if err != nil || mountIdentity(afterMount) != mountIdentity(mount) {
		if err == nil {
			err = fmt.Errorf("/data mount changed during rollback")
		}
		return false, rollbackFailed(cause, err)
	}
	control.ReportJobMetadata(ctx, control.JobMetadata{ServiceInstanceID: after.ID, DataMountIdentity: mountIdentity(afterMount), BackupHash: backupHash})
	if rollbackImage != canonicalCurrentImage {
		if _, err := e.runner.Run(ctx, "docker", "image", "tag", before.Image, canonicalCurrentImage); err != nil {
			return false, rollbackFailed(cause, fmt.Errorf("restore current image tag: %w", err))
		}
		if err := setEnvValueAtomic(e.config.EnvFile, envMode, "CLI2API_IMAGE", canonicalCurrentImage); err != nil {
			return false, rollbackFailed(cause, err)
		}
		_, _ = e.runner.Run(ctx, "docker", "image", "rm", rollbackImage)
	}
	if strings.TrimSpace(targetImageID) != "" && targetImageID != before.Image {
		if targetImage != canonicalCurrentImage {
			_, _ = e.runner.Run(ctx, "docker", "image", "rm", targetImage)
		} else {
			_, _ = e.runner.Run(ctx, "docker", "image", "rm", targetImageID)
		}
	}
	return true, fmt.Errorf("update failed and was rolled back: %w", cause)
}

// Recover performs an authenticated operator recovery from persisted rollback
// metadata. It restores the previous image, SQLite snapshot, and updater
// binary, then verifies version, readiness, database readability, and mount
// identity before reporting rolled_back.
func (e *Executor) Recover(ctx context.Context, _ string, request control.RecoveryRequest, progress func(string)) (string, error) {
	if request.Action != control.RecoveryActionRetryRollback {
		return "", fmt.Errorf("unsupported recovery action %q", request.Action)
	}
	if err := e.validateConfig(); err != nil {
		return "", err
	}
	if request.BackupPath == "" || request.RollbackImage == "" || request.PreviousVersion == "" || request.PreviousImageID == "" {
		return "", fmt.Errorf("rollback snapshot is incomplete")
	}
	current, err := e.inspectContainer(ctx)
	if err != nil {
		return "", err
	}
	mount, err := findDataMount(current)
	if err != nil {
		return "", err
	}
	if request.DataMountIdentity != "" && mountIdentity(mount) != request.DataMountIdentity {
		return "", fmt.Errorf("data mount identity changed: got %s, want %s", mountIdentity(mount), request.DataMountIdentity)
	}
	_, envMode, err := readEnvFile(e.config.EnvFile)
	if err != nil {
		return "", err
	}
	backupHash, err := e.verifyBackupArtifact(ctx, mount, request.RollbackImage, request.BackupPath, request.BackupHash, request.PreviousVersion, request.MinimumCompatibleVersion)
	if err != nil {
		return "", err
	}

	if request.BackupHash == "" {
		request.BackupHash = backupHash
	}
	e.discardStagedHostBinary()
	progress(control.HostStateRollingBack)
	if err := e.compose(ctx, "stop", e.config.ServiceName); err != nil {
		return "", err
	}
	if err := setEnvValueAtomic(e.config.EnvFile, envMode, "CLI2API_IMAGE", request.RollbackImage); err != nil {
		return "", err
	}
	if err := e.restoreSQLite(ctx, mount, request.RollbackImage, request.BackupPath); err != nil {
		return "", err
	}
	if _, err := e.verifyRestoredSQLiteArtifact(ctx, mount, request.RollbackImage, e.config.ContainerName, request.BackupHash); err != nil {
		return "", err
	}
	if _, err := e.restoreHostBinary(request.PreviousHostBinaryDigest); err != nil {
		return "", err
	}
	if err := e.verifyHostBinaryDigest(request.PreviousHostBinaryDigest); err != nil {
		return "", err
	}
	if err := e.compose(ctx, "up", "-d", "--no-deps", "--force-recreate", e.config.ServiceName); err != nil {
		return "", err
	}
	after, err := e.inspectContainer(ctx)
	if err != nil {
		return "", err
	}
	if after.Image != request.PreviousImageID {
		return "", fmt.Errorf("recovered container uses image %s, want %s", after.Image, request.PreviousImageID)
	}
	if strings.TrimSpace(after.ID) == "" {
		return "", fmt.Errorf("recovered container has no service instance id")
	}
	before := current
	if len(request.PreviousNetworks) > 0 {
		before = containerInspect{NetworkSettings: containerInspect{}.NetworkSettings}
		before.NetworkSettings.Networks = make(map[string]struct {
			Aliases []string `json:"Aliases"`
		}, len(request.PreviousNetworks))
		for name, aliases := range request.PreviousNetworks {
			before.NetworkSettings.Networks[name] = struct {
				Aliases []string `json:"Aliases"`
			}{Aliases: append([]string(nil), aliases...)}
		}
	}
	if err := e.restoreNetworks(ctx, before, after); err != nil {
		return "", err
	}
	progress(control.HostStateChecking)
	if err := e.waitForVersion(ctx, request.PreviousVersion); err != nil {
		return "", err
	}
	afterMount, err := findDataMount(after)
	if err != nil || mountIdentity(afterMount) != mountIdentity(mount) {
		if err == nil {
			err = fmt.Errorf("/data mount changed during recovery")
		}
		return "", err
	}
	imageRepository, _, err := e.repositoryForSource(request.Source)
	if err != nil {
		return "", err
	}
	canonicalCurrentImage := imageRepository + ":" + request.PreviousVersion
	if request.RollbackImage != canonicalCurrentImage {
		if _, err := e.runner.Run(ctx, "docker", "image", "tag", after.Image, canonicalCurrentImage); err != nil {
			return "", fmt.Errorf("restore current image tag: %w", err)
		}
		if err := setEnvValueAtomic(e.config.EnvFile, envMode, "CLI2API_IMAGE", canonicalCurrentImage); err != nil {
			return "", err
		}
		_, _ = e.runner.Run(ctx, "docker", "image", "rm", request.RollbackImage)
	}
	if request.TargetImage != "" && request.TargetImage != canonicalCurrentImage {
		_, _ = e.runner.Run(ctx, "docker", "image", "rm", request.TargetImage)
	}
	control.ReportJobMetadata(ctx, control.JobMetadata{ServiceInstanceID: after.ID, DataMountIdentity: mountIdentity(afterMount), BackupHash: request.BackupHash})
	return control.HostStateRolledBack, nil
}

func (e *Executor) verifyBackupArtifact(ctx context.Context, mount dataMount, image, backupPath, expectedHash, target, floorVersion string) (string, error) {
	expected := ""
	if strings.TrimSpace(expectedHash) != "" {
		normalized, err := control.ValidateSHA256(expectedHash)
		if err != nil {
			return "", fmt.Errorf("invalid backup hash: %w", err)
		}
		expected = normalized
	}
	if e.verifyBackup != nil {
		hash, err := e.verifyBackup(ctx, mount, image, backupPath, expected)
		if err != nil {
			return "", err
		}
		normalized, err := control.ValidateSHA256(hash)
		if err != nil {
			return "", fmt.Errorf("verify sqlite backup: %w", err)
		}
		if expected != "" && normalized != expected {
			return "", fmt.Errorf("sqlite backup hash mismatch: got %s, want %s", normalized, expected)
		}
		return normalized, nil
	}
	copied, cleanup, err := e.copyContainerFile(ctx, mount, image, e.config.ContainerName, backupPath)
	if err != nil {
		return "", fmt.Errorf("copy sqlite backup: %w", err)
	}
	defer cleanup()
	verification, err := control.VerifySQLiteBackup(ctx, copied)
	if err != nil {
		return "", err
	}
	if expected != "" && verification.SHA256 != expected {
		return "", fmt.Errorf("sqlite backup hash mismatch: got %s, want %s", verification.SHA256, expected)
	}
	if compatErr := e.verifyBackupCredentialCompatibility(ctx, copied, target, floorVersion); compatErr != nil {
		return "", compatErr
	}
	return verification.SHA256, nil
}

// verifyBackupCredentialCompatibility binds the store's credential-envelope
// migration fact to the verified SQLite backup that rollback would restore.
// It never decrypts credentials and fails closed on incomplete migration
// evidence or a missing rollback compatibility floor.
func (e *Executor) verifyBackupCredentialCompatibility(ctx context.Context, copied, target, floorVersion string) error {
	readState := e.readBackupMigration
	if readState == nil {
		readState = control.ReadCredentialMigrationState
	}
	state, err := readState(ctx, copied)
	if err != nil {
		return err
	}
	if !state.Completed && strings.TrimSpace(state.MinCompatibleVersion) == "" {
		return nil
	}
	if err := control.ValidateCredentialMigrationState(state); err != nil {
		return err
	}
	// Pass the verified SQLite backup path (not the envelope format marker
	// "secret-envelope-v2") so the compatibility check can read the migration
	// record from the database it is about to restore.
	if err := control.ValidateCredentialEnvelopeCompatibility(ctx, target, floorVersion, copied); err != nil {
		return err
	}
	if strings.TrimSpace(floorVersion) == "" {
		return fmt.Errorf("rollback target %s is incompatible with migrated credential envelope %s: updater compatibility floor is missing", target, state.MinCompatibleVersion)
	}
	return nil
}

func (e *Executor) verifyRestoredSQLiteArtifact(ctx context.Context, mount dataMount, image, containerName, expectedHash string) (control.BackupVerification, error) {
	expected := ""
	if strings.TrimSpace(expectedHash) != "" {
		normalized, err := control.ValidateSHA256(expectedHash)
		if err != nil {
			return control.BackupVerification{}, fmt.Errorf("invalid backup hash: %w", err)
		}
		expected = normalized
	}
	if e.verifyRestoredSQLite != nil {
		verification, err := e.verifyRestoredSQLite(ctx, mount, image, containerName, expected)
		if err != nil {
			return control.BackupVerification{}, err
		}
		if expected != "" && verification.SHA256 != expected {
			return control.BackupVerification{}, fmt.Errorf("restored sqlite hash mismatch: got %s, want %s", verification.SHA256, expected)
		}
		return verification, nil
	}
	copied, cleanup, err := e.copyContainerFile(ctx, mount, image, containerName, "/data/qoder.db")
	if err != nil {
		return control.BackupVerification{}, fmt.Errorf("copy restored sqlite database: %w", err)
	}
	defer cleanup()
	verification, err := control.VerifySQLiteBackup(ctx, copied)
	if err != nil {
		return control.BackupVerification{}, fmt.Errorf("verify restored sqlite database: %w", err)
	}
	if expected != "" && verification.SHA256 != expected {
		return control.BackupVerification{}, fmt.Errorf("restored sqlite hash mismatch: got %s, want %s", verification.SHA256, expected)
	}
	return verification, nil
}

func (e *Executor) copyContainerFile(ctx context.Context, mount dataMount, image, containerName, containerPath string) (string, func(), error) {
	if e.copyFromContainerFile != nil {
		return e.copyFromContainerFile(ctx, mount, image, containerName, containerPath)
	}
	directory, err := os.MkdirTemp("", "cli2api-updater-verify-*")
	if err != nil {
		return "", func() {}, err
	}
	cleanup := func() { _ = os.RemoveAll(directory) }
	destination := filepath.Join(directory, "artifact.db")
	if _, err := e.runner.Run(ctx, "docker", "cp", containerName+":"+containerPath, destination); err != nil {
		tempName := fmt.Sprintf("cli2api-verify-%d", time.Now().UnixNano())
		if _, createErr := e.runner.Run(ctx, "docker", "create", "--name", tempName, "-v", dockerMountArg(mount), "--entrypoint", "/bin/true", image); createErr != nil {
			cleanup()
			return "", func() {}, fmt.Errorf("docker cp failed (%v) and temp container create failed: %w", err, createErr)
		}
		_, copyErr := e.runner.Run(ctx, "docker", "cp", tempName+":"+containerPath, destination)
		_, _ = e.runner.Run(ctx, "docker", "rm", "-f", tempName)
		if copyErr != nil {
			cleanup()
			return "", func() {}, copyErr
		}
	}
	return destination, cleanup, nil
}

func networksFromInspect(container containerInspect) map[string][]string {
	if len(container.NetworkSettings.Networks) == 0 {
		return nil
	}
	networks := make(map[string][]string, len(container.NetworkSettings.Networks))
	for name, network := range container.NetworkSettings.Networks {
		networks[name] = append([]string(nil), network.Aliases...)
	}
	return networks
}
func rollbackFailed(cause, rollbackErr error) error {
	return fmt.Errorf("update failed: %v; rollback failed: %w", cause, rollbackErr)
}

func (e *Executor) restoreSQLite(ctx context.Context, mount dataMount, image, backupPath string) error {
	script := `set -eu
test -f "$BACKUP_PATH"
cp "$BACKUP_PATH" /data/qoder.db.restore
chmod 600 /data/qoder.db.restore
mv /data/qoder.db.restore /data/qoder.db
rm -f /data/qoder.db-wal /data/qoder.db-shm /data/qoder.db-journal
sync`
	_, err := e.runner.Run(ctx, "docker", "run", "--rm", "-v", dockerMountArg(mount), "-e", "BACKUP_PATH="+backupPath, "--entrypoint", "/bin/sh", image, "-c", script)
	if err != nil {
		return fmt.Errorf("restore sqlite backup: %w", err)
	}
	return nil
}

func (e *Executor) compose(ctx context.Context, args ...string) error {
	commandArgs := []string{"compose", "--env-file", e.config.EnvFile, "-f", e.config.ComposeFile}
	commandArgs = append(commandArgs, args...)
	_, err := e.runner.Run(ctx, "docker", commandArgs...)
	return err
}

func (e *Executor) inspectContainer(ctx context.Context) (containerInspect, error) {
	output, err := e.runner.Run(ctx, "docker", "inspect", e.config.ContainerName)
	if err != nil {
		return containerInspect{}, err
	}
	var containers []containerInspect
	if err := json.Unmarshal(output, &containers); err != nil {
		return containerInspect{}, fmt.Errorf("decode container inspect: %w", err)
	}
	if len(containers) != 1 || strings.TrimSpace(containers[0].Image) == "" {
		return containerInspect{}, fmt.Errorf("container %s not found", e.config.ContainerName)
	}
	return containers[0], nil
}

func (e *Executor) restoreNetworks(ctx context.Context, before, after containerInspect) error {
	names := make([]string, 0, len(before.NetworkSettings.Networks))
	for name := range before.NetworkSettings.Networks {
		if _, exists := after.NetworkSettings.Networks[name]; !exists {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	for _, name := range names {
		args := []string{"network", "connect"}
		aliases := uniqueSorted(before.NetworkSettings.Networks[name].Aliases)
		for _, alias := range aliases {
			args = append(args, "--alias", alias)
		}
		args = append(args, name, e.config.ContainerName)
		if _, err := e.runner.Run(ctx, "docker", args...); err != nil {
			return fmt.Errorf("restore docker network %s: %w", name, err)
		}
	}
	return nil
}

func uniqueSorted(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func findDataMount(container containerInspect) (dataMount, error) {
	for _, mount := range container.Mounts {
		if mount.Destination == "/data" {
			if mount.Type == "volume" && mount.Name != "" {
				return dataMount{Type: mount.Type, Name: mount.Name, Source: mount.Source}, nil
			}
			if mount.Type == "bind" && mount.Source != "" {
				return dataMount{Type: mount.Type, Source: mount.Source}, nil
			}
		}
	}
	return dataMount{}, fmt.Errorf("container has no persistent /data mount")
}

func mountIdentity(mount dataMount) string {
	if mount.Type == "volume" {
		return "volume:" + mount.Name
	}
	return "bind:" + filepath.Clean(mount.Source)
}

func dockerMountArg(mount dataMount) string {
	if mount.Type == "volume" {
		return mount.Name + ":/data"
	}
	return mount.Source + ":/data"
}

func (e *Executor) waitForVersion(ctx context.Context, expected string) error {
	deadline := time.Now().Add(e.config.HealthTimeout)
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.config.HealthURL, nil)
		if err == nil {
			resp, requestErr := e.client.Do(req)
			if requestErr == nil {
				var readiness struct {
					Ready   bool   `json:"ready"`
					Version string `json:"version"`
				}
				decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&readiness)
				_ = resp.Body.Close()
				if resp.StatusCode < 300 && decodeErr == nil && readiness.Ready && readiness.Version == expected {
					return nil
				}
			}
		}
		wait := 2 * time.Second
		if remaining := time.Until(deadline); remaining < wait {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return fmt.Errorf("readiness check did not reach version %s", expected)
}

func readinessURL(value string) string {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Path == "" {
		return value
	}
	if parsed.Path == "/health" || strings.HasSuffix(parsed.Path, "/health") {
		parsed.Path = strings.TrimSuffix(parsed.Path, "/health") + "/ready"
		return parsed.String()
	}
	return value
}

func (e *Executor) validateConfig() error {
	for name, value := range map[string]string{
		"compose file":     e.config.ComposeFile,
		"env file":         e.config.EnvFile,
		"image repository": e.config.ImageRepository,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s required", name)
		}
	}
	for name, value := range map[string]string{
		"compose file": e.config.ComposeFile,
		"env file":     e.config.EnvFile,
	} {
		if !filepath.IsAbs(value) {
			return fmt.Errorf("%s must be absolute", name)
		}
	}
	return nil
}

func readEnvFile(path string) ([]byte, os.FileMode, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, fmt.Errorf("stat env file: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, fmt.Errorf("read env file: %w", err)
	}
	return data, info.Mode().Perm(), nil
}

func setEnvValueAtomic(path string, mode os.FileMode, key, value string) error {
	data, _, err := readEnvFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	prefix := key + "="
	found := false
	for index, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), prefix) {
			lines[index] = prefix + value
			found = true
		}
	}
	if !found {
		for len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		lines = append(lines, prefix+value, "")
	}
	return writeEnvFileAtomic(path, mode, []byte(strings.Join(lines, "\n")))
}

func writeEnvFileAtomic(path string, mode os.FileMode, data []byte) error {
	return writeEnvFileAtomicWithDirectorySync(path, mode, data, syncDirectory)
}

func writeEnvFileAtomicWithDirectorySync(path string, mode os.FileMode, data []byte, syncDir func(string) error) error {
	directory := filepath.Dir(path)
	temp, err := os.CreateTemp(directory, ".cli2api-env-*")
	if err != nil {
		return fmt.Errorf("create env temp file: %w", err)
	}
	tempPath := temp.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if mode == 0 {
		mode = 0o600
	}
	if err := temp.Chmod(mode); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := io.Copy(temp, bytes.NewReader(data)); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("replace env file: %w", err)
	}
	if err := syncDir(directory); err != nil {
		return fmt.Errorf("sync env file directory: %w", err)
	}
	return nil
}
