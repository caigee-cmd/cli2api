package app

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestPublishConsoleKeyWritesAndRefreshes(t *testing.T) {
	dir := t.TempDir()
	publishConsoleKey(dir, "first-key", true)

	path := filepath.Join(dir, consoleKeyFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read published key: %v", err)
	}
	if string(data) != "first-key\n" {
		t.Fatalf("content = %q", data)
	}

	// Windows ignores POSIX modes on create and on chmod, so the permission
	// contract can only be asserted where it exists (the container is Linux).
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Fatalf("mode = %v, want 0600", mode)
		}
	}

	// A rotation must remove the sidecar and never leave the old key behind.
	publishConsoleKey(dir, "second-key", false)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("rotation left console key file behind: err=%v", err)
	}
}

func TestPublishConsoleKeyIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	publishConsoleKey(dir, "same-key", true)
	path := filepath.Join(dir, consoleKeyFileName)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	publishConsoleKey(dir, "same-key", false)
	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("subsequent boot must not rewrite or delete the bootstrap key: %v", err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("an unchanged key should not rewrite the file")
	}
}

func TestPublishConsoleKeyRetiresAfterBootstrapWindow(t *testing.T) {
	dir := t.TempDir()
	publishConsoleKey(dir, "same-key", true)
	path := filepath.Join(dir, consoleKeyFileName)
	now := time.Now()
	consoleNow = func() time.Time { return now.Add(consoleBootstrapWindow + time.Second) }
	t.Cleanup(func() { consoleNow = time.Now })

	publishConsoleKey(dir, "same-key", false)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("bootstrap key not retired after window: err=%v", err)
	}
}

func TestPublishConsoleKeySkipsWithoutInput(t *testing.T) {
	dir := t.TempDir()
	publishConsoleKey(dir, "", true)
	publishConsoleKey("", "key", true)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("wrote %d entries without a key or data dir", len(entries))
	}
}

func TestPublishConsoleKeyRejectsFutureMTimeExtension(t *testing.T) {
	dir := t.TempDir()
	publishConsoleKey(dir, "same-key", true)
	path := filepath.Join(dir, consoleKeyFileName)
	now := time.Now()
	consoleNow = func() time.Time { return now }
	t.Cleanup(func() { consoleNow = time.Now })
	// Simulate an operator tool or attacker touching the file an hour into
	// the future so it would otherwise survive past the bootstrap window.
	future := now.Add(2 * time.Hour)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
	publishConsoleKey(dir, "same-key", false)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("sidecar with future mtime was retained: err=%v", err)
	}
}
