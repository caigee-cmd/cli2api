package updater

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type preflightRunner struct {
	responses map[string]struct {
		output []byte
		err    error
	}
	calls [][]string
}

func (r *preflightRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, append([]string{name}, args...))
	key := name + " " + strings.Join(args, " ")
	if response, ok := r.responses[key]; ok {
		return response.output, response.err
	}
	return nil, errors.New("unexpected command: " + key)
}

func writePreflightEnv(t *testing.T, dir, bind, retention string) string {
	t.Helper()
	path := filepath.Join(dir, ".env")
	content := "CLI2API_HOST_BIND=" + bind + "\nCLI2API_BACKUP_RETENTION=" + retention + "\nCLI2API_MASTER_KEY_HOST_PATH=/tmp/cli2api-master.key\nCLI2API_MASTER_KEY_FILE=/run/secrets/cli2api_master_key\nCLI2API_MASTER_KEY_ID=active\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeFreshLinuxPatchMetadata(t *testing.T, root string, now time.Time) {
	t.Helper()
	dir := filepath.Join(root, "var", "lib", "apt", "lists")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "stable")
	if err := os.WriteFile(path, []byte("metadata"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, now, now); err != nil {
		t.Fatal(err)
	}
	applyLog := filepath.Join(root, "var", "log", "apt", "history.log")
	if err := os.MkdirAll(filepath.Dir(applyLog), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(applyLog, []byte("Start-Date: 2026-12-20\nCommandline: apt install\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func preflightCheckStatus(report PreflightReport, name string) (string, string) {
	for _, check := range report.Checks {
		if check.Name == name {
			return check.Status, check.Detail
		}
	}
	return "", ""
}

func TestPreflightRejectsWildcardBindComposeAndPublishedPort(t *testing.T) {
	dir := t.TempDir()
	envFile := writePreflightEnv(t, dir, "0.0.0.0", "3")
	composeFile := filepath.Join(dir, "docker-compose.yml")
	if err := os.WriteFile(composeFile, []byte("services:\n  app:\n    ports:\n      - \"0.0.0.0:3010:3010\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &preflightRunner{responses: map[string]struct {
		output []byte
		err    error
	}{
		"docker ps --format {{.Names}}\t{{.Ports}}": {output: []byte("qoder-api-proxy\t0.0.0.0:3010->3010/tcp\n")},
	}}
	report, err := RunPreflight(context.Background(), PreflightConfig{
		EnvFile: envFile, ComposeFile: composeFile, ContainerName: "qoder-api-proxy",
		RootDir: t.TempDir(), GOOS: "linux", Runner: runner, Now: func() time.Time { return time.Now() },
	})
	if err == nil || !report.Failed() {
		t.Fatalf("wildcard preflight unexpectedly passed: %+v", report)
	}
	for _, name := range []string{"bind_address", "compose_ports", "port_exposure"} {
		if status, _ := preflightCheckStatus(report, name); status != "failed" {
			t.Fatalf("expected %s failure in %+v", name, report.Checks)
		}
	}
}

func TestPreflightAcceptsLoopbackAndReportsHostPatchesUnverified(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	root := t.TempDir()
	writeFreshLinuxPatchMetadata(t, root, now.Add(-24*time.Hour))
	envFile := writePreflightEnv(t, dir, "127.0.0.1", "5")
	composeFile := filepath.Join(dir, "docker-compose.yml")
	if err := os.WriteFile(composeFile, []byte("services:\n  app:\n    ports:\n      - \"127.0.0.1:3010:3010\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &preflightRunner{responses: map[string]struct {
		output []byte
		err    error
	}{
		"docker ps --format {{.Names}}\t{{.Ports}}": {output: []byte("qoder-api-proxy\t127.0.0.1:3010->3010/tcp\n")},
	}}
	report, err := RunPreflight(context.Background(), PreflightConfig{
		EnvFile: envFile, ComposeFile: composeFile, ContainerName: "qoder-api-proxy",
		RootDir: root, GOOS: "linux", Runner: runner, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("valid preflight failed: %v\n%s", err, report)
	}
	if status, detail := preflightCheckStatus(report, "host_patches"); status != "unverified/unsafe" || !strings.Contains(detail, "cannot be proven") {
		t.Fatalf("host_patches = %q %q, want unverified/unsafe", status, detail)
	}
}

func TestPreflightRejectsLinuxRootPasswordSSH(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	writeFreshLinuxPatchMetadata(t, root, now)
	envFile := writePreflightEnv(t, t.TempDir(), "127.0.0.1", "3")
	sshDir := filepath.Join(root, "etc", "ssh")
	if err := os.MkdirAll(sshDir, 0o755); err != nil {
		t.Fatal(err)
	}
	config := "PermitRootLogin yes\nPasswordAuthentication yes\n"
	if err := os.WriteFile(filepath.Join(sshDir, "sshd_config"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &preflightRunner{responses: map[string]struct {
		output []byte
		err    error
	}{
		"docker ps --format {{.Names}}\t{{.Ports}}": {output: []byte("qoder-api-proxy\t127.0.0.1:3010->3010/tcp\n")},
	}}
	report, err := RunPreflight(context.Background(), PreflightConfig{
		EnvFile: envFile, RootDir: root, GOOS: "linux", Runner: runner, Now: func() time.Time { return now },
	})
	if err == nil || !report.Failed() {
		t.Fatal("root password SSH baseline was not rejected")
	}
	if err := os.WriteFile(filepath.Join(sshDir, "sshd_config"), []byte("PermitRootLogin prohibit-password\nPasswordAuthentication no\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err = RunPreflight(context.Background(), PreflightConfig{
		EnvFile: envFile, RootDir: root, GOOS: "linux", Runner: runner, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("key-only root SSH rejected: %v\n%s", err, report)
	}
}

func TestPreflightRejectsSSHDDropInRootPassword(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	writeFreshLinuxPatchMetadata(t, root, now)
	envFile := writePreflightEnv(t, t.TempDir(), "127.0.0.1", "3")
	sshDir := filepath.Join(root, "etc", "ssh")
	if err := os.MkdirAll(filepath.Join(sshDir, "sshd_config.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "sshd_config"), []byte("PermitRootLogin prohibit-password\nPasswordAuthentication no\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "sshd_config.d", "50-cloud-init.conf"), []byte("PasswordAuthentication yes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &preflightRunner{responses: map[string]struct {
		output []byte
		err    error
	}{
		"docker ps --format {{.Names}}\t{{.Ports}}": {output: []byte("qoder-api-proxy\t127.0.0.1:3010->3010/tcp\n")},
	}}
	report, err := RunPreflight(context.Background(), PreflightConfig{
		EnvFile: envFile, RootDir: root, GOOS: "linux", Runner: runner, Now: func() time.Time { return now },
	})
	if err == nil || !report.Failed() {
		t.Fatalf("sshd drop-in password login was not rejected: %+v", report)
	}
	if status, _ := preflightCheckStatus(report, "ssh_baseline"); status != "failed" {
		t.Fatalf("ssh_baseline = %q, want failed", status)
	}
}

func TestPreflightAcceptsDNFApplyEvidenceAsUnverified(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	dnfLog := filepath.Join(root, "var", "log", "dnf.log")
	if err := os.MkdirAll(filepath.Dir(dnfLog), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dnfLog, []byte("2026-12-20T10:00:00Z Installed: kernel\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	envFile := writePreflightEnv(t, t.TempDir(), "127.0.0.1", "3")
	runner := &preflightRunner{responses: map[string]struct {
		output []byte
		err    error
	}{
		"docker ps --format {{.Names}}\t{{.Ports}}": {output: []byte("qoder-api-proxy\t127.0.0.1:3010->3010/tcp\n")},
	}}
	report, err := RunPreflight(context.Background(), PreflightConfig{
		EnvFile: envFile, RootDir: root, GOOS: "linux", Runner: runner, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("dnf-based Linux preflight failed: %v\n%s", err, report)
	}
	if status, detail := preflightCheckStatus(report, "host_patches"); status != "unverified/unsafe" || !strings.Contains(detail, "cannot be proven") {
		t.Fatalf("host_patches = %q %q, want unverified/unsafe", status, detail)
	}
}

func TestPreflightLinuxHostPatchEvidenceIsNeverClaimedFromMtime(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	runner := &preflightRunner{responses: map[string]struct {
		output []byte
		err    error
	}{
		"docker ps --format {{.Names}}\t{{.Ports}}": {output: []byte("qoder-api-proxy\t127.0.0.1:3010->3010/tcp\n")},
	}}

	// Fresh metadata alone (no package-apply proof) fails closed.
	root := t.TempDir()
	writeFreshLinuxPatchMetadata(t, root, now)
	_ = os.Remove(filepath.Join(root, "var", "log", "apt", "history.log"))
	envFile := writePreflightEnv(t, t.TempDir(), "127.0.0.1", "3")
	report, err := RunPreflight(context.Background(), PreflightConfig{EnvFile: envFile, RootDir: root, GOOS: "linux", Runner: runner, Now: func() time.Time { return now }})
	if err == nil || !report.Failed() {
		t.Fatal("mtime-only host metadata was accepted as patch evidence")
	}
	if status, _ := preflightCheckStatus(report, "host_patches"); status != "failed" {
		t.Fatalf("host_patches = %q, want failed", status)
	}

	// Unknown host state with an apply log still reports unverified/unsafe.
	unknown := t.TempDir()
	writeFreshLinuxPatchMetadata(t, unknown, now)
	report, err = RunPreflight(context.Background(), PreflightConfig{EnvFile: envFile, RootDir: unknown, GOOS: "linux", Runner: runner, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("unknown host state should report unverified/unsafe, not pass silently: %v\n%s", err, report)
	}
	if status, detail := preflightCheckStatus(report, "host_patches"); status != "unverified/unsafe" || !strings.Contains(detail, "cannot be proven") {
		t.Fatalf("host_patches = %q %q, want unverified/unsafe", status, detail)
	}

	// Pending reboot fails closed even when metadata and apply logs are fresh.
	reboot := t.TempDir()
	writeFreshLinuxPatchMetadata(t, reboot, now)
	rebootFile := filepath.Join(reboot, "var", "run", "reboot-required")
	if err := os.MkdirAll(filepath.Dir(rebootFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rebootFile, []byte("reboot"), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err = RunPreflight(context.Background(), PreflightConfig{EnvFile: envFile, RootDir: reboot, GOOS: "linux", Runner: runner, Now: func() time.Time { return now }})
	if err == nil || !report.Failed() {
		t.Fatal("pending host reboot was not rejected")
	}
	if status, _ := preflightCheckStatus(report, "host_patches"); status != "failed" {
		t.Fatalf("host_patches = %q, want failed", status)
	}
}

func TestPreflightUpdaterListenMatchesServiceLoopbackCheck(t *testing.T) {
	root := t.TempDir()
	writeFreshLinuxPatchMetadata(t, root, time.Now())
	runner := &preflightRunner{responses: map[string]struct {
		output []byte
		err    error
	}{
		"docker ps --format {{.Names}}\t{{.Ports}}": {output: []byte("qoder-api-proxy\t127.0.0.1:3010->3010/tcp\n")},
	}}
	for _, address := range []string{"127.0.0.1:3011", "[::1]:3011", "localhost:3011"} {
		service := NewService(Config{ListenAddress: address, AuthToken: "token"}, nil)
		listener, _, serviceErr := service.listen()
		if listener != nil {
			listener.Close()
		}
		if serviceErr != nil {
			t.Fatalf("service rejected %q: %v", address, serviceErr)
		}
		envFile := writePreflightEnv(t, t.TempDir(), "127.0.0.1", "3")
		report, err := RunPreflight(context.Background(), PreflightConfig{EnvFile: envFile, GOOS: "linux", RootDir: root, UpdaterListen: address, Runner: runner})
		if err != nil {
			t.Fatalf("preflight rejected %q: %v\n%s", address, err, report)
		}
	}
	for _, address := range []string{"0.0.0.0:3011", "[::]:3011", "192.168.1.10:3011", "not-an-address"} {
		envFile := writePreflightEnv(t, t.TempDir(), "127.0.0.1", "3")
		report, err := RunPreflight(context.Background(), PreflightConfig{EnvFile: envFile, GOOS: "linux", RootDir: root, UpdaterListen: address, Runner: runner})
		if err == nil || !report.Failed() {
			t.Fatalf("preflight accepted non-loopback listen %q: %+v", address, report)
		}
		if status, _ := preflightCheckStatus(report, "updater_listen"); status != "failed" {
			t.Fatalf("updater_listen = %q for %q, want failed", status, address)
		}
	}
}

func TestPreflightDarwinAndWindowsPatchChecks(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	dockerKey := "docker ps --format {{.Names}}\t{{.Ports}}"
	darwinRunner := &preflightRunner{responses: map[string]struct {
		output []byte
		err    error
	}{
		dockerKey:                            {output: []byte("qoder-api-proxy\t127.0.0.1:3010->3010/tcp\n")},
		"/usr/sbin/softwareupdate --history": {output: []byte("Display Name Version Date\nmacOS 15.2 2026-12-20 10:00:00\n")},
	}}
	envFile := writePreflightEnv(t, t.TempDir(), "127.0.0.1", "3")
	report, err := RunPreflight(context.Background(), PreflightConfig{EnvFile: envFile, GOOS: "darwin", Runner: darwinRunner, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("recent macOS update rejected: %v\n%s", err, report)
	}
	if status, _ := preflightCheckStatus(report, "host_patches"); status != "unverified/unsafe" {
		t.Fatalf("macOS host_patches = %q, want unverified/unsafe", status)
	}
	darwinRunner.responses["/usr/sbin/softwareupdate --history"] = struct {
		output []byte
		err    error
	}{output: []byte("macOS 15.0 2025-01-01 10:00:00\n")}
	report, err = RunPreflight(context.Background(), PreflightConfig{EnvFile: envFile, GOOS: "darwin", Runner: darwinRunner, Now: func() time.Time { return now }})
	if err == nil || !report.Failed() {
		t.Fatal("stale macOS update was not rejected")
	}

	windowsRunner := &preflightRunner{responses: map[string]struct {
		output []byte
		err    error
	}{
		dockerKey: {output: []byte("qoder-api-proxy\t127.0.0.1:3010->3010/tcp\n")},
		"reg query HKLM\\SOFTWARE\\Microsoft\\Windows\\CurrentVersion\\Component Based Servicing\\RebootPending":                                                                                                             {err: errors.New("not found")},
		"reg query HKLM\\SOFTWARE\\Microsoft\\Windows\\CurrentVersion\\WindowsUpdate\\Auto Update\\RebootRequired":                                                                                                           {err: errors.New("not found")},
		"powershell -NoProfile -NonInteractive -Command $h = Get-HotFix | Where-Object { $_.InstalledOn } | Sort-Object InstalledOn -Descending | Select-Object -First 1; if ($h) { $h.InstalledOn.ToString('yyyy-MM-dd') }": {output: []byte("2026-12-18\n")},
	}}
	report, err = RunPreflight(context.Background(), PreflightConfig{EnvFile: envFile, GOOS: "windows", Runner: windowsRunner, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("recent Windows hotfix rejected: %v\n%s", err, report)
	}
	if status, _ := preflightCheckStatus(report, "host_patches"); status != "unverified/unsafe" {
		t.Fatalf("Windows host_patches = %q, want unverified/unsafe", status)
	}
	windowsRunner.responses["reg query HKLM\\SOFTWARE\\Microsoft\\Windows\\CurrentVersion\\Component Based Servicing\\RebootPending"] = struct {
		output []byte
		err    error
	}{output: []byte("pending")}
	report, err = RunPreflight(context.Background(), PreflightConfig{EnvFile: envFile, GOOS: "windows", Runner: windowsRunner, Now: func() time.Time { return now }})
	if err == nil || !report.Failed() {
		t.Fatal("pending Windows reboot was not rejected")
	}
}

func TestPreflightRejectsInvalidBackupRetention(t *testing.T) {
	dir := t.TempDir()
	envFile := writePreflightEnv(t, dir, "127.0.0.1", "99")
	runner := &preflightRunner{responses: map[string]struct {
		output []byte
		err    error
	}{"docker ps --format {{.Names}}\t{{.Ports}}": {output: []byte("qoder-api-proxy\t127.0.0.1:3010->3010/tcp\n")}}}
	report, err := RunPreflight(context.Background(), PreflightConfig{EnvFile: envFile, GOOS: "linux", RootDir: t.TempDir(), Runner: runner})
	if err == nil || !report.Failed() {
		t.Fatal("invalid backup retention was accepted")
	}
}

func TestPreflightRequiresExternalMasterKeyProvisioning(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	writeFreshLinuxPatchMetadata(t, root, now)
	runner := &preflightRunner{responses: map[string]struct {
		output []byte
		err    error
	}{
		"docker ps --format {{.Names}}\t{{.Ports}}": {output: []byte("qoder-api-proxy\t127.0.0.1:3010->3010/tcp\n")},
	}}
	envFile := ""
	report, err := RunPreflight(context.Background(), PreflightConfig{EnvFile: envFile, RootDir: root, GOOS: "linux", Runner: runner, Now: func() time.Time { return now }})
	if err == nil || !report.Failed() {
		t.Fatal("missing master key provisioning was accepted")
	}
	if status, _ := preflightCheckStatus(report, "master_key"); status != "failed" {
		t.Fatalf("master_key = %q, want failed", status)
	}
	envFile = writePreflightEnv(t, t.TempDir(), "127.0.0.1", "3")
	report, err = RunPreflight(context.Background(), PreflightConfig{EnvFile: envFile, RootDir: root, GOOS: "linux", Runner: runner, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("configured master key rejected: %v\n%s", err, report)
	}
	if status, _ := preflightCheckStatus(report, "master_key"); status != "ok" {
		t.Fatalf("master_key = %q, want ok", status)
	}
}
