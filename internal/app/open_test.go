package app

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/config"
	"github.com/caigee-cmd/cli2api/internal/secrets"
)

func writeMasterKey(t *testing.T, dir, name string) (string, string) {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(hex.EncodeToString(key)+"\n"), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return path, hex.EncodeToString(key)
}

func TestOpenFailsClosedWithoutMasterKey(t *testing.T) {
	_, err := Open(config.Config{
		ProxyAPIKey: "console-key",
		DataDir:     t.TempDir(),
		RuntimeDir:  t.TempDir(),
	})
	if err == nil {
		t.Fatal("Open succeeded without a master key")
	}
	if !strings.Contains(err.Error(), "master key") {
		t.Fatalf("Open error = %v, want master key failure", err)
	}
}

func TestOpenFailsClosedWithWrongMasterKey(t *testing.T) {
	dataDir := t.TempDir()
	keyDir := t.TempDir()
	keyPath, _ := writeMasterKey(t, keyDir, "master.key")
	cfg := config.Config{
		ProxyAPIKey:   "console-key",
		DataDir:       dataDir,
		RuntimeDir:    t.TempDir(),
		MasterKeyFile: keyPath,
		MasterKeyID:   "test",
	}
	a, err := Open(cfg)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("close first app: %v", err)
	}

	// Replace the key material under the same id; every envelope must fail to
	// authenticate and startup must refuse to serve.
	other := make([]byte, 32)
	for i := range other {
		other[i] = byte(255 - i)
	}
	if err := os.WriteFile(keyPath, []byte(hex.EncodeToString(other)), 0o600); err != nil {
		t.Fatalf("replace key: %v", err)
	}
	if _, err := Open(cfg); err == nil {
		t.Fatal("Open succeeded with the wrong master key")
	}
}

func TestOpenRejectsMalformedMasterKey(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "bad.key")
	if err := os.WriteFile(keyPath, []byte("not-a-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Open(config.Config{
		ProxyAPIKey:   "console-key",
		DataDir:       t.TempDir(),
		RuntimeDir:    t.TempDir(),
		MasterKeyFile: keyPath,
		MasterKeyID:   "test",
	})
	if err == nil {
		t.Fatal("Open succeeded with a malformed master key")
	}
}

func TestOpenUsesExternalKeyringForAPIKeys(t *testing.T) {
	dataDir := t.TempDir()
	keyPath, _ := writeMasterKey(t, t.TempDir(), "master.key")
	a, err := Open(config.Config{
		ProxyAPIKey:   "console-key",
		DataDir:       dataDir,
		RuntimeDir:    t.TempDir(),
		MasterKeyFile: keyPath,
		MasterKeyID:   "test",
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer a.Close()

	created, err := a.Control.Keys.Create(context.Background(), accounts.CreateAPIKey{Name: "test-key", Enabled: true})
	if err != nil {
		t.Fatalf("create api key: %v", err)
	}
	if created.Secret == "" {
		t.Fatal("created key has no secret")
	}
	store, ok := a.Manager.Store().(interface {
		GetAPIKeySecret(context.Context, string) (string, bool, error)
	})
	if !ok {
		t.Fatalf("manager store does not expose GetAPIKeySecret: %T", a.Manager.Store())
	}
	ciphertext, ok, err := store.GetAPIKeySecret(context.Background(), created.ID)
	if err != nil || !ok {
		t.Fatalf("read api key secret: ok=%v err=%v", ok, err)
	}
	if !secrets.IsSealed([]byte(ciphertext)) {
		t.Fatalf("stored api key is not an external-key envelope: %q", ciphertext)
	}
	revealed, err := a.Control.Keys.Reveal(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("reveal: %v", err)
	}
	if revealed != created.Secret {
		t.Fatal("revealed secret does not match")
	}
}
