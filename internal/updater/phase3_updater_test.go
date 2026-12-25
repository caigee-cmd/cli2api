package updater

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestDownloadRedirectPolicyRestrictsHostsAndStripsAuth(t *testing.T) {
	client := newDownloadHTTPClient()
	if client.CheckRedirect == nil {
		t.Fatal("download client has no redirect policy")
	}
	evil, _ := http.NewRequest(http.MethodGet, "https://evil.example/asset", nil)
	if err := client.CheckRedirect(evil, []*http.Request{nil}); err == nil {
		t.Fatal("redirect to untrusted host was accepted")
	}
	github, _ := http.NewRequest(http.MethodGet, "https://objects.githubusercontent.com/asset", nil)
	github.Header.Set("Authorization", "Bearer secret")
	if err := client.CheckRedirect(github, []*http.Request{nil}); err != nil {
		t.Fatalf("trusted redirect rejected: %v", err)
	}
	if github.Header.Get("Authorization") != "" {
		t.Fatal("Authorization was kept on a non-api GitHub redirect")
	}
	api, _ := http.NewRequest(http.MethodGet, "https://api.github.com/repos/x", nil)
	api.Header.Set("Authorization", "Bearer secret")
	if err := client.CheckRedirect(api, []*http.Request{nil}); err != nil {
		t.Fatalf("api redirect rejected: %v", err)
	}
	if api.Header.Get("Authorization") != "Bearer secret" {
		t.Fatal("Authorization was stripped from api.github.com")
	}
}

func TestValidateHostBinaryURLRejectsUnsafeForms(t *testing.T) {
	for _, allowed := range []string{
		"https://github.com/caigee-cmd/cli2api/releases/download/v0.2.2/file",
		"https://objects.githubusercontent.com/github-production-release-asset/file",
	} {
		if err := validateHostBinaryURL(allowed); err != nil {
			t.Fatalf("allowed URL %q rejected: %v", allowed, err)
		}
	}
	for _, rejected := range []string{
		"http://github.com/file",
		"https://user:pass@github.com/file",
		"https://github.com:8443/file",
		"https://evil.example/file",
		"https://github.com.evil.example/file",
	} {
		if err := validateHostBinaryURL(rejected); err == nil {
			t.Fatalf("unsafe URL %q accepted", rejected)
		}
	}
}

func TestReplaceRunningBinaryRestoresCurrentOnFailure(t *testing.T) {
	dir := t.TempDir()
	current := filepath.Join(dir, "updater")
	next := current + ".new"
	if err := os.WriteFile(current, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(next, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	original := renameFile
	t.Cleanup(func() { renameFile = original })
	calls := 0
	renameFile = func(from, to string) error {
		calls++
		if calls == 2 {
			return errors.New("simulated replace failure")
		}
		return os.Rename(from, to)
	}
	if err := replaceRunningBinary(current, next); err == nil {
		t.Fatal("failed replacement unexpectedly succeeded")
	}
	data, err := os.ReadFile(current)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "old" {
		t.Fatalf("current binary = %q, want restored old binary", data)
	}
	if _, err := os.Stat(next); err != nil {
		t.Fatalf("staged binary disappeared: %v", err)
	}
}

func TestServicePreparedApplySerializesRequests(t *testing.T) {
	service := NewService(Config{}, blockingApplier{})
	service.status.Available = true
	service.status.StagedUpdate = true
	service.status.State = "ready_to_apply"
	service.status.JobID = "prepared-1"
	service.status.CurrentVersion = "v0.2.1"
	service.status.TargetVersion = "v0.2.2"
	body := []byte(`{"current_version":"v0.2.1","target_version":"v0.2.2","backup_path":"/data/backups/qoder-20260824T010203.000000000Z.db"}`)
	first := httptest.NewRecorder()
	service.Handler().ServeHTTP(first, httptest.NewRequest(http.MethodPost, "/v1/apply", bytes.NewReader(body)))
	if first.Code != http.StatusAccepted {
		t.Fatalf("first apply status = %d body=%s", first.Code, first.Body.String())
	}
	second := httptest.NewRecorder()
	service.Handler().ServeHTTP(second, httptest.NewRequest(http.MethodPost, "/v1/apply", bytes.NewReader(body)))
	if second.Code != http.StatusConflict {
		t.Fatalf("second apply status = %d body=%s", second.Code, second.Body.String())
	}
	// Cancel the queued job context so its background goroutine exits promptly.
	service.mu.Lock()
	if service.cancel != nil {
		service.cancel()
	}
	service.mu.Unlock()
}

func TestServiceCancelDoesNotCancelPreparedBeforeApply(t *testing.T) {
	service := NewService(Config{}, blockingApplier{})
	service.status.Available = true
	service.status.StagedUpdate = true
	service.status.State = "ready_to_apply"
	service.status.JobID = "job-1"
	service.status.CurrentVersion = "v0.2.1"
	service.status.TargetVersion = "v0.2.2"
	cancel := httptest.NewRecorder()
	service.Handler().ServeHTTP(cancel, httptest.NewRequest(http.MethodPost, "/v1/cancel", bytes.NewReader([]byte(`{}`))))
	if cancel.Code != http.StatusOK {
		t.Fatalf("cancel status = %d body=%s", cancel.Code, cancel.Body.String())
	}
}

func TestValidateApplyRequestRejectsUnknownBackupName(t *testing.T) {
	request := ApplyRequest{CurrentVersion: "v0.2.1", TargetVersion: "v0.2.2", BackupPath: "/data/backups/qoder-important.db"}
	if err := validateApplyRequest(request); err == nil {
		t.Fatal("unrelated backup filename accepted")
	}
}

func TestValidateApplyRequestRequiresExplicitDowngradeOptIn(t *testing.T) {
	request := ApplyRequest{
		CurrentVersion: "v0.2.2",
		TargetVersion:  "v0.2.1",
		BackupPath:     "/data/backups/qoder-20260824T010203.000000000Z.db",
	}
	if err := validateApplyRequest(request); err == nil {
		t.Fatal("implicit downgrade accepted")
	}
	request.AllowDowngrade = true
	if err := validateApplyRequest(request); err != nil {
		t.Fatalf("explicit rollback rejected: %v", err)
	}
}

func TestStageHostBinaryRejectsMismatchedChecksum(t *testing.T) {
	dir := t.TempDir()
	hostPath := filepath.Join(dir, "cli2api-updater")
	executor := NewExecutor(ExecutorConfig{HostBinaryPath: hostPath})
	asset := hostUpdaterAssetName()
	executor.fetch = func(_ context.Context, _ string, name string) ([]byte, error) {
		if name == asset {
			return []byte("payload"), nil
		}
		return []byte("0000000000000000000000000000000000000000000000000000000000000000  " + asset + "\n"), nil
	}
	if err := executor.stageHostBinary(context.Background(), "v0.2.3", nil); err == nil {
		t.Fatal("mismatched checksum unexpectedly accepted")
	}
	if _, err := os.Stat(hostPath + ".new"); !os.IsNotExist(err) {
		t.Fatalf("staged binary written despite checksum failure: %v", err)
	}
}
