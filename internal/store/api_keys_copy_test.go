package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestAPIKeySecretCiphertextSurvivesUpdates(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	secret := "sk_copy_test"
	key, err := store.InsertAPIKey(ctx, accounts.StoredAPIKey{
		Name: "copy", Prefix: accounts.APIKeyPrefix(secret), KeyHash: accounts.HashAPIKey(secret),
		SecretCiphertext: "v1.ciphertext", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !key.Copyable {
		t.Fatalf("key=%+v", key)
	}
	ciphertext, ok, err := store.GetAPIKeySecret(ctx, key.ID)
	if err != nil || !ok || ciphertext != "v1.ciphertext" {
		t.Fatalf("ciphertext=%q ok=%v err=%v", ciphertext, ok, err)
	}

	if _, err := store.SaveAPIKey(ctx, accounts.StoredAPIKey{
		ID: key.ID, Name: "renamed", Prefix: key.Prefix, Providers: []string{"qoder"}, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	ciphertext, ok, err = store.GetAPIKeySecret(ctx, key.ID)
	if err != nil || !ok || ciphertext != "v1.ciphertext" {
		t.Fatalf("after update ciphertext=%q ok=%v err=%v", ciphertext, ok, err)
	}

	legacy, err := store.InsertAPIKey(ctx, accounts.StoredAPIKey{
		Name: "legacy", Prefix: "sk_legacy", KeyHash: accounts.HashAPIKey("sk_legacy"), Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if legacy.Copyable {
		t.Fatalf("legacy=%+v", legacy)
	}
	if _, ok, err := store.GetAPIKeySecret(ctx, legacy.ID); err != nil || ok {
		t.Fatalf("legacy secret ok=%v err=%v", ok, err)
	}

	if err := store.DeleteAPIKey(ctx, key.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.GetAPIKeySecret(ctx, key.ID); !errors.Is(err, accounts.ErrAPIKeyNotFound) {
		t.Fatalf("deleted err=%v", err)
	}
}
