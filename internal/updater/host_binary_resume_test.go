package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	control "github.com/caigee-cmd/cli2api/internal/update"
)

func TestStageHostBinaryResumesPartialDownloadAndPinsDigest(t *testing.T) {
	payload := []byte("new-updater-payload-for-resume-test")
	sum := sha256.Sum256(payload)
	digest := hex.EncodeToString(sum[:])
	asset := hostUpdaterAssetName()
	half := len(payload) / 2
	var requests atomic.Int32
	var sawRange atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/checksums" || strings.HasSuffix(r.URL.Path, "cli2api-updater_checksums.txt"):
			_, _ = fmt.Fprintf(w, "%s  %s\n", digest, asset)
		case strings.HasSuffix(r.URL.Path, asset):
			requests.Add(1)
			rangeHeader := r.Header.Get("Range")
			if rangeHeader == "" {
				hijacker, ok := w.(http.Hijacker)
				if !ok {
					t.Fatal("test server does not support hijacking")
				}
				conn, buffer, err := hijacker.Hijack()
				if err != nil {
					t.Fatal(err)
				}
				_, _ = fmt.Fprintf(buffer, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n", len(payload))
				_, _ = buffer.Write(payload[:half])
				_ = buffer.Flush()
				_ = conn.Close()
				return
			}
			if rangeHeader != fmt.Sprintf("bytes=%d-", half) {
				t.Errorf("Range = %q, want bytes=%d-", rangeHeader, half)
			}
			sawRange.Store(true)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", half, len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[half:])
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	originalAttempts, originalDelay := hostBinaryRetryAttempts, hostBinaryRetryDelay
	hostBinaryRetryAttempts, hostBinaryRetryDelay = 3, time.Millisecond
	t.Cleanup(func() { hostBinaryRetryAttempts, hostBinaryRetryDelay = originalAttempts, originalDelay })

	hostPath := filepath.Join(t.TempDir(), "cli2api-updater")
	executor := NewExecutor(ExecutorConfig{HostBinaryPath: hostPath})
	executor.download = server.Client()
	executor.assetURL = func(_ string, _ string, name string) string {
		if name == "cli2api-updater_checksums.txt" {
			return server.URL + "/checksums"
		}
		return server.URL + "/" + name
	}
	if err := executor.stageHostBinary(context.Background(), "v0.9.0", nil); err != nil {
		t.Fatal(err)
	}
	staged, err := os.ReadFile(hostPath + ".new")
	if err != nil {
		t.Fatal(err)
	}
	if string(staged) != string(payload) {
		t.Fatalf("staged = %q", staged)
	}
	if !sawRange.Load() || requests.Load() < 2 {
		t.Fatalf("download did not resume: requests=%d range=%v", requests.Load(), sawRange.Load())
	}
	if _, err := os.Stat(hostPath + ".new.part"); !os.IsNotExist(err) {
		t.Fatalf("partial file left after publish: %v", err)
	}
	sidecar, err := os.ReadFile(hostPath + ".new.sha256")
	if err != nil || strings.TrimSpace(string(sidecar)) != digest {
		t.Fatalf("sidecar = %q err=%v", sidecar, err)
	}
}

func TestStageHostBinaryRejectsPinnedDigestMismatch(t *testing.T) {
	payload := []byte("server-payload")
	other := sha256.Sum256([]byte("expected-payload"))
	expected := hex.EncodeToString(other[:])
	asset := hostUpdaterAssetName()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/checksums" || strings.HasSuffix(r.URL.Path, "cli2api-updater_checksums.txt") {
			_, _ = fmt.Fprintf(w, "%s  %s\n", expected, asset)
			return
		}
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	originalAttempts := hostBinaryRetryAttempts
	hostBinaryRetryAttempts = 1
	t.Cleanup(func() { hostBinaryRetryAttempts = originalAttempts })

	hostPath := filepath.Join(t.TempDir(), "cli2api-updater")
	executor := NewExecutor(ExecutorConfig{HostBinaryPath: hostPath})
	executor.download = server.Client()
	executor.assetURL = func(_ string, _ string, name string) string {
		if name == "cli2api-updater_checksums.txt" {
			return server.URL + "/checksums"
		}
		return server.URL + "/" + name
	}
	ctx := withExpectedHostBinaryDigest(context.Background(), expected)
	if err := executor.stageHostBinary(ctx, "v0.9.0", nil); err == nil {
		t.Fatal("digest mismatch was accepted")
	}
	if _, err := os.Stat(hostPath + ".new"); !os.IsNotExist(err) {
		t.Fatalf("mismatched staged binary exists: %v", err)
	}
}

func TestCommitAndRestoreHostBinaryRoundTrip(t *testing.T) {
	directory := t.TempDir()
	hostPath := filepath.Join(directory, "cli2api-updater")
	if err := os.WriteFile(hostPath, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldDigest, err := control.HashFileSHA256(hostPath)
	if err != nil {
		t.Fatal(err)
	}
	newBytes := []byte("new-binary")
	newSum := sha256.Sum256(newBytes)
	newDigest := hex.EncodeToString(newSum[:])
	if err := os.WriteFile(hostPath+".new", newBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostPath+".new.sha256", []byte(newDigest+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	executor := NewExecutor(ExecutorConfig{HostBinaryPath: hostPath})
	if err := executor.CommitHostBinary(); err != nil {
		t.Fatal(err)
	}
	restored, err := executor.restoreHostBinary(oldDigest)
	if err != nil || !restored {
		t.Fatalf("restore = %v err=%v", restored, err)
	}
	current, err := os.ReadFile(hostPath)
	if err != nil || string(current) != "old-binary" {
		t.Fatalf("restored binary = %q err=%v", current, err)
	}
}

func TestParseHostBinaryChecksumRejectsConflictsAndMissingDigest(t *testing.T) {
	asset := "cli2api-updater_linux_amd64"
	first := strings.Repeat("a", 64)
	second := strings.Repeat("b", 64)
	if _, err := parseHostBinaryChecksum(asset, []byte(first+"  "+asset+"\n"+second+"  "+asset+"\n")); err == nil {
		t.Fatal("conflicting checksum entries accepted")
	}
	if _, err := parseHostBinaryChecksum(asset, []byte("deadbeef  "+asset+"\n")); err == nil {
		t.Fatal("short checksum accepted")
	}
}
