package updater

import (
	"context"
	"database/sql"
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

// The rollback drill is an offline, side-effect-free simulation: docker is a
// scripted runner, the SQLite artifacts are real files in t.TempDir(), and the
// readiness probe is a loopback httptest server. It asserts the three facts a
// rollback must keep consistent with each other:
//
//   - image:      the recreated container runs the pre-update image id and the
//     env file is pinned back to the canonical previous tag
//   - database:   the restored /data/qoder.db hashes to the verified backup
//   - host updater: the on-disk updater binary is still the pre-update build
//
// It is repeated for the three release platforms (linux/darwin/windows) so the
// acceptance is repeatable on any host without touching a real deployment.

const (
	drillCurrentVersion = "v0.9.10"
	drillTargetVersion  = "v0.9.11"
	drillBackupPath     = "/data/backups/qoder-20260824T010203.000000000Z.db"
	drillRepository     = "ghcr.io/caigee-cmd/cli2api"
)

type drillPlatform struct {
	goos, goarch string
}

func drillPlatforms() []drillPlatform {
	return []drillPlatform{
		{goos: "linux", goarch: "amd64"},
		{goos: "darwin", goarch: "arm64"},
		{goos: "windows", goarch: "amd64"},
	}
}

func drillHostBinaryName(goos string) string {
	if goos == "windows" {
		return "cli2api-updater.exe"
	}
	return "cli2api-updater"
}

// newDrillSQLiteFixture writes a small but real SQLite database so
// control.VerifySQLiteBackup runs its real quick_check / foreign_key_check /
// schema / SHA-256 path instead of a stubbed seam.
func newDrillSQLiteFixture(t *testing.T, dir, name, marker string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE request_logs (id TEXT PRIMARY KEY, requested_model TEXT, note TEXT);
INSERT INTO request_logs (id, requested_model, note) VALUES ('drill-row', 'glm-5.2', '` + marker + `');`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func drillCopyFile(t *testing.T, source, destination string) {
	t.Helper()
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

type drillFixture struct {
	directory  string
	envPath    string
	compose    string
	hostPath   string
	backupDB   string
	restoredDB string
	backupHash string
	copied     []string
	probes     []string
}

func newDrillFixture(t *testing.T, platform drillPlatform) *drillFixture {
	t.Helper()
	directory := t.TempDir()
	fixture := &drillFixture{
		directory:  directory,
		envPath:    filepath.Join(directory, ".env"),
		compose:    filepath.Join(directory, "docker-compose.yml"),
		hostPath:   filepath.Join(directory, drillHostBinaryName(platform.goos)),
		backupDB:   newDrillSQLiteFixture(t, directory, "backup.db", "pre-update"),
		restoredDB: newDrillSQLiteFixture(t, directory, "restored.db", "pre-update"),
	}
	if err := os.WriteFile(fixture.envPath, []byte("QODER_MAX_INFLIGHT=4\nCLI2API_IMAGE=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.compose, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hash, err := control.HashFileSHA256(fixture.backupDB)
	if err != nil {
		t.Fatal(err)
	}
	fixture.backupHash = hash
	return fixture
}

// newDrillExecutor wires the offline seams: real SQLite verification through
// copyFromContainerFile, a loopback readiness server, and a fetch seam that
// stages a target host updater without any network access.
func newDrillExecutor(t *testing.T, fixture *drillFixture, platform drillPlatform, runner *scriptedRunner, targetBinary []byte) (*Executor, *httptest.Server) {
	t.Helper()
	asset := hostUpdaterAssetName()
	targetDigest := sha256HexForTest(targetBinary)

	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.probes = append(fixture.probes, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"ready":true,"version":%q}`, drillCurrentVersion)
	}))

	executor := NewExecutor(ExecutorConfig{
		ComposeFile: fixture.compose, EnvFile: fixture.envPath,
		ImageRepository: drillRepository, HostBinaryPath: fixture.hostPath,
		HealthURL: health.URL + "/health", HealthTimeout: 2 * time.Second,
	})
	executor.runner = runner
	executor.fetch = func(_ context.Context, _ string, name string) ([]byte, error) {
		if name == "cli2api-updater_checksums.txt" {
			return []byte(targetDigest + "  " + asset + "\n"), nil
		}
		if name == asset {
			return targetBinary, nil
		}
		return nil, fmt.Errorf("unexpected release asset %q", name)
	}
	executor.readBackupMigration = func(context.Context, string) (control.CredentialMigrationState, error) {
		return control.CredentialMigrationState{}, nil
	}
	executor.copyFromContainerFile = func(_ context.Context, _ dataMount, _ string, _ string, containerPath string) (string, func(), error) {
		fixture.copied = append(fixture.copied, containerPath)
		source := fixture.backupDB
		if containerPath == "/data/qoder.db" {
			source = fixture.restoredDB
		} else if containerPath != drillBackupPath {
			return "", func() {}, fmt.Errorf("unexpected container path %q", containerPath)
		}
		destination := filepath.Join(t.TempDir(), "artifact.db")
		drillCopyFile(t, source, destination)
		return destination, func() {}, nil
	}
	_ = platform
	return executor, health
}

func drillApplySteps(fixture *drillFixture, recreateErr error) []runnerStep {
	currentImage := drillRepository + ":" + drillCurrentVersion
	targetImage := drillRepository + ":" + drillTargetVersion
	before := inspectOutputWithNetworks("sha256:old", "qoder-data", map[string][]string{
		"deploy_default":                 {"qoder-api-proxy"},
		"sub2api-deploy_sub2api-network": {"qoder-api-proxy"},
	})
	after := inspectOutputWithNetworks("sha256:old", "qoder-data", map[string][]string{
		"deploy_default": {"qoder-api-proxy"},
	})
	return []runnerStep{
		{name: "docker", args: []string{"inspect", "qoder-api-proxy"}, output: before},
		{name: "docker", args: []string{"image", "tag", "sha256:old", currentImage}},
		{name: "docker", args: []string{"pull", targetImage}},
		{name: "docker", args: []string{"image", "inspect", "--format", "{{.Id}}", targetImage}, output: []byte("sha256:new\n")},
		{name: "docker", args: composeArgs(fixture.envPath, fixture.compose, "up", "-d", "--no-deps", "--force-recreate", "qoder-api-proxy"), err: recreateErr},
		// Rollback runs on a fresh context, so every step must still be active.
		{name: "docker", args: composeArgs(fixture.envPath, fixture.compose, "stop", "qoder-api-proxy"), requireActive: true},
		{name: "docker", args: []string{"run", "--rm", "-v", "qoder-data:/data", "-e", "BACKUP_PATH=" + drillBackupPath, "--entrypoint", "/bin/sh", currentImage, "-c", restoreSQLiteScript()}, requireActive: true},
		{name: "docker", args: composeArgs(fixture.envPath, fixture.compose, "up", "-d", "--no-deps", "--force-recreate", "qoder-api-proxy"), requireActive: true},
		{name: "docker", args: []string{"inspect", "qoder-api-proxy"}, output: after, requireActive: true},
		{name: "docker", args: []string{"network", "connect", "--alias", "qoder-api-proxy", "sub2api-deploy_sub2api-network", "qoder-api-proxy"}, requireActive: true},
		{name: "docker", args: []string{"image", "rm", targetImage}, requireActive: true},
	}
}

func TestRollbackDrillKeepsImageDatabaseAndHostUpdaterConsistent(t *testing.T) {
	originalOS, originalArch := updaterGOOS, updaterGOARCH
	t.Cleanup(func() { updaterGOOS, updaterGOARCH = originalOS, originalArch })

	for _, platform := range drillPlatforms() {
		t.Run(platform.goos+"_"+platform.goarch, func(t *testing.T) {
			updaterGOOS, updaterGOARCH = platform.goos, platform.goarch

			fixture := newDrillFixture(t, platform)
			previousBinary := []byte("previous-updater-" + platform.goos)
			targetBinary := []byte("target-updater-" + platform.goos)
			if err := os.WriteFile(fixture.hostPath, previousBinary, 0o755); err != nil {
				t.Fatal(err)
			}
			previousDigest, err := control.HashFileSHA256(fixture.hostPath)
			if err != nil {
				t.Fatal(err)
			}

			runner := &scriptedRunner{t: t, steps: drillApplySteps(fixture, errors.New("recreate failed"))}
			executor, health := newDrillExecutor(t, fixture, platform, runner, targetBinary)
			defer health.Close()

			var states []string
			rolledBack, applyErr := executor.Apply(context.Background(), "job-drill-"+platform.goos, ApplyRequest{
				CurrentVersion: drillCurrentVersion,
				TargetVersion:  drillTargetVersion,
				BackupPath:     drillBackupPath,
			}, func(state string) { states = append(states, state) })
			if applyErr == nil || !strings.Contains(applyErr.Error(), "was rolled back") {
				t.Fatalf("apply error = %v, want a reported rollback", applyErr)
			}
			if !rolledBack {
				t.Fatal("rollback was not reported")
			}
			if want := []string{control.HostStatePreparing, control.HostStatePulling, control.HostStateHostBinary, control.HostStateRecreating, control.HostStateRollingBack}; !reflect.DeepEqual(states, want) {
				t.Fatalf("states = %v, want %v", states, want)
			}
			runner.assertDone()

			// Image: env pinned back to the previous tag; the scripted container
			// inspect for the rolled-back container must have matched the
			// pre-update image id (rollback fails closed otherwise).
			env, err := os.ReadFile(fixture.envPath)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(env), "CLI2API_IMAGE="+drillRepository+":"+drillCurrentVersion) {
				t.Fatalf("env = %q, want previous image pinned", env)
			}
			if strings.Contains(string(env), drillTargetVersion) {
				t.Fatalf("env still references the failed target image: %q", env)
			}

			// Database: the restored artifact was verified against the backup
			// hash by the real control.VerifySQLiteBackup path.
			wantCopies := []string{drillBackupPath, drillBackupPath, "/data/qoder.db"}
			if !reflect.DeepEqual(fixture.copied, wantCopies) {
				t.Fatalf("verified artifacts = %v, want %v", fixture.copied, wantCopies)
			}
			restoredHash, err := control.HashFileSHA256(fixture.restoredDB)
			if err != nil {
				t.Fatal(err)
			}
			if restoredHash != fixture.backupHash {
				t.Fatalf("restored database hash = %s, want backup hash %s", restoredHash, fixture.backupHash)
			}

			// Host updater: still the pre-update build, staged target discarded.
			current, err := os.ReadFile(fixture.hostPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(current) != string(previousBinary) {
				t.Fatalf("host updater = %q, want previous build", current)
			}
			currentDigest, err := control.HashFileSHA256(fixture.hostPath)
			if err != nil {
				t.Fatal(err)
			}
			if currentDigest != previousDigest {
				t.Fatalf("host updater digest = %s, want %s", currentDigest, previousDigest)
			}
			for _, leftover := range []string{fixture.hostPath + ".new", fixture.hostPath + ".new.sha256", fixture.hostPath + ".failed"} {
				if _, err := os.Stat(leftover); !os.IsNotExist(err) {
					t.Fatalf("rollback left %s behind (err=%v)", leftover, err)
				}
			}

			// Version: readiness was probed on /ready and only the previous
			// version is served, so image, database and updater agree.
			if len(fixture.probes) == 0 {
				t.Fatal("rollback never probed readiness")
			}
			for _, path := range fixture.probes {
				if path != "/ready" {
					t.Fatalf("probe path = %q, want /ready", path)
				}
			}
		})
	}
}

func TestRollbackDrillFailsClosedWhenRestoredDatabaseDiffers(t *testing.T) {
	originalOS, originalArch := updaterGOOS, updaterGOARCH
	t.Cleanup(func() { updaterGOOS, updaterGOARCH = originalOS, originalArch })
	updaterGOOS, updaterGOARCH = "linux", "amd64"

	fixture := newDrillFixture(t, drillPlatform{goos: "linux", goarch: "amd64"})
	// A restored database that is not the verified backup must not be accepted.
	fixture.restoredDB = newDrillSQLiteFixture(t, fixture.directory, "restored-drifted.db", "post-update")
	if err := os.WriteFile(fixture.hostPath, []byte("previous-updater-linux"), 0o755); err != nil {
		t.Fatal(err)
	}

	currentImage := drillRepository + ":" + drillCurrentVersion
	runner := &scriptedRunner{t: t, steps: []runnerStep{
		{name: "docker", args: []string{"inspect", "qoder-api-proxy"}, output: inspectOutputWithNetworks("sha256:old", "qoder-data", nil)},
		{name: "docker", args: []string{"image", "tag", "sha256:old", currentImage}},
		{name: "docker", args: []string{"pull", drillRepository + ":" + drillTargetVersion}},
		{name: "docker", args: []string{"image", "inspect", "--format", "{{.Id}}", drillRepository + ":" + drillTargetVersion}, output: []byte("sha256:new\n")},
		{name: "docker", args: composeArgs(fixture.envPath, fixture.compose, "up", "-d", "--no-deps", "--force-recreate", "qoder-api-proxy"), err: errors.New("recreate failed")},
		{name: "docker", args: composeArgs(fixture.envPath, fixture.compose, "stop", "qoder-api-proxy"), requireActive: true},
		{name: "docker", args: []string{"run", "--rm", "-v", "qoder-data:/data", "-e", "BACKUP_PATH=" + drillBackupPath, "--entrypoint", "/bin/sh", currentImage, "-c", restoreSQLiteScript()}, requireActive: true},
	}}
	executor, health := newDrillExecutor(t, fixture, drillPlatform{goos: "linux", goarch: "amd64"}, runner, []byte("target-updater-linux"))
	defer health.Close()

	rolledBack, err := executor.Apply(context.Background(), "job-drill-drift", ApplyRequest{
		CurrentVersion: drillCurrentVersion,
		TargetVersion:  drillTargetVersion,
		BackupPath:     drillBackupPath,
	}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "rollback failed") {
		t.Fatalf("apply error = %v, want a fail-closed rollback", err)
	}
	if rolledBack {
		t.Fatal("an inconsistent database must not be reported as a successful rollback")
	}
	runner.assertDone()
	if len(fixture.probes) != 0 {
		t.Fatalf("fail-closed rollback must not report readiness: %v", fixture.probes)
	}
}

func TestRollbackDrillRestoresAndVerifiesHostUpdaterPerPlatform(t *testing.T) {
	originalOS, originalArch := updaterGOOS, updaterGOARCH
	t.Cleanup(func() { updaterGOOS, updaterGOARCH = originalOS, originalArch })

	for _, platform := range drillPlatforms() {
		t.Run(platform.goos+"_"+platform.goarch, func(t *testing.T) {
			updaterGOOS, updaterGOARCH = platform.goos, platform.goarch
			if got, want := hostUpdaterAssetName(), "cli2api-updater_"+platform.goos+"_"+platform.goarch+func() string {
				if platform.goos == "windows" {
					return ".exe"
				}
				return ""
			}(); got != want {
				t.Fatalf("asset = %q, want %q", got, want)
			}

			directory := t.TempDir()
			hostPath := filepath.Join(directory, drillHostBinaryName(platform.goos))
			previous := []byte("previous-" + platform.goos)
			installed := []byte("failed-target-" + platform.goos)
			if err := os.WriteFile(hostPath, installed, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(hostPath+".backup", previous, 0o755); err != nil {
				t.Fatal(err)
			}
			previousDigest := sha256HexForTest(previous)
			if err := os.WriteFile(hostPath+".backup.sha256", []byte(previousDigest+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			executor := NewExecutor(ExecutorConfig{HostBinaryPath: hostPath})
			restored, err := executor.restoreHostBinary(previousDigest)
			if err != nil {
				t.Fatal(err)
			}
			if !restored {
				t.Fatal("backup was not used to restore the host updater")
			}
			if err := executor.verifyHostBinaryDigest(previousDigest); err != nil {
				t.Fatalf("restored host updater digest mismatch: %v", err)
			}
			current, err := os.ReadFile(hostPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(current) != string(previous) {
				t.Fatalf("host updater = %q, want previous build", current)
			}

			// A drifted updater with no usable backup must fail closed instead
			// of reporting a consistent rollback.
			drifted := NewExecutor(ExecutorConfig{HostBinaryPath: hostPath})
			if err := os.WriteFile(hostPath, []byte("drifted-"+platform.goos), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := drifted.verifyHostBinaryDigest(previousDigest); err == nil {
				t.Fatal("drifted host updater was accepted as the previous version")
			}
			if restored, err := drifted.restoreHostBinary(previousDigest); err != nil || restored {
				t.Fatalf("restore without a backup = restored:%v err:%v, want no restore", restored, err)
			}
		})
	}
}
