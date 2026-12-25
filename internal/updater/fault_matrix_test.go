package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	control "github.com/caigee-cmd/cli2api/internal/update"
)

func TestServiceCrashRecoveryMatrixFailsClosed(t *testing.T) {
	cases := []struct {
		state    string
		backup   string
		expected string
	}{
		{control.HostStateQueued, "", control.HostStateFailed},
		{control.HostStatePreparing, "", control.HostStateFailed},
		{control.HostStatePulling, "", control.HostStateFailed},
		{control.HostStateHostBinary, "", control.HostStateFailed},
		{control.HostStateImageReady, "/data/backups/qoder-20260824T010203.000000000Z.db", control.HostStateInterrupted},
		{control.HostStateRecreating, "/data/backups/qoder-20260824T010203.000000000Z.db", control.HostStateInterrupted},
		{control.HostStateChecking, "", control.HostStateInterrupted},
		{control.HostStateRollingBack, "", control.HostStateInterrupted},
		{control.HostStateRecovering, "", control.HostStateInterrupted},
	}
	for _, tc := range cases {
		t.Run(tc.state, func(t *testing.T) {
			statusFile := filepath.Join(t.TempDir(), "status.json")
			status := control.AgentStatus{
				SchemaVersion: control.AgentStatusSchemaVersion, ProtocolVersion: control.AgentProtocolVersion,
				Available: true, StagedUpdate: true, State: tc.state, JobID: "job-" + tc.state,
				BackupPath: tc.backup, Revision: 4, FencingToken: 2,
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
			wantActive := tc.expected == control.HostStateInterrupted
			if got.State != tc.expected || isActiveState(got.State) != wantActive {
				t.Fatalf("recovered state = %+v, want %s active=%v", got, tc.expected, wantActive)
			}
			if got.Revision <= status.Revision {
				t.Fatalf("recovery revision did not advance: %d <= %d", got.Revision, status.Revision)
			}
		})
	}
}

func TestServiceRejectsNewerStatusSchemaAndUnknownState(t *testing.T) {
	for name, status := range map[string]control.AgentStatus{
		"newer-schema":  {SchemaVersion: control.AgentStatusSchemaVersion + 1, State: control.HostStateIdle},
		"unknown-state": {SchemaVersion: control.AgentStatusSchemaVersion, State: "surprise"},
	} {
		t.Run(name, func(t *testing.T) {
			statusFile := filepath.Join(t.TempDir(), "status.json")
			data, _ := json.Marshal(status)
			if err := os.WriteFile(statusFile, data, 0o600); err != nil {
				t.Fatal(err)
			}
			service := NewService(Config{StatusFile: statusFile}, blockingApplier{})
			service.mu.Lock()
			got := service.status
			service.mu.Unlock()
			if got.State != control.HostStateUnknown || got.RecoveryReason != "status_corrupt" {
				t.Fatalf("status = %+v", got)
			}
		})
	}
}

func TestExecutorRecoverRestoresImageDatabaseAndUpdaterBinary(t *testing.T) {
	directory := t.TempDir()
	envPath := filepath.Join(directory, ".env")
	composePath := filepath.Join(directory, "docker-compose.yml")
	if err := os.WriteFile(envPath, []byte("CLI2API_IMAGE=target\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(composePath, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hostPath := filepath.Join(directory, "cli2api-updater")
	if err := os.WriteFile(hostPath, []byte("new-updater"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostPath+".backup", []byte("old-updater"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldDigest := sha256HexForTest([]byte("old-updater"))
	if err := os.WriteFile(hostPath+".backup.sha256", []byte(oldDigest+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	const (
		repository = "ghcr.io/caigee-cmd/cli2api"
		current    = "v0.8.20"
		target     = "v0.8.21"
		previous   = "v0.8.19"
		backupPath = "/data/backups/qoder-20260824T010203.000000000Z.db"
	)
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"ready":true,"version":%q}`, previous)
	}))
	defer health.Close()
	targetContainer := inspectOutputWithNetworks("sha256:new", "qoder-data", map[string][]string{"deploy_default": {"qoder-api-proxy"}})
	rollbackContainer := inspectOutputWithNetworks("sha256:old", "qoder-data", map[string][]string{"deploy_default": {"qoder-api-proxy"}})
	runner := &scriptedRunner{t: t, steps: []runnerStep{
		{name: "docker", args: []string{"inspect", "qoder-api-proxy"}, output: targetContainer},
		{name: "docker", args: composeArgs(envPath, composePath, "stop", "qoder-api-proxy")},
		{name: "docker", args: []string{"run", "--rm", "-v", "qoder-data:/data", "-e", "BACKUP_PATH=" + backupPath, "--entrypoint", "/bin/sh", repository + ":rollback-old", "-c", restoreSQLiteScript()}},
		{name: "docker", args: composeArgs(envPath, composePath, "up", "-d", "--no-deps", "--force-recreate", "qoder-api-proxy")},
		{name: "docker", args: []string{"inspect", "qoder-api-proxy"}, output: rollbackContainer},
		{name: "docker", args: []string{"image", "tag", "sha256:old", repository + ":" + previous}},
		{name: "docker", args: []string{"image", "rm", repository + ":rollback-old"}},
		{name: "docker", args: []string{"image", "rm", repository + ":" + target}},
	}}
	executor := NewExecutor(ExecutorConfig{
		ComposeFile: composePath, EnvFile: envPath, ImageRepository: repository,
		HealthURL: health.URL, HealthTimeout: time.Second, HostBinaryPath: hostPath,
	})
	executor.runner = runner
	executor.verifyBackup = func(_ context.Context, _ dataMount, _ string, _ string, expected string) (string, error) {
		if expected == "" {
			return strings.Repeat("a", 64), nil
		}
		return expected, nil
	}
	executor.verifyRestoredSQLite = func(_ context.Context, _ dataMount, _ string, _ string, expected string) (control.BackupVerification, error) {
		return control.BackupVerification{SHA256: expected, QuickCheck: "ok"}, nil
	}
	request := control.RecoveryRequest{
		Action: control.RecoveryActionRetryRollback, Source: control.UpdateSourceUpstream,
		CurrentVersion: current, TargetVersion: target, PreviousVersion: previous,
		BackupPath: backupPath, BackupHash: strings.Repeat("a", 64),
		PreviousImageID: "sha256:old", RollbackImage: repository + ":rollback-old",
		TargetImage: repository + ":" + target, PreviousHostBinaryDigest: oldDigest,
		DataMountIdentity: "volume:qoder-data", PreviousNetworks: map[string][]string{"deploy_default": {"qoder-api-proxy"}},
	}
	var states []string
	finalState, err := executor.Recover(context.Background(), "job-recover", request, func(state string) { states = append(states, state) })
	if err != nil {
		t.Fatal(err)
	}
	if finalState != control.HostStateRolledBack {
		t.Fatalf("final state = %q", finalState)
	}
	if len(states) != 2 || states[0] != control.HostStateRollingBack || states[1] != control.HostStateChecking {
		t.Fatalf("progress states = %v", states)
	}
	currentBinary, err := os.ReadFile(hostPath)
	if err != nil || string(currentBinary) != "old-updater" {
		t.Fatalf("restored updater = %q err=%v", currentBinary, err)
	}
	env, _ := os.ReadFile(envPath)
	if !strings.Contains(string(env), repository+":"+previous) {
		t.Fatalf("env = %q", env)
	}
	runner.assertDone()
}

func TestExecutorApplyRejectsArtifactDigestMismatchBeforeRecreate(t *testing.T) {
	directory := t.TempDir()
	envPath := filepath.Join(directory, ".env")
	composePath := filepath.Join(directory, "docker-compose.yml")
	if err := os.WriteFile(envPath, []byte("CLI2API_IMAGE=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(composePath, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const repository = "ghcr.io/caigee-cmd/cli2api"
	targetImage := repository + ":v0.8.20"
	runner := &scriptedRunner{t: t, steps: []runnerStep{
		{name: "docker", args: []string{"inspect", "qoder-api-proxy"}, output: inspectOutputWithNetworks("sha256:old", "qoder-data", nil)},
		{name: "docker", args: []string{"image", "tag", "sha256:old", repository + ":v0.8.19"}},
		{name: "docker", args: []string{"pull", targetImage}},
		{name: "docker", args: []string{"image", "inspect", "--format", "{{.Id}}", targetImage}, output: []byte("sha256:wrong\n")},
	}}
	executor := NewExecutor(ExecutorConfig{ComposeFile: composePath, EnvFile: envPath, ImageRepository: repository})
	executor.runner = runner
	executor.verifyBackup = func(_ context.Context, _ dataMount, _ string, _ string, _ string) (string, error) {
		return strings.Repeat("a", 64), nil
	}
	_, err := executor.Apply(context.Background(), "job-digest", ApplyRequest{
		CurrentVersion: "v0.8.19", TargetVersion: "v0.8.20",
		BackupPath:     "/data/backups/qoder-20260824T010203.000000000Z.db",
		ArtifactDigest: strings.Repeat("b", 64),
	}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("digest mismatch error = %v", err)
	}
	runner.assertDone()
}

func TestCrossPlatformUpdaterAssetMatrix(t *testing.T) {
	originalOS, originalArch := updaterGOOS, updaterGOARCH
	t.Cleanup(func() { updaterGOOS, updaterGOARCH = originalOS, originalArch })
	cases := []struct {
		goos, arch, want string
	}{
		{"linux", "amd64", "cli2api-updater_linux_amd64"},
		{"darwin", "arm64", "cli2api-updater_darwin_arm64"},
		{"windows", "amd64", "cli2api-updater_windows_amd64.exe"},
	}
	for _, tc := range cases {
		updaterGOOS, updaterGOARCH = tc.goos, tc.arch
		if got := hostUpdaterAssetName(); got != tc.want {
			t.Fatalf("%s/%s asset = %q, want %q", tc.goos, tc.arch, got, tc.want)
		}
	}
}

func sha256HexForTest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
