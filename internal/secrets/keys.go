// Package secrets owns the process master-key ring used to encrypt
// credential material at rest. The key material is loaded from an operator
// supplied file (or Docker secret mount); it is never generated or persisted
// in SQLite.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sort"
	"strings"
)

const (
	// EnvMasterKeyFile names the active 32-byte master key file.
	EnvMasterKeyFile = "CLI2API_MASTER_KEY_FILE"
	// EnvMasterKeyID names the active key identifier written into ciphertext.
	EnvMasterKeyID = "CLI2API_MASTER_KEY_ID"
	// EnvMasterKeyRotationFiles accepts a comma or path-list separated set of
	// additional key files used only for decryption.
	EnvMasterKeyRotationFiles = "CLI2API_MASTER_KEY_ROTATION_FILES"

	// VersionPrefix identifies the current envelope format:
	// v2.<key_id>.<base64url(nonce||ciphertext||tag)>.
	VersionPrefix = "v2."
	// LegacyVersionPrefix is the old api-key-only envelope produced by
	// accounts.EncryptAPIKeySecret. It can be opened during migration but is
	// never written.
	LegacyVersionPrefix = "v1."
)

var (
	// ErrKeyringUnavailable means the operator did not configure a usable
	// master key. Startup must fail closed rather than fall back to plaintext.
	ErrKeyringUnavailable = errors.New("secret keyring unavailable")
	// ErrUnknownKeyID means a ciphertext references a key that is not loaded.
	ErrUnknownKeyID = errors.New("secret key id is not loaded")
	// ErrDecrypt means authentication failed or the payload is corrupt.
	ErrDecrypt = errors.New("secret decryption failed")
	// ErrInvalidKey means a key is not exactly 32 bytes.
	ErrInvalidKey = errors.New("secret key must be exactly 32 bytes")
)

// Keyring is an immutable set of AES-256-GCM keys plus the active key id.
// It is safe for concurrent use.
type Keyring struct {
	activeID string
	keys     map[string][]byte
}

// LoadFromEnvironment reads CLI2API_MASTER_KEY_FILE, CLI2API_MASTER_KEY_ID,
// and CLI2API_MASTER_KEY_ROTATION_FILES from the process environment.
func LoadFromEnvironment() (*Keyring, error) {
	return Load(
		os.Getenv(EnvMasterKeyFile),
		os.Getenv(EnvMasterKeyID),
		os.Getenv(EnvMasterKeyRotationFiles),
	)
}

// Load reads the active key file and optional rotation files. A rotation entry
// is "<id>=<path>" or just "<path>" (the id is then derived from the filename).
func Load(activePath, activeID, rotationList string) (*Keyring, error) {
	activePath = strings.TrimSpace(activePath)
	if activePath == "" {
		return nil, fmt.Errorf("%w: %s is required", ErrKeyringUnavailable, EnvMasterKeyFile)
	}
	activeID = strings.TrimSpace(activeID)
	if activeID == "" {
		return nil, fmt.Errorf("%w: %s is required", ErrKeyringUnavailable, EnvMasterKeyID)
	}
	if err := ValidateKeyID(activeID); err != nil {
		return nil, err
	}
	active, err := ReadKeyFile(activePath)
	if err != nil {
		return nil, fmt.Errorf("read active master key: %w", err)
	}
	keys := map[string][]byte{activeID: active}
	rotationPaths := splitPathList(rotationList)
	for _, entry := range rotationPaths {
		id, path := parseRotationEntry(entry)
		if id == "" {
			id = keyIDFromPath(path)
		}
		if err := ValidateKeyID(id); err != nil {
			return nil, fmt.Errorf("rotation key %q: %w", entry, err)
		}
		if _, exists := keys[id]; exists {
			return nil, fmt.Errorf("duplicate master key id %q", id)
		}
		key, err := ReadKeyFile(path)
		if err != nil {
			return nil, fmt.Errorf("read rotation master key %q: %w", id, err)
		}
		keys[id] = key
	}
	return &Keyring{activeID: activeID, keys: keys}, nil
}

// New builds a keyring from already decoded key bytes. It is primarily used by
// tests and embedders; production startup uses Load.
func New(activeID string, active []byte, rotations map[string][]byte) (*Keyring, error) {
	activeID = strings.TrimSpace(activeID)
	if activeID == "" {
		return nil, fmt.Errorf("%w: active key id required", ErrKeyringUnavailable)
	}
	if err := ValidateKeyID(activeID); err != nil {
		return nil, err
	}
	if len(active) != 32 {
		return nil, ErrInvalidKey
	}
	keys := map[string][]byte{activeID: clone(active)}
	for id, key := range rotations {
		if strings.TrimSpace(id) == "" {
			return nil, fmt.Errorf("rotation key id required")
		}
		if err := ValidateKeyID(id); err != nil {
			return nil, err
		}
		if _, exists := keys[id]; exists {
			return nil, fmt.Errorf("duplicate master key id %q", id)
		}
		if len(key) != 32 {
			return nil, fmt.Errorf("rotation key %q: %w", id, ErrInvalidKey)
		}
		keys[id] = clone(key)
	}
	return &Keyring{activeID: activeID, keys: keys}, nil
}

// ActiveKeyID returns the id used for new ciphertext.
func (k *Keyring) ActiveKeyID() string {
	if k == nil {
		return ""
	}
	return k.activeID
}

// KeyIDs returns the loaded ids in sorted order. It never returns key bytes.
func (k *Keyring) KeyIDs() []string {
	if k == nil {
		return nil
	}
	ids := make([]string, 0, len(k.keys))
	for id := range k.keys {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Seal encrypts plaintext with the active key and binds the ciphertext to the
// supplied purpose string via AES-GCM additional authenticated data.
func (k *Keyring) Seal(purpose string, plaintext []byte) (string, error) {
	if k == nil || k.activeID == "" {
		return "", ErrKeyringUnavailable
	}
	key, ok := k.keys[k.activeID]
	if !ok {
		return "", ErrUnknownKeyID
	}
	return sealWithKey(k.activeID, key, purpose, plaintext)
}

// Open decrypts a v2 payload. The key id embedded in the envelope chooses the
// key; rotation keys are therefore decrypt-only.
func (k *Keyring) Open(purpose, payload string) ([]byte, error) {
	if k == nil || len(k.keys) == 0 {
		return nil, ErrKeyringUnavailable
	}
	payload = strings.TrimSpace(payload)
	if !strings.HasPrefix(payload, VersionPrefix) {
		return nil, fmt.Errorf("%w: unsupported envelope version", ErrDecrypt)
	}
	rest := strings.TrimPrefix(payload, VersionPrefix)
	// Key ids are allowed to contain dots (for example "release-2026.12").
	// The ciphertext payload is raw base64url and therefore cannot contain a
	// dot, so the final dot is the unambiguous id/payload delimiter.
	dot := strings.LastIndexByte(rest, '.')
	if dot <= 0 || dot == len(rest)-1 {
		return nil, fmt.Errorf("%w: malformed envelope", ErrDecrypt)
	}
	keyID := rest[:dot]
	key, ok := k.keys[keyID]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownKeyID, keyID)
	}
	raw, err := base64.RawURLEncoding.DecodeString(rest[dot+1:])
	if err != nil {
		return nil, fmt.Errorf("%w: invalid base64", ErrDecrypt)
	}
	plaintext, err := openWithKey(keyID, key, purpose, raw)
	if err != nil {
		return nil, err
	}
	return plaintext, nil
}

// IsSealed reports whether value is a v2 envelope.
func IsSealed(value []byte) bool {
	return strings.HasPrefix(strings.TrimSpace(string(value)), VersionPrefix)
}

// IsLegacyV1 reports whether value is the old api-key envelope.
func IsLegacyV1(value []byte) bool {
	return strings.HasPrefix(strings.TrimSpace(string(value)), LegacyVersionPrefix)
}

// DecryptLegacyAPIKeySecret opens the pre-v2 api-key envelope. The old master
// is the random base64 string previously stored in app_secrets under
// api_key_encryption_key. It exists only for migration.
func DecryptLegacyAPIKeySecret(payload, legacyMaster string) (string, error) {
	payload = strings.TrimSpace(payload)
	legacyMaster = strings.TrimSpace(legacyMaster)
	if payload == "" || legacyMaster == "" || !strings.HasPrefix(payload, LegacyVersionPrefix) {
		return "", ErrDecrypt
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(payload, LegacyVersionPrefix))
	if err != nil {
		return "", ErrDecrypt
	}
	key := sha256.Sum256([]byte("cli2api/api-key-secret/v1\x00" + legacyMaster))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", ErrDecrypt
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", ErrDecrypt
	}
	if len(raw) < gcm.NonceSize()+gcm.Overhead() {
		return "", ErrDecrypt
	}
	nonce, ciphertext := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", ErrDecrypt
	}
	return string(plain), nil
}

// ReadKeyFile loads a 32-byte key from path. Accepted encodings are raw
// 32 bytes, 64 hex characters, or base64/base64url (standard or raw) of 32
// bytes. Trailing whitespace/newlines are ignored.
func ReadKeyFile(path string) ([]byte, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, fmt.Errorf("%w: key path required", ErrKeyringUnavailable)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: key path must be a regular file", ErrKeyringUnavailable)
	}
	// Reject writable key material. Read bits are intentionally not restricted
	// further because Docker secrets are commonly mounted 0444 inside an
	// otherwise isolated container. A host deployment should use 0400/0440.
	// Windows synthesizes permission bits for files, so this check only has
	// meaning on Unix hosts.
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("%w: key file must not be group/world writable", ErrKeyringUnavailable)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return DecodeKey(raw)
}

// DecodeKey normalizes the supported on-disk key encodings.
func DecodeKey(raw []byte) ([]byte, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, ErrInvalidKey
	}
	if len(raw) == 32 {
		return clone(raw), nil
	}
	if len(trimmed) == 64 {
		if decoded, err := hex.DecodeString(trimmed); err == nil && len(decoded) == 32 {
			return decoded, nil
		}
	}
	encodings := []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding,
		base64.URLEncoding, base64.RawURLEncoding,
	}
	for _, encoding := range encodings {
		if decoded, err := encoding.DecodeString(trimmed); err == nil && len(decoded) == 32 {
			return decoded, nil
		}
	}
	return nil, ErrInvalidKey
}

// ValidateKeyID restricts ids to a conservative filename/log-safe alphabet so
// a key id can never inject envelope delimiters or terminal escapes.
func ValidateKeyID(id string) error {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 64 {
		return fmt.Errorf("master key id must be 1-64 characters")
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '_', c == '.':
		default:
			return fmt.Errorf("master key id contains invalid character %q", c)
		}
	}
	return nil
}

func sealWithKey(keyID string, key []byte, purpose string, plaintext []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("encrypt secret: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("encrypt secret: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("encrypt secret: %w", err)
	}
	sealed := gcm.Seal(nil, nonce, plaintext, envelopeAAD(keyID, purpose))
	payload := append(nonce, sealed...)
	return VersionPrefix + keyID + "." + base64.RawURLEncoding.EncodeToString(payload), nil
}

func openWithKey(keyID string, key []byte, purpose string, payload []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrDecrypt
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrDecrypt
	}
	if len(payload) < gcm.NonceSize()+gcm.Overhead() {
		return nil, ErrDecrypt
	}
	nonce, ciphertext := payload[:gcm.NonceSize()], payload[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ciphertext, envelopeAAD(keyID, purpose))
	if err != nil {
		return nil, ErrDecrypt
	}
	return plain, nil
}

// envelopeAAD authenticates the envelope version, key id, and logical purpose.
// The key id selects the AES key during Open; binding it into GCM AAD also
// prevents a ciphertext from being re-labelled with another loaded key id
// (including a rotation key that happens to share key bytes).
func envelopeAAD(keyID, purpose string) []byte {
	return []byte(fmt.Sprintf("v2:%d:%s:%d:%s", len(keyID), keyID, len(purpose), purpose))
}

func splitPathList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		if value := strings.TrimSpace(field); value != "" {
			out = append(out, value)
		}
	}
	return out
}

func parseRotationEntry(entry string) (string, string) {
	entry = strings.TrimSpace(entry)
	if equals := strings.IndexByte(entry, '='); equals > 0 {
		return strings.TrimSpace(entry[:equals]), strings.TrimSpace(entry[equals+1:])
	}
	return "", entry
}

func keyIDFromPath(path string) string {
	base := strings.TrimSpace(path)
	if idx := strings.LastIndexAny(base, `/\`); idx >= 0 {
		base = base[idx+1:]
	}
	base = strings.TrimSuffix(base, ".key")
	if base == "" {
		return "rotation"
	}
	var b strings.Builder
	for i := 0; i < len(base); i++ {
		c := base[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
			b.WriteByte(c)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() > 64 {
		return b.String()[:64]
	}
	return b.String()
}

func clone(in []byte) []byte {
	out := make([]byte, len(in))
	copy(out, in)
	return out
}
