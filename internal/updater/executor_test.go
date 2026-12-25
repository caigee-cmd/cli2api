package updater

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	control "github.com/caigee-cmd/cli2api/internal/update"
)

type runnerStep struct {
	name          string
	args          []string
	output        []byte
	err           error
	requireActive bool
	beforeReturn  func()
}

type scriptedRunner struct {
	t     *testing.T
	steps []runnerStep
	index int
}

func (r *scriptedRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	r.t.Helper()
	if r.index >= len(r.steps) {
		r.t.Fatalf("unexpected command: %s %s", name, strings.Join(args, " "))
	}
	step := r.steps[r.index]
	r.index++
	if name != step.name || !reflect.DeepEqual(args, step.args) {
		r.t.Fatalf("command %d = %s %q, want %s %q", r.index, name, args, step.name, step.args)
	}
	if step.requireActive && ctx.Err() != nil {
		r.t.Fatalf("command %d received canceled context: %v", r.index, ctx.Err())
	}
	if step.beforeReturn != nil {
		step.beforeReturn()
	}
	return step.output, step.err
}

func (r *scriptedRunner) assertDone() {
	r.t.Helper()
	if r.index != len(r.steps) {
		r.t.Fatalf("executed %d commands, want %d", r.index, len(r.steps))
	}
}

func TestExecutorApplySuccess(t *testing.T) {
	directory := t.TempDir()
	envPath := filepath.Join(directory, ".env")
	composePath := filepath.Join(directory, "docker-compose.yml")
	if err := os.WriteFile(envPath, []byte("QODER_MAX_INFLIGHT=4\nCLI2API_IMAGE=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(composePath, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	const (
		currentVersion = "v0.2.1"
		targetVersion  = "v0.2.2"
		backupPath     = "/data/backups/qoder-20260824T010203.000000000Z.db"
		repository     = "ghcr.io/caigee-cmd/cli2api"
	)
	targetImage := repository + ":" + targetVersion
	currentImage := repository + ":" + currentVersion
	inspectBefore := inspectOutputWithNetworks("sha256:old", "qoder-data", map[string][]string{
		"deploy_default":                 {"qoder-api-proxy", "qoder-api-proxy"},
		"sub2api-deploy_sub2api-network": {"qoder-api-proxy"},
	})
	inspectAfter := inspectOutputWithNetworks("sha256:new", "qoder-data", map[string][]string{
		"deploy_default": {"qoder-api-proxy", "qoder-api-proxy"},
	})

	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"ready":true,"version":%q}`, targetVersion)
	}))
	defer health.Close()

	runner := &scriptedRunner{t: t, steps: []runnerStep{
		{name: "docker", args: []string{"inspect", "qoder-api-proxy"}, output: inspectBefore},
		{name: "docker", args: []string{"image", "tag", "sha256:old", currentImage}},
		{name: "docker", args: []string{"pull", targetImage}},
		{name: "docker", args: []string{"image", "inspect", "--format", "{{.Id}}", targetImage}, output: []byte("sha256:new\n")},
		{name: "docker", args: composeArgs(envPath, composePath, "up", "-d", "--no-deps", "--force-recreate", "qoder-api-proxy")},
		{name: "docker", args: []string{"inspect", "qoder-api-proxy"}, output: inspectAfter},
		{name: "docker", args: []string{"network", "connect", "--alias", "qoder-api-proxy", "sub2api-deploy_sub2api-network", "qoder-api-proxy"}},
		{name: "docker", args: []string{"image", "rm", currentImage}},
	}}
	executor := NewExecutor(ExecutorConfig{
		ComposeFile: composePath, EnvFile: envPath, ImageRepository: repository,
		HealthURL: health.URL, HealthTimeout: time.Second,
	})
	executor.runner = runner
	configureExecutorTestSeams(executor)

	var states []string
	rolledBack, err := executor.Apply(context.Background(), "job-success", ApplyRequest{
		CurrentVersion: currentVersion,
		TargetVersion:  targetVersion,
		BackupPath:     backupPath,
	}, func(state string) {
		states = append(states, state)
	})
	if err != nil {
		t.Fatal(err)
	}
	if rolledBack {
		t.Fatal("successful update reported rollback")
	}
	if want := []string{"preparing", "pulling", "recreating", "checking"}; !reflect.DeepEqual(states, want) {
		t.Fatalf("states = %v, want %v", states, want)
	}
	data, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "CLI2API_IMAGE="+targetImage) {
		t.Fatalf("env = %q", data)
	}
	runner.assertDone()
}

func TestExecutorApplyFixedVersionRefresh(t *testing.T) {
	directory := t.TempDir()
	envPath := filepath.Join(directory, ".env")
	composePath := filepath.Join(directory, "docker-compose.yml")
	if err := os.WriteFile(envPath, []byte("CLI2API_IMAGE=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(composePath, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const (
		version    = "v0.8.19"
		backupPath = "/data/backups/qoder-20260824T010203.000000000Z.db"
		repository = "ghcr.io/guyu233/cli2api"
	)
	image := repository + ":" + version
	rollback := repository + ":rollback-0123456789ab"
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"ready":true,"version":%q}`, version)
	}))
	defer health.Close()
	runner := &scriptedRunner{t: t, steps: []runnerStep{
		{name: "docker", args: []string{"inspect", "qoder-api-proxy"}, output: inspectOutputWithNetworks("sha256:0123456789abcdef", "qoder-data", map[string][]string{
			"deploy_default": {"qoder-api-proxy"},
		})},
		{name: "docker", args: []string{"image", "tag", "sha256:0123456789abcdef", rollback}},
		{name: "docker", args: []string{"pull", image}},
		{name: "docker", args: []string{"image", "inspect", "--format", "{{.Id}}", image}, output: []byte("sha256:new\n")},
		{name: "docker", args: composeArgs(envPath, composePath, "up", "-d", "--no-deps", "--force-recreate", "qoder-api-proxy")},
		{name: "docker", args: []string{"inspect", "qoder-api-proxy"}, output: inspectOutputWithNetworks("sha256:new", "qoder-data", map[string][]string{
			"deploy_default": {"qoder-api-proxy"},
		})},
		{name: "docker", args: []string{"image", "rm", rollback}},
	}}
	executor := NewExecutor(ExecutorConfig{
		ComposeFile: composePath, EnvFile: envPath, ImageRepository: repository,
		HealthURL: health.URL, HealthTimeout: time.Second,
	})
	executor.runner = runner
	configureExecutorTestSeams(executor)
	rolledBack, err := executor.Apply(context.Background(), "job-fixed-refresh", ApplyRequest{
		CurrentVersion: version, TargetVersion: version, BackupPath: backupPath, Source: "fork",
	}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if rolledBack {
		t.Fatal("fixed-version refresh reported rollback")
	}
	data, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "CLI2API_IMAGE="+image) {
		t.Fatalf("env = %q", data)
	}
	runner.assertDone()
}

func TestExecutorRollbackUsesFreshContextAndOldImage(t *testing.T) {
	directory := t.TempDir()
	envPath := filepath.Join(directory, ".env")
	composePath := filepath.Join(directory, "docker-compose.yml")
	originalEnv := []byte("QODER_MAX_INFLIGHT=4\nCLI2API_IMAGE=old\n")
	if err := os.WriteFile(envPath, originalEnv, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(composePath, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	const (
		currentVersion = "v0.2.1"
		targetVersion  = "v0.2.2"
		backupPath     = "/data/backups/qoder-20260824T010203.000000000Z.db"
		repository     = "ghcr.io/caigee-cmd/cli2api"
	)
	targetImage := repository + ":" + targetVersion
	currentImage := repository + ":" + currentVersion
	applyCtx, cancelApply := context.WithCancel(context.Background())
	defer cancelApply()

	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"ready":true,"version":%q}`, currentVersion)
	}))
	defer health.Close()

	runner := &scriptedRunner{t: t, steps: []runnerStep{
		{name: "docker", args: []string{"inspect", "qoder-api-proxy"}, output: inspectOutputWithNetworks("sha256:old", "qoder-data", map[string][]string{
			"deploy_default":                 {"qoder-api-proxy"},
			"sub2api-deploy_sub2api-network": {"qoder-api-proxy"},
		})},
		{name: "docker", args: []string{"image", "tag", "sha256:old", currentImage}},
		{name: "docker", args: []string{"pull", targetImage}},
		{name: "docker", args: []string{"image", "inspect", "--format", "{{.Id}}", targetImage}, output: []byte("sha256:new\n")},
		{name: "docker", args: composeArgs(envPath, composePath, "up", "-d", "--no-deps", "--force-recreate", "qoder-api-proxy"), err: errors.New("recreate failed"), beforeReturn: cancelApply},
		{name: "docker", args: composeArgs(envPath, composePath, "stop", "qoder-api-proxy"), requireActive: true},
		{name: "docker", args: []string{"run", "--rm", "-v", "qoder-data:/data", "-e", "BACKUP_PATH=" + backupPath, "--entrypoint", "/bin/sh", currentImage, "-c", restoreSQLiteScript()}, requireActive: true},
		{name: "docker", args: composeArgs(envPath, composePath, "up", "-d", "--no-deps", "--force-recreate", "qoder-api-proxy"), requireActive: true},
		{name: "docker", args: []string{"inspect", "qoder-api-proxy"}, output: inspectOutputWithNetworks("sha256:old", "qoder-data", map[string][]string{
			"deploy_default": {"qoder-api-proxy"},
		}), requireActive: true},
		{name: "docker", args: []string{"network", "connect", "--alias", "qoder-api-proxy", "sub2api-deploy_sub2api-network", "qoder-api-proxy"}, requireActive: true},
		{name: "docker", args: []string{"image", "rm", targetImage}, requireActive: true},
	}}
	executor := NewExecutor(ExecutorConfig{
		ComposeFile: composePath, EnvFile: envPath, ImageRepository: repository,
		HealthURL: health.URL, HealthTimeout: time.Second,
	})
	executor.runner = runner
	configureExecutorTestSeams(executor)

	var states []string
	rolledBack, err := executor.Apply(applyCtx, "job-rollback", ApplyRequest{
		CurrentVersion: currentVersion,
		TargetVersion:  targetVersion,
		BackupPath:     backupPath,
	}, func(state string) {
		states = append(states, state)
	})
	if err == nil || !strings.Contains(err.Error(), "was rolled back") {
		t.Fatalf("error = %v", err)
	}
	if !rolledBack {
		t.Fatal("rollback was not reported")
	}
	if want := []string{"preparing", "pulling", "recreating", "rolling_back"}; !reflect.DeepEqual(states, want) {
		t.Fatalf("states = %v, want %v", states, want)
	}
	data, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "CLI2API_IMAGE="+currentImage) {
		t.Fatalf("env = %q, want pinned current image %q", data, currentImage)
	}
	runner.assertDone()
}

func TestExecutorRequiresReadinessAfterLivenessSucceeds(t *testing.T) {
	const version = "v0.8.20"
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/health" {
			_, _ = fmt.Fprintf(w, `{"ok":true,"version":%q}`, version)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprintf(w, `{"ready":false,"reason":"dependency_unavailable","version":%q}`, version)
	}))
	defer server.Close()

	executor := NewExecutor(ExecutorConfig{
		HealthURL: server.URL + "/health", HealthTimeout: 30 * time.Millisecond,
	})
	err := executor.waitForVersion(context.Background(), version)
	if err == nil || !strings.Contains(err.Error(), "readiness check") {
		t.Fatalf("waitForVersion error = %v, want readiness failure", err)
	}
	if len(paths) != 1 || paths[0] != "/ready" {
		t.Fatalf("probe paths = %v, want only /ready", paths)
	}
}

func TestExecutorPrepareToleratesHostBinaryDownloadFailure(t *testing.T) {
	directory := t.TempDir()
	envPath := filepath.Join(directory, ".env")
	composePath := filepath.Join(directory, "docker-compose.yml")
	if err := os.WriteFile(envPath, []byte("CLI2API_IMAGE=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(composePath, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	executor := NewExecutor(ExecutorConfig{
		ComposeFile: composePath, EnvFile: envPath,
		ImageRepository: "ghcr.io/guyu233/cli2api",
		HostBinaryPath:  filepath.Join(directory, "cli2api-updater"),
	})
	executor.runner = &scriptedRunner{t: t, steps: []runnerStep{{
		name: "docker", args: []string{"pull", "ghcr.io/guyu233/cli2api:v0.8.19"},
	}}}
	executor.fetch = func(context.Context, string, string) ([]byte, error) {
		return nil, errors.New("TLS handshake timeout")
	}
	err := executor.Prepare(context.Background(), "prepare", control.PrepareRequest{
		CurrentVersion: "v0.8.19", TargetVersion: "v0.8.19", Source: "fork",
	}, func(string) {})
	if err != nil {
		t.Fatalf("host asset failure blocked prepared image: %v", err)
	}
}

func TestPreserveCurrentImageUsesStableUniqueTagForFixedVersionRefresh(t *testing.T) {
	const repository = "ghcr.io/caigee-cmd/cli2api"
	image := repository + ":v0.8.19"
	rollback := repository + ":rollback-0123456789ab"
	runner := &scriptedRunner{t: t, steps: []runnerStep{{
		name: "docker", args: []string{"image", "tag", "sha256:0123456789abcdef", rollback},
	}}}
	executor := NewExecutor(ExecutorConfig{ImageRepository: repository})
	executor.runner = runner
	got, err := executor.preserveCurrentImage(context.Background(), repository, "sha256:0123456789abcdef", image, image)
	if err != nil {
		t.Fatal(err)
	}
	if got != rollback {
		t.Fatalf("rollback image = %q, want %q", got, rollback)
	}
	runner.assertDone()
}

func TestExecutorRejectsFixedVersionRefreshWithSameImage(t *testing.T) {
	directory := t.TempDir()
	envPath := filepath.Join(directory, ".env")
	composePath := filepath.Join(directory, "docker-compose.yml")
	if err := os.WriteFile(envPath, []byte("CLI2API_IMAGE=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(composePath, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const (
		version    = "v0.8.19"
		backupPath = "/data/backups/qoder-20260824T010203.000000000Z.db"
		repository = "ghcr.io/guyu233/cli2api"
	)
	image := repository + ":" + version
	rollback := repository + ":rollback-0123456789ab"
	runner := &scriptedRunner{t: t, steps: []runnerStep{
		{name: "docker", args: []string{"inspect", "qoder-api-proxy"}, output: inspectOutputWithNetworks("sha256:0123456789abcdef", "qoder-data", nil)},
		{name: "docker", args: []string{"image", "tag", "sha256:0123456789abcdef", rollback}},
		{name: "docker", args: []string{"pull", image}},
		{name: "docker", args: []string{"image", "inspect", "--format", "{{.Id}}", image}, output: []byte("sha256:0123456789abcdef\n")},
	}}
	executor := NewExecutor(ExecutorConfig{ComposeFile: composePath, EnvFile: envPath, ImageRepository: repository})
	executor.runner = runner
	configureExecutorTestSeams(executor)
	rolledBack, err := executor.Apply(context.Background(), "job-noop", ApplyRequest{
		CurrentVersion: version, TargetVersion: version, BackupPath: backupPath, Source: "fork",
	}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "does not contain a newer image") {
		t.Fatalf("error = %v", err)
	}
	if rolledBack {
		t.Fatal("no-op refresh must fail before container replacement")
	}
	runner.assertDone()
}

func TestSetEnvValueAtomicPreservesExistingSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("QODER_MAX_INFLIGHT=4\nCLI2API_IMAGE=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	original, mode, err := readEnvFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := setEnvValueAtomic(path, mode, "CLI2API_IMAGE", "ghcr.io/caigee-cmd/cli2api:v0.2.2"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.Contains(text, "QODER_MAX_INFLIGHT=4") || !strings.Contains(text, "CLI2API_IMAGE=ghcr.io/caigee-cmd/cli2api:v0.2.2") {
		t.Fatalf("env = %q", text)
	}
	if err := writeEnvFileAtomic(path, mode, original); err != nil {
		t.Fatal(err)
	}
	restored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(restored) != string(original) {
		t.Fatalf("restored env = %q", restored)
	}
}

func TestWriteEnvFileAtomicSyncsDirectoryAfterRename(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, ".env")
	const contents = "CLI2API_IMAGE=ghcr.io/caigee-cmd/cli2api:v0.8.20\n"
	syncCalls := 0

	err := writeEnvFileAtomicWithDirectorySync(path, 0o600, []byte(contents), func(got string) error {
		syncCalls++
		if got != directory {
			t.Fatalf("sync directory = %q, want %q", got, directory)
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("read renamed file during directory sync: %v", readErr)
		}
		if string(data) != contents {
			t.Fatalf("renamed file during directory sync = %q, want %q", data, contents)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if syncCalls != 1 {
		t.Fatalf("directory sync calls = %d, want 1", syncCalls)
	}
}

func TestWriteEnvFileAtomicReturnsDirectorySyncError(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, ".env")
	syncErr := errors.New("directory sync failed")

	err := writeEnvFileAtomicWithDirectorySync(path, 0o600, []byte("new\n"), func(got string) error {
		if got != directory {
			t.Fatalf("sync directory = %q, want %q", got, directory)
		}
		return syncErr
	})
	if !errors.Is(err, syncErr) {
		t.Fatalf("error = %v, want wrapped %v", err, syncErr)
	}
	if !strings.Contains(err.Error(), "sync env file directory") {
		t.Fatalf("error = %v, want directory-sync context", err)
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("read replaced file after sync error: %v", readErr)
	}
	if string(data) != "new\n" {
		t.Fatalf("replaced file = %q, want new contents", data)
	}
	matches, globErr := filepath.Glob(filepath.Join(directory, ".cli2api-env-*"))
	if globErr != nil {
		t.Fatal(globErr)
	}
	if len(matches) != 0 {
		t.Fatalf("temporary files left after sync error: %v", matches)
	}
}

func TestExecutorConfigRequiresAbsoluteFiles(t *testing.T) {
	for _, config := range []ExecutorConfig{
		{ComposeFile: "deploy/docker-compose.yml", EnvFile: "/tmp/.env"},
		{ComposeFile: "/tmp/docker-compose.yml", EnvFile: "deploy/.env"},
	} {
		if err := NewExecutor(config).validateConfig(); err == nil {
			t.Fatalf("config unexpectedly accepted: %+v", config)
		}
	}
}

func TestValidateApplyRequestRejectsUnsafeInput(t *testing.T) {
	valid := ApplyRequest{CurrentVersion: "v0.2.1", TargetVersion: "v0.2.2", BackupPath: "/data/backups/qoder-20260824T010203.000000000Z.db"}
	if err := validateApplyRequest(valid); err != nil {
		t.Fatal(err)
	}
	same := valid
	same.TargetVersion = same.CurrentVersion
	if err := validateApplyRequest(same); err != nil {
		t.Fatalf("same-version refresh rejected: %v", err)
	}
	for _, request := range []ApplyRequest{
		{CurrentVersion: "v0.2.1", TargetVersion: "latest", BackupPath: valid.BackupPath},
		{CurrentVersion: "v0.2.2", TargetVersion: "v0.2.1", BackupPath: valid.BackupPath},
		{CurrentVersion: "v0.2.1", TargetVersion: "v0.2.2", BackupPath: "/etc/passwd"},
		{CurrentVersion: "v0.2.1", TargetVersion: "v0.2.2", BackupPath: "/data/backups/../qoder.db"},
	} {
		if err := validateApplyRequest(request); err == nil {
			t.Fatalf("request unexpectedly accepted: %+v", request)
		}
	}
}

func inspectOutputWithNetworks(image, volume string, networks map[string][]string) []byte {
	payload := []map[string]any{{
		"Id":    "container-" + image,
		"Image": image,
		"Mounts": []map[string]string{{
			"Type": "volume", "Name": volume,
			"Source": "/var/lib/docker/volumes/" + volume + "/_data", "Destination": "/data",
		}},
		"NetworkSettings": map[string]any{"Networks": networkPayload(networks)},
	}}
	data, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return data
}

func networkPayload(networks map[string][]string) map[string]any {
	payload := make(map[string]any, len(networks))
	for name, aliases := range networks {
		payload[name] = map[string]any{"Aliases": aliases}
	}
	return payload
}

func composeArgs(envPath, composePath string, args ...string) []string {
	result := []string{"compose", "--env-file", envPath, "-f", composePath}
	return append(result, args...)
}

func restoreSQLiteScript() string {
	return `set -eu
test -f "$BACKUP_PATH"
cp "$BACKUP_PATH" /data/qoder.db.restore
chmod 600 /data/qoder.db.restore
mv /data/qoder.db.restore /data/qoder.db
rm -f /data/qoder.db-wal /data/qoder.db-shm /data/qoder.db-journal
sync`
}

func configureExecutorTestSeams(executor *Executor) {
	executor.verifyBackup = func(_ context.Context, _ dataMount, _ string, _ string, expected string) (string, error) {
		if expected != "" {
			return expected, nil
		}
		return strings.Repeat("a", 64), nil
	}
	executor.verifyRestoredSQLite = func(_ context.Context, _ dataMount, _ string, _ string, expected string) (control.BackupVerification, error) {
		if expected == "" {
			expected = strings.Repeat("a", 64)
		}
		return control.BackupVerification{SHA256: expected, QuickCheck: "ok"}, nil
	}
}

func TestVerifyBackupCredentialCompatibilityUsesBackupPathNotFormatMarker(t *testing.T) {
	directory := t.TempDir()
	backupPath := filepath.Join(directory, "backup.db")
	db, err := sql.Open("sqlite", backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE secret_migration_state (
		id INTEGER PRIMARY KEY, master_key_id TEXT, completed_at TEXT,
		backup_path TEXT, backup_sha256 TEXT, backup_quick_check TEXT,
		backup_verified_at TEXT, min_compatible_version TEXT
	); INSERT INTO secret_migration_state VALUES (1, 'k1', '2026-12-24T00:00:00Z', 'enc.db.enc', '` + strings.Repeat("a", 64) + `', 'ok', '2026-12-24T00:00:00Z', 'secret-envelope-v2');`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()

	executor := NewExecutor(ExecutorConfig{})
	if err := executor.verifyBackupCredentialCompatibility(context.Background(), backupPath, "v0.9.0", "v0.8.19"); err != nil {
		t.Fatalf("migrated backup with valid floor must pass compatibility check: %v", err)
	}
	if err := executor.verifyBackupCredentialCompatibility(context.Background(), backupPath, "v0.9.0", ""); err == nil {
		t.Fatal("migrated backup with missing compatibility floor must fail closed")
	}
}
