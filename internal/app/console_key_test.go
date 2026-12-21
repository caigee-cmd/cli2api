package app

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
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

	// A rotation must refresh the file instead of leaving the old key behind.
	publishConsoleKey(dir, "second-key", false)
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "second-key\n" {
		t.Fatalf("after rotation = %q", data)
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
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("an unchanged key should not rewrite the file")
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
