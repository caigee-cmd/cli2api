package control

import (
	"context"
	"crypto/rand"
	"encoding/base64"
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

type Keys struct {
	store accounts.AccountStore

	mu        sync.Mutex
	cipherKey string

	touchMu   sync.Mutex
	lastTouch map[string]time.Time
}

func NewKeys(store accounts.AccountStore) *Keys {
	if store == nil {
		return nil
	}
	return &Keys{store: store}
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

func (k *Keys) Create(ctx context.Context, input accounts.CreateAPIKey) (accounts.APIKey, error) {
	prepared, err := accounts.PrepareCreateAPIKey(input)
	if err != nil {
		return accounts.APIKey{}, err
	}
	secret, err := accounts.GenerateAPIKeySecret()
	if err != nil {
		return accounts.APIKey{}, err
	}
	master, err := k.encryptionKey(ctx)
	if err != nil {
		return accounts.APIKey{}, err
	}
	ciphertext, err := accounts.EncryptAPIKeySecret(secret, master)
	if err != nil {
		return accounts.APIKey{}, err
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
	ciphertext, ok, err := k.store.GetAPIKeySecret(ctx, id)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", accounts.ErrAPIKeySecretUnavailable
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
