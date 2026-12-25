package updater

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// PreflightConfig describes one host security preflight run.
type PreflightConfig struct {
	EnvFile       string
	ComposeFile   string
	ContainerName string
	RootDir       string
	GOOS          string
	UpdaterListen string
	Runner        runner
	Now           func() time.Time
}

type preflightCommandRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type runner = preflightCommandRunner

// PreflightCheck is one immutable preflight result.
type PreflightCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// PreflightReport is the complete preflight result. Unverified checks are not
// reported as passing: they are explicitly surfaced as unverified/unsafe.
type PreflightReport struct {
	Checks []PreflightCheck `json:"checks"`
}

func (r PreflightReport) Failed() bool {
	for _, c := range r.Checks {
		if c.Status == "failed" {
			return true
		}
	}
	return false
}

func (r PreflightReport) String() string {
	var b strings.Builder
	for _, c := range r.Checks {
		fmt.Fprintf(&b, "%-24s %-18s %s\n", c.Name, c.Status, c.Detail)
	}
	return b.String()
}

func (r *PreflightReport) add(name, status, detail string) {
	r.Checks = append(r.Checks, PreflightCheck{Name: name, Status: status, Detail: detail})
}

var envKeyPattern = regexp.MustCompile(`(?m)^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$`)

func readPreflightEnv(path string) map[string]string {
	env := map[string]string{}
	if strings.TrimSpace(path) == "" {
		return env
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return env
	}
	for _, line := range strings.Split(string(raw), "\n") {
		m := envKeyPattern.FindStringSubmatch(strings.TrimSuffix(line, "\r"))
		if len(m) != 3 {
			continue
		}
		value := strings.TrimSpace(m[2])
		value = strings.Trim(value, `"'`)
		env[m[1]] = value
	}
	return env
}

func isLoopbackBind(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	host := value
	if h, _, err := net.SplitHostPort(value); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (c PreflightConfig) goos() string {
	if strings.TrimSpace(c.GOOS) != "" {
		return strings.TrimSpace(c.GOOS)
	}
	return "linux"
}

func (c PreflightConfig) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c PreflightConfig) root() string {
	if strings.TrimSpace(c.RootDir) != "" {
		return c.RootDir
	}
	return "/"
}

func (c PreflightConfig) composeFile() string {
	if strings.TrimSpace(c.ComposeFile) != "" {
		return c.ComposeFile
	}
	root := c.root()
	if root == "/" {
		return "/opt/cli2api/docker-compose.yml"
	}
	return filepath.Join(root, "docker-compose.yml")
}

func (c PreflightConfig) containerName() string {
	if strings.TrimSpace(c.ContainerName) != "" {
		return c.ContainerName
	}
	return "qoder-api-proxy"
}

func checkUpdaterListen(add func(string, string, string), listen string) {
	if strings.TrimSpace(listen) == "" {
		add("updater_listen", "ok", "no TCP listener configured")
		return
	}
	if !isLoopbackBind(listen) {
		add("updater_listen", "failed", "updater TCP listener must be loopback")
		return
	}
	add("updater_listen", "ok", "updater TCP listener is loopback")
}

func checkEnvBind(env map[string]string, add func(string, string, string)) {
	value := strings.TrimSpace(env["CLI2API_HOST_BIND"])
	if value == "" || !isLoopbackBind(value) {
		add("bind_address", "failed", "CLI2API_HOST_BIND must be loopback (127.0.0.1/localhost/[::1])")
		return
	}
	add("bind_address", "ok", "host bind is loopback")
}

func checkComposePorts(path string, add func(string, string, string)) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			add("compose_ports", "unverified/unsafe", "compose file missing; cannot verify published ports")
			return
		}
		add("compose_ports", "failed", "cannot read compose file")
		return
	}
	text := string(raw)
	lines := strings.Split(text, "\n")
	bad := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "- ") && !strings.Contains(trimmed, "ports:") {
			continue
		}
		if strings.Contains(line, "3010:3010") || strings.Contains(line, "3011:3011") {
			portLine := trimmed
			if i+1 < len(lines) {
				portLine += " " + strings.TrimSpace(lines[i+1])
			}
			if strings.Contains(trimmed, "0.0.0.0") || strings.Contains(trimmed, "[::]") ||
				(!strings.Contains(trimmed, "127.0.0.1") && !strings.Contains(trimmed, "[::1]") && !strings.Contains(trimmed, "localhost") && strings.Contains(trimmed, ":")) {
				bad = true
			}
			_ = portLine
		}
	}
	if bad {
		add("compose_ports", "failed", "compose publishes service ports on a non-loopback address")
		return
	}
	add("compose_ports", "ok", "compose published ports are loopback-only")
}

func checkContainerPorts(ctx context.Context, cfg PreflightConfig, add func(string, string, string)) {
	if cfg.Runner == nil {
		add("port_exposure", "unverified/unsafe", "no command runner; container port exposure cannot be verified")
		return
	}
	out, err := cfg.Runner.Run(ctx, "docker", "ps", "--format", "{{.Names}}\t{{.Ports}}")
	if err != nil {
		add("port_exposure", "failed", "cannot inspect Docker port bindings")
		return
	}
	name := cfg.containerName()
	found := false
	for _, line := range strings.Split(string(out), "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), "\t", 2)
		if len(parts) != 2 || parts[0] != name {
			continue
		}
		found = true
		for _, mapping := range strings.Split(parts[1], ",") {
			mapping = strings.TrimSpace(mapping)
			if !strings.Contains(mapping, "->") {
				continue
			}
			left := strings.SplitN(mapping, "->", 2)[0]
			host := left
			if h, _, err := net.SplitHostPort(left); err == nil {
				host = h
			}
			host = strings.Trim(host, "[]")
			if host == "" || host == "0.0.0.0" || host == "::" || (net.ParseIP(host) != nil && !net.ParseIP(host).IsLoopback() && net.ParseIP(host).IsUnspecified()) {
				add("port_exposure", "failed", "container port is published on all interfaces")
				return
			}
			if ip := net.ParseIP(host); ip != nil && !ip.IsLoopback() {
				add("port_exposure", "failed", "container port is published on a non-loopback interface")
				return
			}
		}
	}
	if !found {
		add("port_exposure", "failed", "managed container is not running or cannot be found")
		return
	}
	add("port_exposure", "ok", "container ports are loopback-only")
}

func checkLinuxSSHBaseline(root string, add func(string, string, string)) {
	configPath := filepath.Join(root, "etc", "ssh", "sshd_config")
	paths := []string{configPath}
	dropInDir := filepath.Join(root, "etc", "ssh", "sshd_config.d")
	entries, dirErr := os.ReadDir(dropInDir)
	if dirErr != nil && !errors.Is(dirErr, os.ErrNotExist) {
		add("ssh_baseline", "failed", "cannot read sshd_config.d")
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(strings.ToLower(entry.Name()), ".conf") {
			paths = append(paths, filepath.Join(dropInDir, entry.Name()))
		}
	}
	readAny := false
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			add("ssh_baseline", "failed", "cannot read sshd configuration")
			return
		}
		readAny = true
		if sshConfigAllowsPasswordLogin(string(raw)) {
			add("ssh_baseline", "failed", "SSH root password login is enabled")
			return
		}
	}
	if !readAny {
		add("ssh_baseline", "unverified/unsafe", "sshd_config not found; SSH root/password baseline cannot be proven")
		return
	}
	add("ssh_baseline", "ok", "SSH root password login is disabled")
}

func sshConfigAllowsPasswordLogin(raw string) bool {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		key := strings.ToLower(fields[0])
		value := strings.ToLower(fields[1])
		if (key == "permitrootlogin" && value == "yes") ||
			((key == "passwordauthentication" ||
				key == "kbdinteractiveauthentication" ||
				key == "challengeresponseauthentication") && value == "yes") {
			return true
		}
	}
	return false
}

func nonEmptyFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Size() > 0
}

func existingPath(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func checkLinuxPatches(root string, add func(string, string, string)) {
	rebootFile := filepath.Join(root, "var", "run", "reboot-required")
	if existingPath(rebootFile) {
		add("host_patches", "failed", "host reports pending reboot; apply security updates and reboot before deployment")
		return
	}
	applyLogs := []string{
		filepath.Join(root, "var", "log", "apt", "history.log"),
		filepath.Join(root, "var", "log", "dnf.log"),
		filepath.Join(root, "var", "log", "dnf.rpm.log"),
		filepath.Join(root, "var", "log", "yum.log"),
	}
	for _, path := range applyLogs {
		if nonEmptyFile(path) {
			// Even with package-manager history, update completeness cannot be
			// proven from local filesystem evidence alone.
			add("host_patches", "unverified/unsafe", "installed security update completeness cannot be proven from metadata; verify with host package manager")
			return
		}
	}
	metadataPaths := []string{
		filepath.Join(root, "var", "lib", "apt", "lists"),
		filepath.Join(root, "var", "cache", "dnf"),
		filepath.Join(root, "var", "cache", "yum"),
		filepath.Join(root, "var", "lib", "dnf"),
	}
	for _, path := range metadataPaths {
		if existingPath(path) {
			add("host_patches", "failed", "package metadata exists without package-manager apply log evidence")
			return
		}
	}
	add("host_patches", "unverified/unsafe", "no package-manager apply log found; installed security update completeness cannot be proven")
}

func readDotEnvValue(env map[string]string, key string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return strings.TrimSpace(env[key])
}

// checkMasterKeyProvisioning verifies that the deployment has an operator-
// supplied external master key configured without reading or logging material.
func checkMasterKeyProvisioning(env map[string]string, add func(string, string, string)) {
	keyFile := readDotEnvValue(env, "CLI2API_MASTER_KEY_FILE")
	keyID := readDotEnvValue(env, "CLI2API_MASTER_KEY_ID")
	hostPath := readDotEnvValue(env, "CLI2API_MASTER_KEY_HOST_PATH")
	if keyFile == "" || keyID == "" || hostPath == "" {
		add("master_key", "failed", "missing CLI2API_MASTER_KEY_HOST_PATH, CLI2API_MASTER_KEY_FILE, or CLI2API_MASTER_KEY_ID; provision an external read-only key before deployment")
		return
	}
	add("master_key", "ok", "external master key path and id configured")
}

func checkBackupRetention(env map[string]string, add func(string, string, string)) {
	value := strings.TrimSpace(env["CLI2API_BACKUP_RETENTION"])
	if value == "" {
		add("backup_retention", "unverified/unsafe", "CLI2API_BACKUP_RETENTION is not configured; default retention must be documented and pinned")
		return
	}
	var n int
	if _, err := fmt.Sscanf(value, "%d", &n); err != nil || n < 1 || n > 30 {
		add("backup_retention", "failed", "CLI2API_BACKUP_RETENTION must be between 1 and 30")
		return
	}
	add("backup_retention", "ok", "backup retention is bounded")
}

func latestPatchDateFromText(text string) (time.Time, bool) {
	layout := "2006-01-02"
	best := time.Time{}
	found := false
	for _, field := range strings.FieldsFunc(text, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}) {
		if t, err := time.Parse(layout, field); err == nil {
			if !found || t.After(best) {
				best, found = t, true
			}
		}
	}
	return best, found
}

func checkDarwinPatches(ctx context.Context, cfg PreflightConfig, add func(string, string, string)) {
	if cfg.Runner == nil {
		add("host_patches", "unverified/unsafe", "softwareupdate history cannot be queried")
		return
	}
	out, err := cfg.Runner.Run(ctx, "/usr/sbin/softwareupdate", "--history")
	if err != nil {
		add("host_patches", "failed", "softwareupdate history query failed")
		return
	}
	latest, ok := latestPatchDateFromText(string(out))
	if !ok {
		add("host_patches", "unverified/unsafe", "installed security update completeness cannot be proven (no update date found)")
		return
	}
	if cfg.now().Sub(latest) > 30*24*time.Hour {
		add("host_patches", "failed", "most recent operating system update is older than 30 days")
		return
	}
	add("host_patches", "unverified/unsafe", "recent update date found but installed security update completeness cannot be proven")
}

func checkWindowsPatches(ctx context.Context, cfg PreflightConfig, add func(string, string, string)) {
	if cfg.Runner == nil {
		add("host_patches", "unverified/unsafe", "Windows patch state cannot be queried")
		return
	}
	pendingKeys := []string{
		`HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending`,
		`HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\WindowsUpdate\Auto Update\RebootRequired`,
	}
	for _, key := range pendingKeys {
		if _, err := cfg.Runner.Run(ctx, "reg", "query", key); err == nil {
			add("host_patches", "failed", "Windows reports a pending reboot; apply updates and reboot")
			return
		}
	}
	cmd := "$h = Get-HotFix | Where-Object { $_.InstalledOn } | Sort-Object InstalledOn -Descending | Select-Object -First 1; if ($h) { $h.InstalledOn.ToString('yyyy-MM-dd') }"
	out, err := cfg.Runner.Run(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", cmd)
	if err != nil {
		add("host_patches", "failed", "Windows hotfix inventory query failed")
		return
	}
	latest, ok := latestPatchDateFromText(string(out))
	if !ok {
		add("host_patches", "unverified/unsafe", "installed security update completeness cannot be proven (no hotfix date found)")
		return
	}
	if cfg.now().Sub(latest) > 30*24*time.Hour {
		add("host_patches", "failed", "most recent Windows hotfix is older than 30 days")
		return
	}
	add("host_patches", "unverified/unsafe", "recent hotfix date found but installed security update completeness cannot be proven")
}

// RunPreflight runs the complete host safety preflight. The report is returned
// even when err is non-nil so callers can print all checks before failing.
func RunPreflight(ctx context.Context, cfg PreflightConfig) (PreflightReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var report PreflightReport
	add := report.add
	goos := cfg.goos()
	env := readPreflightEnv(cfg.EnvFile)

	checkMasterKeyProvisioning(env, add)
	checkUpdaterListen(add, cfg.UpdaterListen)
	checkEnvBind(env, add)
	checkComposePorts(cfg.composeFile(), add)
	checkContainerPorts(ctx, cfg, add)
	checkBackupRetention(env, add)

	switch goos {
	case "linux":
		checkLinuxSSHBaseline(cfg.root(), add)
		checkLinuxPatches(cfg.root(), add)
	case "darwin":
		checkDarwinPatches(ctx, cfg, add)
	case "windows":
		checkWindowsPatches(ctx, cfg, add)
	default:
		add("host_patches", "unverified/unsafe", "host patch state cannot be proven on this platform")
	}
	if report.Failed() {
		return report, errors.New("host security preflight failed")
	}
	return report, nil
}
