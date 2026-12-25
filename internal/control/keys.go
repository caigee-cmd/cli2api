package control

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

const (
	apiKeyEncryptionSecret = "api_key_encryption_key"
	// apiKeyTouchInterval coalesces last_used_at writes. The timestamp is a
	// console display field; writing SQLite on every request would serialize
	// all named-key traffic behind the single SQLite writer connection.
	apiKeyTouchInterval = 30 * time.Second
)

// ErrAPIKeyCodecUnavailable means secure API-key storage was requested without
// a configured codec. Create and Reveal fail closed instead of falling back to
// legacy in-database encryption or plaintext.
var ErrAPIKeyCodecUnavailable = errors.New("api key codec is not configured")

// APIKeyCodec seals and opens console API-key secrets. Implementations own the
// key material outside SQLite; control only invokes the codec.
type APIKeyCodec interface {
	SealAPIKey(plaintext string) (string, error)
	OpenAPIKey(ciphertext string) (string, error)
}

type Keys struct {
	store accounts.AccountStore

	codec    APIKeyCodec
	useCodec bool

	mu        sync.Mutex
	cipherKey string

	touchMu   sync.Mutex
	lastTouch map[string]time.Time
}

// NewKeys returns the legacy store-backed key manager. It keeps the historical
// app_secrets/api_key_encryption_key path for existing callers and tests.
func NewKeys(store accounts.AccountStore) *Keys {
	if store == nil {
		return nil
	}
	return &Keys{store: store}
}

// NewKeysWithCodec returns a key manager that delegates all API-key secret
// sealing and opening to codec. A nil codec is retained as a fail-closed
// configuration so Create and Reveal return ErrAPIKeyCodecUnavailable instead
// of silently falling back to the legacy database master key.
func NewKeysWithCodec(store accounts.AccountStore, codec APIKeyCodec) *Keys {
	if store == nil {
		return nil
	}
	return &Keys{store: store, codec: codec, useCodec: true}
}

func (k *Keys) List(ctx context.Context) ([]accounts.APIKey, error) {
	keys, err := k.store.ListAPIKeys(ctx)
	if err != nil {
		return nil, err
	}
	if keys == nil {
		keys = []accounts.APIKey{}
	}
	return keys, nil
}

func (k *Keys) encryptionKey(ctx context.Context) (string, error) {
	if k == nil || k.store == nil {
		return "", fmt.Errorf("api key store is not configured")
	}
	if k.useCodec {
		return "", ErrAPIKeyCodecUnavailable
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.cipherKey != "" {
		return k.cipherKey, nil
	}
	if existing, ok, err := k.store.GetSecret(ctx, apiKeyEncryptionSecret); err != nil {
		return "", err
	} else if ok && existing != "" {
		k.cipherKey = existing
		return existing, nil
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate api key encryption key: %w", err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	if err := k.store.SetSecret(ctx, apiKeyEncryptionSecret, encoded); err != nil {
		return "", err
	}
	k.cipherKey = encoded
	return encoded, nil
}

func (k *Keys) secureCodec() (APIKeyCodec, error) {
	if k == nil || k.store == nil {
		return nil, fmt.Errorf("api key store is not configured")
	}
	if k.codec == nil {
		return nil, ErrAPIKeyCodecUnavailable
	}
	return k.codec, nil
}

func (k *Keys) Create(ctx context.Context, input accounts.CreateAPIKey) (accounts.APIKey, error) {
	if k == nil || k.store == nil {
		return accounts.APIKey{}, fmt.Errorf("api key store is not configured")
	}
	var codec APIKeyCodec
	if k.useCodec {
		var err error
		codec, err = k.secureCodec()
		if err != nil {
			return accounts.APIKey{}, err
		}
	}
	prepared, err := accounts.PrepareCreateAPIKey(input)
	if err != nil {
		return accounts.APIKey{}, err
	}
	secret, err := accounts.GenerateAPIKeySecret()
	if err != nil {
		return accounts.APIKey{}, err
	}
	var ciphertext string
	if k.useCodec {
		ciphertext, err = codec.SealAPIKey(secret)
		if err != nil {
			return accounts.APIKey{}, fmt.Errorf("seal api key secret: %w", err)
		}
	} else {
		master, err := k.encryptionKey(ctx)
		if err != nil {
			return accounts.APIKey{}, err
		}
		ciphertext, err = accounts.EncryptAPIKeySecret(secret, master)
		if err != nil {
			return accounts.APIKey{}, err
		}
	}
	now := time.Now().UTC()
	stored, err := k.store.InsertAPIKey(ctx, accounts.StoredAPIKey{
		Name:             prepared.Name,
		Prefix:           accounts.APIKeyPrefix(secret),
		KeyHash:          accounts.HashAPIKey(secret),
		SecretCiphertext: ciphertext,
		Providers:        prepared.Providers,
		Enabled:          prepared.Enabled,
		MaxInFlight:      prepared.MaxInFlight,
		ModelAggregation: prepared.ModelAggregation,
		CreatedAt:        now,
		UpdatedAt:        now,
	})
	if err != nil {
		return accounts.APIKey{}, err
	}
	stored.Secret = secret
	stored.SecretOnce = true
	stored.Copyable = true
	return stored, nil
}

// Reveal decrypts one stored client key. The caller must verify the console
// key first; this method only owns the at-rest decryption.
func (k *Keys) Reveal(ctx context.Context, id string) (string, error) {
	if k == nil || k.store == nil {
		return "", accounts.ErrAPIKeySecretUnavailable
	}
	var codec APIKeyCodec
	if k.useCodec {
		var err error
		codec, err = k.secureCodec()
		if err != nil {
			return "", err
		}
	}
	ciphertext, ok, err := k.store.GetAPIKeySecret(ctx, id)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", accounts.ErrAPIKeySecretUnavailable
	}
	if k.useCodec {
		plaintext, err := codec.OpenAPIKey(ciphertext)
		if err != nil {
			return "", fmt.Errorf("open api key secret: %w", err)
		}
		return plaintext, nil
	}
	master, err := k.encryptionKey(ctx)
	if err != nil {
		return "", err
	}
	return accounts.DecryptAPIKeySecret(ciphertext, master)
}

func (k *Keys) Get(ctx context.Context, id string) (accounts.APIKey, error) {
	return k.store.GetAPIKey(ctx, id)
}

func (k *Keys) Update(ctx context.Context, id string, input accounts.UpdateAPIKey) (accounts.APIKey, error) {
	current, err := k.store.GetAPIKey(ctx, id)
	if err != nil {
		return accounts.APIKey{}, err
	}
	merged, err := accounts.ApplyAPIKeyUpdate(current, input)
	if err != nil {
		return accounts.APIKey{}, err
	}
	return k.store.SaveAPIKey(ctx, accounts.StoredAPIKey{
		ID:               merged.ID,
		Name:             merged.Name,
		Prefix:           merged.Prefix,
		Providers:        merged.Providers,
		Enabled:          merged.Enabled,
		MaxInFlight:      merged.MaxInFlight,
		ModelAggregation: merged.ModelAggregation,
		UpdatedAt:        time.Now().UTC(),
	})
}

func (k *Keys) Delete(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if err := k.store.DeleteAPIKey(ctx, id); err != nil {
		return err
	}
	k.touchMu.Lock()
	delete(k.lastTouch, id)
	k.touchMu.Unlock()
	return nil
}

func (s *Keys) SetConsoleSecret(ctx context.Context, secretName, secret string) error {
	return s.store.SetSecret(ctx, secretName, secret)
}

// ConsoleSecret reads the currently persisted console secret so a rotation can
// roll back if persisting the replacement fails.
func (s *Keys) ConsoleSecret(ctx context.Context, secretName string) (string, bool, error) {
	if s == nil || s.store == nil {
		return "", false, nil
	}
	return s.store.GetSecret(ctx, secretName)
}

func (k *Keys) Touch(ctx context.Context, id string) error {
	if k == nil || k.store == nil {
		return nil
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	now := time.Now()
	k.touchMu.Lock()
	if k.lastTouch == nil {
		k.lastTouch = map[string]time.Time{}
	}
	if last, ok := k.lastTouch[id]; ok && now.Sub(last) < apiKeyTouchInterval {
		k.touchMu.Unlock()
		return nil
	}
	k.lastTouch[id] = now
	k.touchMu.Unlock()
	if err := k.store.TouchAPIKey(ctx, id); err != nil {
		k.touchMu.Lock()
		if current, ok := k.lastTouch[id]; ok && current.Equal(now) {
			delete(k.lastTouch, id)
		}
		k.touchMu.Unlock()
		return err
	}
	return nil
}
