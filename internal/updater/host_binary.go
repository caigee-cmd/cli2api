package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	control "github.com/caigee-cmd/cli2api/internal/update"
)

const maxHostBinaryBytes = 64 << 20

// A stalled release-asset download must not consume the whole update
// preparation window. The running image contains the same updater binary, so
// after this bound Apply can safely fall back to copying it from the container.
var hostBinaryDownloadTimeout = 2 * time.Minute

var (
	hostBinaryRetryAttempts = 4
	hostBinaryRetryDelay    = 250 * time.Millisecond
	updaterGOOS             = runtime.GOOS
	updaterGOARCH           = runtime.GOARCH
)

type expectedHostBinaryDigestKey struct{}

func withExpectedHostBinaryDigest(ctx context.Context, digest string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	digest = strings.TrimSpace(digest)
	if digest == "" {
		return ctx
	}
	return context.WithValue(ctx, expectedHostBinaryDigestKey{}, digest)
}

func expectedHostBinaryDigest(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	value, _ := ctx.Value(expectedHostBinaryDigestKey{}).(string)
	return strings.TrimSpace(value)
}

type hostBinaryMeta struct {
	Repository string `json:"repository"`
	Version    string `json:"version"`
	Asset      string `json:"asset"`
	Digest     string `json:"digest"`
}

func (e *Executor) stageHostBinary(ctx context.Context, version string, progress func(string)) error {
	return e.stageHostBinaryFromRepo(ctx, e.config.GitHubRepo, version, progress)
}

func (e *Executor) stageHostBinaryFromRepo(ctx context.Context, githubRepository, version string, progress func(string)) error {
	hostPath := strings.TrimSpace(e.config.HostBinaryPath)
	if hostPath == "" {
		return nil
	}
	if progress != nil {
		progress(control.HostStateHostBinary)
	}
	expected := expectedHostBinaryDigest(ctx)
	if expected != "" {
		normalized, err := control.ValidateSHA256(expected)
		if err != nil {
			return fmt.Errorf("invalid expected host updater digest: %w", err)
		}
		expected = normalized
	}
	asset := hostUpdaterAssetName()
	downloadCtx, cancel := context.WithTimeout(ctx, hostBinaryDownloadTimeout)
	defer cancel()
	if e.fetch != nil {
		return e.stageHostBinaryFromFetch(downloadCtx, hostPath, githubRepository, version, asset, expected)
	}
	return e.stageHostBinaryResumable(downloadCtx, hostPath, githubRepository, version, asset, expected)
}

func (e *Executor) stageHostBinaryFromFetch(ctx context.Context, hostPath, githubRepository, version, asset, expected string) error {
	staged := hostPath + ".new"
	if digest, ok := existingStagedDigest(staged); ok && (expected == "" || digest == expected) {
		control.ReportJobMetadata(ctx, control.JobMetadata{HostBinaryDigest: digest})
		return nil
	}
	body, err := e.fetch(ctx, version, asset)
	if err != nil {
		return fmt.Errorf("download host updater: %w", err)
	}
	if len(body) == 0 || len(body) > maxHostBinaryBytes {
		return fmt.Errorf("host updater is empty or too large")
	}
	checksums, err := e.fetch(ctx, version, "cli2api-updater_checksums.txt")
	if err != nil {
		return fmt.Errorf("download host updater checksums: %w", err)
	}
	digest, err := parseHostBinaryChecksum(asset, checksums)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(body)
	actual := hex.EncodeToString(sum[:])
	if actual != digest {
		return fmt.Errorf("host updater checksum mismatch")
	}
	if expected != "" && actual != expected {
		return fmt.Errorf("host updater digest does not match the pinned job digest")
	}
	if err := writeEnvFileAtomic(staged, 0o755, body); err != nil {
		return fmt.Errorf("write staged host updater: %w", err)
	}
	if err := os.WriteFile(staged+".sha256", []byte(actual+"\n"), 0o600); err != nil {
		_ = os.Remove(staged)
		return fmt.Errorf("write staged host updater digest: %w", err)
	}
	control.ReportJobMetadata(ctx, control.JobMetadata{HostBinaryDigest: actual})
	return nil
}

func (e *Executor) stageHostBinaryResumable(ctx context.Context, hostPath, githubRepository, version, asset, expected string) error {
	staged := hostPath + ".new"
	sidecar := staged + ".sha256"
	part := staged + ".part"
	metaPath := part + ".meta"

	if digest, ok := existingStagedDigest(staged); ok {
		if expected == "" || digest == expected {
			control.ReportJobMetadata(ctx, control.JobMetadata{HostBinaryDigest: digest})
			return nil
		}
		_ = os.Remove(staged)
		_ = os.Remove(sidecar)
	}

	digest := expected
	if digest == "" {
		if meta, ok := readHostBinaryMeta(metaPath); ok && meta.Repository == githubRepository && meta.Version == version && meta.Asset == asset {
			if normalized, err := control.ValidateSHA256(meta.Digest); err == nil {
				digest = normalized
			}
		}
	}
	if digest == "" {
		checksums, err := e.downloadReleaseFileFromRepo(ctx, githubRepository, version, "cli2api-updater_checksums.txt")
		if err != nil {
			return fmt.Errorf("download host updater checksums: %w", err)
		}
		digest, err = parseHostBinaryChecksum(asset, checksums)
		if err != nil {
			return err
		}
	}
	if existingMeta, ok := readHostBinaryMeta(metaPath); ok && existingMeta.Digest != digest {
		_ = os.Remove(part)
		_ = os.Remove(metaPath)
	}
	meta := hostBinaryMeta{Repository: githubRepository, Version: version, Asset: asset, Digest: digest}
	if err := writeHostBinaryMeta(metaPath, meta); err != nil {
		return fmt.Errorf("persist host updater download digest: %w", err)
	}
	if info, err := os.Stat(part); err == nil {
		if info.Size() > maxHostBinaryBytes {
			_ = os.Remove(part)
		} else if info.Size() > 0 {
			if actual, hashErr := control.HashFileSHA256(part); hashErr == nil && actual == digest {
				return e.publishHostBinary(ctx, part, staged, digest)
			}
		}
	}

	downloadURL := e.releaseAssetURL(githubRepository, version, asset)
	var lastErr error
	attempts := hostBinaryRetryAttempts
	if attempts < 1 {
		attempts = 1
	}
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		lastErr = e.downloadHostBinaryAttempt(ctx, downloadURL, part, digest)
		if lastErr == nil {
			return e.publishHostBinary(ctx, part, staged, digest)
		}
		if attempt+1 < attempts {
			if !sleepWithContext(ctx, hostBinaryRetryDelay*time.Duration(attempt+1)) {
				return ctx.Err()
			}
		}
	}
	return fmt.Errorf("download host updater after %d attempts: %w", attempts, lastErr)
}

func (e *Executor) downloadHostBinaryAttempt(ctx context.Context, rawURL, partPath, expected string) error {
	offset := int64(0)
	if info, err := os.Stat(partPath); err == nil {
		offset = info.Size()
	} else if !os.IsNotExist(err) {
		return err
	}
	if offset > maxHostBinaryBytes {
		_ = os.Remove(partPath)
		offset = 0
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "cli2api-updater")
	req.Header.Set("Accept", "application/octet-stream")
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	if token := strings.TrimSpace(e.config.GitHubToken); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := e.download
	if client == nil {
		client = newDownloadHTTPClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if e.assetURL == nil {
		if err := validateHostBinaryURL(resp.Request.URL.String()); err != nil {
			return err
		}
	}
	switch resp.StatusCode {
	case http.StatusOK:
		offset = 0
	case http.StatusPartialContent:
		if offset == 0 {
			return fmt.Errorf("unexpected partial content without a resumable range")
		}
		contentRange := strings.TrimSpace(resp.Header.Get("Content-Range"))
		if !strings.HasPrefix(contentRange, fmt.Sprintf("bytes %d-", offset)) {
			return fmt.Errorf("unexpected Content-Range %q for offset %d", contentRange, offset)
		}
	case http.StatusRequestedRangeNotSatisfiable:
		if actual, err := control.HashFileSHA256(partPath); err == nil && actual == expected {
			return nil
		}
		_ = os.Remove(partPath)
		return fmt.Errorf("range request was rejected; partial download discarded")
	default:
		return fmt.Errorf("GitHub asset returned %d", resp.StatusCode)
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_APPEND
	if offset == 0 {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	file, err := os.OpenFile(partPath, flags, 0o600)
	if err != nil {
		return err
	}
	remaining := maxHostBinaryBytes - offset
	written, copyErr := io.Copy(file, io.LimitReader(resp.Body, remaining+1))
	syncErr := file.Sync()
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	if written > remaining {
		_ = os.Remove(partPath)
		return fmt.Errorf("host updater exceeds %d bytes", maxHostBinaryBytes)
	}
	return nil
}

func (e *Executor) publishHostBinary(ctx context.Context, partPath, stagedPath, expected string) error {
	actual, err := control.HashFileSHA256(partPath)
	if err != nil {
		return err
	}
	if actual != expected {
		_ = os.Remove(partPath)
		return fmt.Errorf("host updater digest mismatch: got %s, want %s", actual, expected)
	}
	if err := os.Chmod(partPath, 0o755); err != nil {
		return err
	}
	if err := os.Rename(partPath, stagedPath); err != nil {
		return fmt.Errorf("publish staged host updater: %w", err)
	}
	if err := os.WriteFile(stagedPath+".sha256", []byte(actual+"\n"), 0o600); err != nil {
		return err
	}
	_ = os.Remove(stagedPath + ".part.meta")
	if err := syncDirectory(filepath.Dir(stagedPath)); err != nil {
		return err
	}
	control.ReportJobMetadata(ctx, control.JobMetadata{HostBinaryDigest: actual})
	return nil
}

func (e *Executor) verifyStagedHostBinary(expected string) error {
	hostPath := strings.TrimSpace(e.config.HostBinaryPath)
	if hostPath == "" || strings.TrimSpace(expected) == "" {
		return nil
	}
	staged := hostPath + ".new"
	if _, err := os.Stat(staged); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	normalized, err := control.ValidateSHA256(expected)
	if err != nil {
		return err
	}
	actual, err := control.HashFileSHA256(staged)
	if err != nil {
		return err
	}
	if actual != normalized {
		return fmt.Errorf("staged host updater digest mismatch: got %s, want %s", actual, normalized)
	}
	return nil
}

func (e *Executor) refreshStagedHostBinaryFromContainer(ctx context.Context) error {
	hostPath := strings.TrimSpace(e.config.HostBinaryPath)
	if hostPath == "" {
		return nil
	}
	staged := hostPath + ".new"
	source := e.config.ContainerName + ":/app/cli2api-updater"
	if _, err := e.runner.Run(ctx, "docker", "cp", source, staged); err != nil {
		return err
	}
	if err := os.Chmod(staged, 0o755); err != nil {
		return err
	}
	digest, err := control.HashFileSHA256(staged)
	if err != nil {
		return err
	}
	expected := expectedHostBinaryDigest(ctx)
	if expected != "" {
		normalized, err := control.ValidateSHA256(expected)
		if err != nil {
			return err
		}
		if digest != normalized {
			_ = os.Remove(staged)
			return fmt.Errorf("container host updater digest mismatch: got %s, want %s", digest, normalized)
		}
	}
	if err := os.WriteFile(staged+".sha256", []byte(digest+"\n"), 0o600); err != nil {
		return err
	}
	control.ReportJobMetadata(ctx, control.JobMetadata{HostBinaryDigest: digest})
	return nil
}

func (e *Executor) clearHostBinaryBackup() {
	hostPath := strings.TrimSpace(e.config.HostBinaryPath)
	if hostPath == "" {
		return
	}
	_ = os.Remove(hostPath + ".backup")
	_ = os.Remove(hostPath + ".backup.sha256")
	_ = os.Remove(hostPath + ".failed")
}

func (e *Executor) verifyHostBinaryDigest(expected string) error {
	expected = strings.TrimSpace(expected)
	if expected == "" {
		return nil
	}
	hostPath := strings.TrimSpace(e.config.HostBinaryPath)
	if hostPath == "" {
		return nil
	}
	normalized, err := control.ValidateSHA256(expected)
	if err != nil {
		return fmt.Errorf("invalid expected host updater digest: %w", err)
	}
	actual, err := hostBinaryDigestIfPresent(hostPath)
	if err != nil {
		return fmt.Errorf("hash host updater: %w", err)
	}
	if actual != normalized {
		return fmt.Errorf("host updater digest mismatch: got %s, want %s", actual, normalized)
	}
	return nil
}

func (e *Executor) discardStagedHostBinary() {
	hostPath := strings.TrimSpace(e.config.HostBinaryPath)
	if hostPath == "" {
		return
	}
	_ = os.Remove(hostPath + ".new")
	_ = os.Remove(hostPath + ".new.sha256")
}

func (e *Executor) CommitHostBinary() error {
	hostPath := strings.TrimSpace(e.config.HostBinaryPath)
	if hostPath == "" {
		return nil
	}
	staged := hostPath + ".new"
	if _, err := os.Stat(staged); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if sidecar, err := os.ReadFile(staged + ".sha256"); err == nil {
		expected := strings.TrimSpace(string(sidecar))
		actual, hashErr := control.HashFileSHA256(staged)
		if hashErr != nil {
			return hashErr
		}
		if expected != "" && actual != expected {
			return fmt.Errorf("staged host updater changed before commit")
		}
	}
	oldDigest, _ := hostBinaryDigestIfPresent(hostPath)
	if err := replaceRunningBinary(hostPath, staged); err != nil {
		return err
	}
	if oldDigest != "" {
		_ = os.WriteFile(hostPath+".backup.sha256", []byte(oldDigest+"\n"), 0o600)
	}
	return nil
}

func (e *Executor) restoreHostBinary(expectedDigest string) (bool, error) {
	hostPath := strings.TrimSpace(e.config.HostBinaryPath)
	if hostPath == "" {
		return false, nil
	}
	backup := hostPath + ".backup"
	if _, err := os.Stat(backup); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	expected := ""
	if strings.TrimSpace(expectedDigest) != "" {
		normalized, err := control.ValidateSHA256(expectedDigest)
		if err != nil {
			return false, fmt.Errorf("invalid previous host updater digest: %w", err)
		}
		expected = normalized
	}
	if sidecar, err := os.ReadFile(backup + ".sha256"); err == nil {
		recorded := strings.TrimSpace(string(sidecar))
		actual, hashErr := control.HashFileSHA256(backup)
		if hashErr != nil {
			return false, hashErr
		}
		if recorded != "" && actual != recorded {
			return false, fmt.Errorf("host updater backup digest mismatch")
		}
		if expected != "" && actual != expected {
			return false, fmt.Errorf("host updater backup digest mismatch: got %s, want %s", actual, expected)
		}
	} else if expected != "" {
		actual, hashErr := control.HashFileSHA256(backup)
		if hashErr != nil {
			return false, hashErr
		}
		if actual != expected {
			return false, fmt.Errorf("host updater backup digest mismatch: got %s, want %s", actual, expected)
		}
	}
	failed := hostPath + ".failed"
	_ = os.Remove(failed)
	hadCurrent := false
	if _, err := os.Stat(hostPath); err == nil {
		hadCurrent = true
		if err := renameFile(hostPath, failed); err != nil {
			return false, fmt.Errorf("move current host updater aside: %w", err)
		}
	}
	if err := renameFile(backup, hostPath); err != nil {
		if hadCurrent {
			_ = renameFile(failed, hostPath)
		}
		return false, fmt.Errorf("restore host updater: %w", err)
	}
	_ = os.Remove(failed)
	_ = os.Remove(backup + ".sha256")
	return true, nil
}

var renameFile = os.Rename

func replaceRunningBinary(currentPath, nextPath string) error {
	backupPath := currentPath + ".backup"
	_ = os.Remove(backupPath)
	_ = os.Remove(backupPath + ".sha256")
	hadCurrent := false
	if _, err := os.Stat(currentPath); err == nil {
		hadCurrent = true
		if err := renameFile(currentPath, backupPath); err != nil {
			return fmt.Errorf("backup host updater: %w", err)
		}
	}
	if err := renameFile(nextPath, currentPath); err != nil {
		if hadCurrent {
			if restoreErr := renameFile(backupPath, currentPath); restoreErr != nil && !os.IsNotExist(restoreErr) {
				return fmt.Errorf("replace host updater: %w (restore error: %v)", err, restoreErr)
			}
		}
		return fmt.Errorf("replace host updater: %w", err)
	}
	return nil
}

var osExit = os.Exit

func (e *Executor) RestartHost() {
	if len(e.config.RestartCommand) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = exec.CommandContext(ctx, e.config.RestartCommand[0], e.config.RestartCommand[1:]...).Run()
		return
	}
	if updaterGOOS == "windows" {
		hostPath := strings.TrimSpace(e.config.HostBinaryPath)
		script := `ping 127.0.0.1 -n 3 >nul`
		if hostPath != "" {
			script += fmt.Sprintf(` & if exist "%s.new" move /Y "%s.new" "%s"`, hostPath, hostPath, hostPath)
		}
		script += ` & schtasks /Run /TN "CLI2API Updater"`
		_ = exec.Command("cmd.exe", "/C", script).Start()
		osExit(0)
		return
	}
	osExit(0)
}

func (e *Executor) downloadReleaseFileFromRepo(ctx context.Context, githubRepository, version, name string) ([]byte, error) {
	if e.fetch != nil {
		return e.fetch(ctx, version, name)
	}
	rawURL := e.releaseAssetURL(githubRepository, version, name)
	if e.assetURL == nil {
		if err := validateHostBinaryURL(rawURL); err != nil {
			return nil, err
		}
	}
	attempts := hostBinaryRetryAttempts
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		body, err := e.downloadSmallReleaseFile(ctx, rawURL)
		if err == nil {
			return body, nil
		}
		lastErr = err
		if attempt+1 < attempts {
			if !sleepWithContext(ctx, hostBinaryRetryDelay*time.Duration(attempt+1)) {
				return nil, ctx.Err()
			}
		}
	}
	return nil, lastErr
}

func (e *Executor) downloadSmallReleaseFile(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "cli2api-updater")
	req.Header.Set("Accept", "application/octet-stream")
	if token := strings.TrimSpace(e.config.GitHubToken); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := e.download
	if client == nil {
		client = newDownloadHTTPClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub %s returned %d", filepath.Base(req.URL.Path), resp.StatusCode)
	}
	if e.assetURL == nil {
		if err := validateHostBinaryURL(resp.Request.URL.String()); err != nil {
			return nil, err
		}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if len(body) >= 4<<20 {
		return nil, fmt.Errorf("release metadata asset is too large")
	}
	return body, nil
}

func (e *Executor) releaseAssetURL(repository, version, name string) string {
	if e.assetURL != nil {
		return e.assetURL(repository, version, name)
	}
	return fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", strings.Trim(repository, "/"), version, name)
}

func validateHostBinaryURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid download URL")
	}
	if parsed.Scheme != "https" || parsed.User != nil || parsed.Hostname() == "" {
		return fmt.Errorf("untrusted download URL")
	}
	if port := parsed.Port(); port != "" && port != "443" {
		return fmt.Errorf("untrusted download port %s", port)
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "github.com" || strings.HasSuffix(host, ".github.com") || host == "objects.githubusercontent.com" || strings.HasSuffix(host, ".githubusercontent.com") {
		return nil
	}
	return fmt.Errorf("untrusted download host %s", parsed.Hostname())
}

func parseHostBinaryChecksum(asset string, checksums []byte) (string, error) {
	found := ""
	for _, line := range strings.Split(string(checksums), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[1] != asset {
			continue
		}
		digest, err := control.ValidateSHA256(fields[0])
		if err != nil {
			return "", fmt.Errorf("invalid host updater checksum for %s", asset)
		}
		if found != "" && found != digest {
			return "", fmt.Errorf("conflicting host updater checksums for %s", asset)
		}
		found = digest
	}
	if found == "" {
		return "", fmt.Errorf("host updater checksum missing for %s", asset)
	}
	return found, nil
}

func verifyHostBinaryChecksum(asset string, body, checksums []byte) error {
	expected, err := parseHostBinaryChecksum(asset, checksums)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(body)
	actual := hex.EncodeToString(sum[:])
	if actual != expected {
		return fmt.Errorf("host updater checksum mismatch")
	}
	return nil
}

func hostUpdaterAssetName() string {
	name := fmt.Sprintf("cli2api-updater_%s_%s", updaterGOOS, updaterGOARCH)
	if updaterGOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func existingStagedDigest(staged string) (string, bool) {
	sidecar, err := os.ReadFile(staged + ".sha256")
	if err != nil {
		return "", false
	}
	expected, err := control.ValidateSHA256(string(sidecar))
	if err != nil {
		return "", false
	}
	actual, err := control.HashFileSHA256(staged)
	if err != nil || actual != expected {
		return "", false
	}
	return actual, true
}

func readHostBinaryMeta(path string) (hostBinaryMeta, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return hostBinaryMeta{}, false
	}
	var meta hostBinaryMeta
	if json.Unmarshal(data, &meta) != nil {
		return hostBinaryMeta{}, false
	}
	return meta, true
}

func writeHostBinaryMeta(path string, meta hostBinaryMeta) error {
	data, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return writeEnvFileAtomic(path, 0o600, append(data, '\n'))
}

func hostBinaryDigestIfPresent(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", nil
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return control.HashFileSHA256(path)
}

func sleepWithContext(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
