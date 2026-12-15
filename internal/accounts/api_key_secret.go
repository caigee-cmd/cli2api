package accounts

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ErrAPIKeySecretUnavailable means the stored key predates copy support or its
// ciphertext can no longer be opened. Callers should ask the operator to mint a
// replacement key; they must never fall back to a hash-derived value.
var ErrAPIKeySecretUnavailable = errors.New("api key secret is not available")

const apiKeySecretPrefix = "v1."

// deriveAPIKeySecretKey binds the AES key to one purpose so the same secret
// cannot be reused as a different kind of key.
func deriveAPIKeySecretKey(master string) [32]byte {
	return sha256.Sum256([]byte("cli2api/api-key-secret/v1\x00" + master))
}

// EncryptAPIKeySecret seals a client key with AES-256-GCM. The returned value
// is versioned base64(nonce || ciphertext || tag), safe for a SQLite TEXT
// column. The master key lives in app_secrets and is generated once.
func EncryptAPIKeySecret(secret, master string) (string, error) {
	if strings.TrimSpace(secret) == "" {
		return "", fmt.Errorf("api key secret required")
	}
	if strings.TrimSpace(master) == "" {
		return "", fmt.Errorf("api key encryption key required")
	}
	key := deriveAPIKeySecretKey(master)
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", fmt.Errorf("encrypt api key secret: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("encrypt api key secret: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("encrypt api key secret: %w", err)
	}
	sealed := gcm.Seal(nil, nonce, []byte(secret), nil)
	payload := append(nonce, sealed...)
	return apiKeySecretPrefix + base64.RawURLEncoding.EncodeToString(payload), nil
}

// DecryptAPIKeySecret opens a value produced by EncryptAPIKeySecret. A wrong
// master key, a tampered payload and an old format all return
// ErrAPIKeySecretUnavailable so handlers do not leak which check failed.
func DecryptAPIKeySecret(payload, master string) (string, error) {
	payload = strings.TrimSpace(payload)
	if payload == "" || strings.TrimSpace(master) == "" || !strings.HasPrefix(payload, apiKeySecretPrefix) {
		return "", ErrAPIKeySecretUnavailable
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(payload, apiKeySecretPrefix))
	if err != nil {
		return "", ErrAPIKeySecretUnavailable
	}
	key := deriveAPIKeySecretKey(master)
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", ErrAPIKeySecretUnavailable
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", ErrAPIKeySecretUnavailable
	}
	if len(raw) < gcm.NonceSize()+gcm.Overhead() {
		return "", ErrAPIKeySecretUnavailable
	}
	nonce, ciphertext := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", ErrAPIKeySecretUnavailable
	}
	return string(plain), nil
}
