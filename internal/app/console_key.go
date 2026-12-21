package app

import (
	"log"
	"os"
	"path/filepath"
	"strings"
)

// consoleKeyFileName is where the live console key is published next to the
// SQLite database.
const consoleKeyFileName = "admin-key.txt"

// publishConsoleKey writes the current console key to <dataDir>/admin-key.txt so
// an operator can retrieve it without the secret appearing in the log. It never
// logs the key itself, only the path and whether the file changed.
//
// The file is created 0600 in the data directory, which already holds the same
// value inside SQLite, so it does not widen the trust boundary. It is rewritten
// when the stored key differs, so a key rotated from the console stays
// retrievable after the next start.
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
	if existing, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(existing)) == key {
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
	if initialized {
		log.Printf("[security] generated the console key; read it from %s (never logged)", path)
		return
	}
	log.Printf("[security] published the current console key to %s (never logged)", path)
}
