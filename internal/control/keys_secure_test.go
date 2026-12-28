package control

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

type recordingAPIKeyCodec struct {
	sealed  []string
	opened  []string
	sealErr error
	openErr error
}

func (c *recordingAPIKeyCodec) SealAPIKey(plaintext string) (string, error) {
	if c.sealErr != nil {
		return "", c.sealErr
	}
	c.sealed = append(c.sealed, plaintext)
	return "codec." + base64.RawURLEncoding.EncodeToString([]byte(plaintext)), nil
}

func (c *recordingAPIKeyCodec) OpenAPIKey(ciphertext string) (string, error) {
	if c.openErr != nil {
		return "", c.openErr
	}
	c.opened = append(c.opened, ciphertext)
	if !strings.HasPrefix(ciphertext, "codec.") {
		return "", errors.New("invalid codec ciphertext")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(ciphertext, "codec."))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func callsContain(names []string, want string) bool {
	for _, name := range names {
		if name == want {
			return true
		}
	}
	return false
}

func TestKeysWithCodecCreateAndRevealNeverTouchLegacyMasterKey(t *testing.T) {
	log := &callLog{}
	store := newFakeStore(log)
	const legacyMaster = "legacy-master-must-not-be-used"
	store.secrets[apiKeyEncryptionSecret] = legacyMaster
	codec := &recordingAPIKeyCodec{}
	keys := NewKeysWithCodec(store, codec)

	created, err := keys.Create(context.Background(), accounts.CreateAPIKey{
		Name:      "CI",
		Providers: []string{"qoder"},
		Enabled:   true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Secret == "" || !created.SecretOnce || !created.Copyable {
		t.Fatalf("created=%+v", created)
	}
	if len(codec.sealed) != 1 || codec.sealed[0] != created.Secret {
		t.Fatalf("codec sealed=%v secret=%q", codec.sealed, created.Secret)
	}
	storedCiphertext := store.keySecrets[created.ID]
	if storedCiphertext == "" || storedCiphertext == created.Secret || !strings.HasPrefix(storedCiphertext, "codec.") {
		t.Fatalf("stored ciphertext=%q secret=%q", storedCiphertext, created.Secret)
	}
	if !equalCalls(log.names, []string{"store.InsertAPIKey"}) {
		t.Fatalf("Create calls=%v", log.names)
	}
	if callsContain(log.names, "store.GetSecret") || callsContain(log.names, "store.SetSecret") {
		t.Fatalf("secure Create touched app_secrets: %v", log.names)
	}
	if store.secrets[apiKeyEncryptionSecret] != legacyMaster {
		t.Fatalf("legacy master changed: %q", store.secrets[apiKeyEncryptionSecret])
	}

	log.names = nil
	revealed, err := keys.Reveal(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("Reveal: %v", err)
	}
	if revealed != created.Secret {
		t.Fatalf("revealed=%q want=%q", revealed, created.Secret)
	}
	if len(codec.opened) != 1 || codec.opened[0] != storedCiphertext {
		t.Fatalf("codec opened=%v ciphertext=%q", codec.opened, storedCiphertext)
	}
	if !equalCalls(log.names, []string{"store.GetAPIKeySecret"}) {
		t.Fatalf("Reveal calls=%v", log.names)
	}
	if callsContain(log.names, "store.GetSecret") || callsContain(log.names, "store.SetSecret") {
		t.Fatalf("secure Reveal touched app_secrets: %v", log.names)
	}
	if store.secrets[apiKeyEncryptionSecret] != legacyMaster {
		t.Fatalf("legacy master changed after Reveal: %q", store.secrets[apiKeyEncryptionSecret])
	}
}

func TestKeysWithCodecNilCodecFailsClosed(t *testing.T) {
	log := &callLog{}
	store := newFakeStore(log)
	store.secrets[apiKeyEncryptionSecret] = "legacy-master"
	store.keys["existing"] = accounts.APIKey{ID: "existing"}
	store.keySecrets["existing"] = "v1.legacy-ciphertext"
	keys := NewKeysWithCodec(store, nil)

	if _, err := keys.Create(context.Background(), accounts.CreateAPIKey{Name: "CI", Enabled: true}); !errors.Is(err, ErrAPIKeyCodecUnavailable) {
		t.Fatalf("Create error=%v want=%v", err, ErrAPIKeyCodecUnavailable)
	}
	if len(store.keys) != 1 {
		t.Fatalf("Create mutated keys: %+v", store.keys)
	}
	if len(log.names) != 0 {
		t.Fatalf("Create with nil codec called store: %v", log.names)
	}

	if _, err := keys.Reveal(context.Background(), "existing"); !errors.Is(err, ErrAPIKeyCodecUnavailable) {
		t.Fatalf("Reveal error=%v want=%v", err, ErrAPIKeyCodecUnavailable)
	}
	if len(log.names) != 0 {
		t.Fatalf("Reveal with nil codec called store: %v", log.names)
	}
}

func TestKeysWithCodecFailuresFailClosedWithoutLegacyFallback(t *testing.T) {
	log := &callLog{}
	store := newFakeStore(log)
	store.secrets[apiKeyEncryptionSecret] = "legacy-master"
	sealErr := errors.New("codec seal failed")
	codec := &recordingAPIKeyCodec{sealErr: sealErr}
	keys := NewKeysWithCodec(store, codec)

	if _, err := keys.Create(context.Background(), accounts.CreateAPIKey{Name: "CI", Enabled: true}); !errors.Is(err, sealErr) {
		t.Fatalf("Create error=%v want=%v", err, sealErr)
	}
	if len(store.keys) != 0 {
		t.Fatalf("failed seal inserted key: %+v", store.keys)
	}
	if len(log.names) != 0 {
		t.Fatalf("failed seal called store: %v", log.names)
	}
	if store.secrets[apiKeyEncryptionSecret] != "legacy-master" {
		t.Fatalf("failed seal changed legacy master: %q", store.secrets[apiKeyEncryptionSecret])
	}

	codec.sealErr = nil
	created, err := keys.Create(context.Background(), accounts.CreateAPIKey{Name: "CI", Enabled: true})
	if err != nil {
		t.Fatalf("Create after seal recovery: %v", err)
	}
	openErr := errors.New("codec open failed")
	codec.openErr = openErr
	log.names = nil
	if _, err := keys.Reveal(context.Background(), created.ID); !errors.Is(err, openErr) {
		t.Fatalf("Reveal error=%v want=%v", err, openErr)
	}
	if !equalCalls(log.names, []string{"store.GetAPIKeySecret"}) {
		t.Fatalf("failed Reveal calls=%v", log.names)
	}
	if store.secrets[apiKeyEncryptionSecret] != "legacy-master" {
		t.Fatalf("failed Reveal changed legacy master: %q", store.secrets[apiKeyEncryptionSecret])
	}
}

func TestLegacyNewKeysStillUsesDatabaseMasterKey(t *testing.T) {
	log := &callLog{}
	store := newFakeStore(log)
	keys := NewKeys(store)
	if keys == nil {
		t.Fatal("NewKeys returned nil")
	}

	created, err := keys.Create(context.Background(), accounts.CreateAPIKey{Name: "CI", Enabled: true})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !equalCalls(log.names, []string{"store.GetSecret", "store.SetSecret", "store.InsertAPIKey"}) {
		t.Fatalf("legacy Create calls=%v", log.names)
	}
	if !strings.HasPrefix(store.keySecrets[created.ID], "v1.") {
		t.Fatalf("legacy ciphertext=%q", store.keySecrets[created.ID])
	}
	if store.secrets[apiKeyEncryptionSecret] == "" {
		t.Fatal("legacy master key was not persisted")
	}

	log.names = nil
	revealed, err := keys.Reveal(context.Background(), created.ID)
	if err != nil {
		t.Fatalf("Reveal: %v", err)
	}
	if revealed != created.Secret {
		t.Fatalf("revealed=%q want=%q", revealed, created.Secret)
	}
	if !equalCalls(log.names, []string{"store.GetAPIKeySecret"}) {
		t.Fatalf("legacy Reveal calls=%v", log.names)
	}
}

func TestNewWithKeysInjectsSecureManagerAndNewKeepsLegacyBehavior(t *testing.T) {
	log := &callLog{}
	store := newFakeStore(log)
	runtime := &fakeRuntime{log: log, store: store}
	codec := &recordingAPIKeyCodec{}
	injected := NewKeysWithCodec(store, codec)
	services := NewWithKeys(runtime, injected)
	if services == nil || services.Keys != injected {
		t.Fatalf("services=%+v want injected keys", services)
	}
	if _, err := services.Keys.Create(context.Background(), accounts.CreateAPIKey{Name: "CI", Enabled: true}); err != nil {
		t.Fatalf("secure Create: %v", err)
	}
	if !equalCalls(log.names, []string{"store.InsertAPIKey"}) {
		t.Fatalf("injected Create calls=%v", log.names)
	}

	legacyLog := &callLog{}
	legacyStore := newFakeStore(legacyLog)
	legacyRuntime := &fakeRuntime{log: legacyLog, store: legacyStore}
	legacyServices := New(legacyRuntime)
	if legacyServices == nil || legacyServices.Keys == nil {
		t.Fatal("New did not build legacy Keys")
	}
	if _, err := legacyServices.Keys.Create(context.Background(), accounts.CreateAPIKey{Name: "CI", Enabled: true}); err != nil {
		t.Fatalf("legacy Create: %v", err)
	}
	if !equalCalls(legacyLog.names, []string{"store.GetSecret", "store.SetSecret", "store.InsertAPIKey"}) {
		t.Fatalf("New legacy Create calls=%v", legacyLog.names)
	}
}
