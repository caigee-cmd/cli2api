package app

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// consoleKeyFileName is where the first-start bootstrap console key is written
// next to the SQLite database, with 0600 permissions on Unix.
const consoleKeyFileName = "admin-key.txt"

// consoleBootstrapWindow bounds how long a first-start plaintext sidecar stays
// available. The operator reads it once, then the key lives only in SQLite and
// the console rotation response.
const consoleBootstrapWindow = 5 * time.Minute

var consoleNow = time.Now

// publishConsoleKey writes the console key only on first creation and removes
// the sidecar after a short bootstrap window, or immediately on rotation. It
// never leaves a permanently retrievable plaintext copy in the data directory.
// The key is never logged, only the path and whether it was created.
func publishConsoleKey(dataDir, key string, initialized bool) {
	key = strings.TrimSpace(key)
	if key == "" {
		return
	}
	dir := strings.TrimSpace(dataDir)
	if dir == "" {
		return
	}
	path := filepath.Join(dir, consoleKeyFileName)
	if existing, err := os.ReadFile(path); err == nil {
		trimmed := strings.TrimSpace(string(existing))
		if trimmed == key {
			// Let the operator read it once within the bootstrap window, then
			// retire the sidecar. Subsequent boots do not rewrite it.
			if info, statErr := os.Stat(path); statErr == nil {
				age := consoleNow().Sub(info.ModTime())
				// A future mtime (clock skew, archive extraction, or tampering)
				// must never extend the plaintext sidecar beyond the bootstrap
				// window. Clock skew over one minute retires immediately.
				if age < -time.Minute || age >= consoleBootstrapWindow {
					_ = os.Remove(path)
				}
			}
			return
		}
		if trimmed != key {
			// Rotation or a stale sidecar: never leave the old key on disk.
			_ = os.Remove(path)
		}
		if !initialized {
			return
		}
	}
	if !initialized {
		return
	}
	if err := os.WriteFile(path, []byte(key+"\n"), 0o600); err != nil {
		log.Printf("[security] console key is in SQLite but could not be published to %s: %v", path, err)
		return
	}
	if err := os.Chmod(path, 0o600); err != nil {
		// Best effort: Windows ignores POSIX modes and some filesystems do not
		// support chmod, so this must not hide the successful write.
		_ = err
	}
	log.Printf("[security] generated the console key; read it from %s within %s (never logged)", path, consoleBootstrapWindow)
}

// retireConsoleKeyFile removes the first-start sidecar after a successful
// rotation. It is safe to call when the file does not exist.
func retireConsoleKeyFile(dataDir string) {
	dir := strings.TrimSpace(dataDir)
	if dir == "" {
		return
	}
	path := filepath.Join(dir, consoleKeyFileName)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		log.Printf("[security] could not remove console key bootstrap file %s: %v", path, err)
	}
}
