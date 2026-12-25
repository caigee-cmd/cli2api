package secrets

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testKey(fill byte) []byte {
	key := make([]byte, 32)
	for i := range key {
		key[i] = fill
	}
	return key
}

func TestLoadRequiresActiveFileAndID(t *testing.T) {
	if _, err := Load("", "active", ""); !errors.Is(err, ErrKeyringUnavailable) {
		t.Fatalf("missing path error = %v", err)
	}
	path := filepath.Join(t.TempDir(), "master.key")
	if err := os.WriteFile(path, testKey(1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, "", ""); !errors.Is(err, ErrKeyringUnavailable) {
		t.Fatalf("missing id error = %v", err)
	}
}

func TestDecodeKeyFormats(t *testing.T) {
	key := testKey(7)
	cases := [][]byte{
		key,
		[]byte(hex.EncodeToString(key)),
		[]byte(base64.StdEncoding.EncodeToString(key)),
		[]byte(base64.RawURLEncoding.EncodeToString(key)),
		[]byte(" \n" + hex.EncodeToString(key) + "\n"),
	}
	for i, raw := range cases {
		got, err := DecodeKey(raw)
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if !bytes.Equal(got, key) {
			t.Fatalf("case %d decoded %x", i, got)
		}
	}
	if _, err := DecodeKey([]byte("short")); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("short key error = %v", err)
	}
	if _, err := DecodeKey(make([]byte, 33)); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("long key error = %v", err)
	}
}

func TestSealOpenAndPurposeBinding(t *testing.T) {
	ring, err := New("active-1", testKey(1), nil)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := ring.Seal("api-key", []byte("secret-value"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(payload, "v2.active-1.") || strings.Contains(payload, "secret-value") {
		t.Fatalf("payload = %q", payload)
	}
	plain, err := ring.Open("api-key", payload)
	if err != nil || string(plain) != "secret-value" {
		t.Fatalf("open = %q, %v", plain, err)
	}
	if _, err := ring.Open("other-purpose", payload); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("purpose mismatch error = %v", err)
	}
	other, _ := New("active-2", testKey(2), nil)
	if _, err := other.Open("api-key", payload); !errors.Is(err, ErrUnknownKeyID) {
		t.Fatalf("unknown key error = %v", err)
	}
}

func TestRotationKeyDecryptsButDoesNotSeal(t *testing.T) {
	old, _ := New("old", testKey(2), nil)
	payload, err := old.Seal("credential", []byte("blob"))
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := New("new", testKey(3), map[string][]byte{"old": testKey(2)})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := rotated.Open("credential", payload)
	if err != nil || string(plain) != "blob" {
		t.Fatalf("rotation open = %q, %v", plain, err)
	}
	fresh, err := rotated.Seal("credential", []byte("replacement"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(fresh, "v2.new.") {
		t.Fatalf("fresh payload = %q", fresh)
	}
}

func TestEnvelopeBindsKeyIDAndSupportsDottedKeyIDs(t *testing.T) {
	// Key ids may contain dots; Open must split on the final delimiter rather
	// than misreading the id as "tenant".
	ring, err := New("tenant.2026-12", testKey(5), nil)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := ring.Seal("credential", []byte("dotted-key"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(payload, "v2.tenant.2026-12.") {
		t.Fatalf("payload = %q", payload)
	}
	plain, err := ring.Open("credential", payload)
	if err != nil || string(plain) != "dotted-key" {
		t.Fatalf("open dotted key id = %q err=%v", plain, err)
	}

	// Two key ids sharing the same raw key bytes must still be distinct AAD
	// identities. Re-labelling the envelope prefix cannot authenticate.
	sameKey := testKey(6)
	shared, err := New("active-a", sameKey, map[string][]byte{"active-b": sameKey})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := shared.Seal("purpose", []byte("bound"))
	if err != nil {
		t.Fatal(err)
	}
	relabelled := strings.Replace(sealed, "v2.active-a.", "v2.active-b.", 1)
	if relabelled == sealed {
		t.Fatal("test did not re-label the envelope key id")
	}
	if _, err := shared.Open("purpose", relabelled); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("relabelled key id error = %v, want ErrDecrypt", err)
	}
}

func TestTamperingAndRandomNonce(t *testing.T) {
	ring, _ := New("active", testKey(4), nil)
	first, err := ring.Seal("purpose", []byte("same"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := ring.Seal("purpose", []byte("same"))
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("nonce did not change ciphertext")
	}
	prefix := "v2.active."
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(first, prefix))
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 1
	tampered := prefix + base64.RawURLEncoding.EncodeToString(raw)
	if _, err := ring.Open("purpose", tampered); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("tamper error = %v", err)
	}
	if _, err := ring.Open("purpose", "v1.abc"); err == nil {
		t.Fatal("v1 must not open as v2")
	}
}

func TestParseRotationEntryAndDuplicateIDs(t *testing.T) {
	dir := t.TempDir()
	activePath := filepath.Join(dir, "active.key")
	oldPath := filepath.Join(dir, "old.key")
	if err := os.WriteFile(activePath, testKey(1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPath, testKey(2), 0o600); err != nil {
		t.Fatal(err)
	}
	ring, err := Load(activePath, "active", "old-1="+oldPath)
	if err != nil {
		t.Fatal(err)
	}
	ids := ring.KeyIDs()
	if len(ids) != 2 || ids[0] != "active" || ids[1] != "old-1" {
		t.Fatalf("ids = %v", ids)
	}
	if _, err := Load(activePath, "active", "active="+oldPath); err == nil {
		t.Fatal("duplicate active id must fail")
	}
}

func TestReadKeyFileRejectsWritableModeOnUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits are not meaningful on Windows")
	}
	path := filepath.Join(t.TempDir(), "master.key")
	if err := os.WriteFile(path, testKey(1), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadKeyFile(path); err == nil {
		t.Fatal("writable master key must be rejected")
	}
}

func TestLegacyV1DecryptHelperStillRecognizesV1(t *testing.T) {
	if IsSealed([]byte("v1.abc")) {
		t.Fatal("v1 classified as v2")
	}
	if !IsLegacyV1([]byte("v1.abc")) {
		t.Fatal("v1 not recognized")
	}
	if _, err := DecryptLegacyAPIKeySecret("v1.abc", "master"); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("malformed v1 error = %v", err)
	}
}
