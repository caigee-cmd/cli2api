package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func newAPIKeyID() string {
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Sprintf("key_%d", time.Now().UnixNano())
	}
	return "key_" + hex.EncodeToString(raw)
}

func (s *Store) InsertAPIKey(ctx context.Context, key accounts.StoredAPIKey) (accounts.APIKey, error) {
	if strings.TrimSpace(key.ID) == "" {
		key.ID = newAPIKeyID()
	}
	if key.CreatedAt.IsZero() {
		key.CreatedAt = time.Now().UTC()
	}
	if key.UpdatedAt.IsZero() {
		key.UpdatedAt = key.CreatedAt
	}
	if key.Providers == nil {
		key.Providers = []string{}
	}
	payload, err := json.Marshal(key.Providers)
	if err != nil {
		return accounts.APIKey{}, err
	}
	_, err = s.db.ExecContext(ctx, `
INSERT INTO api_keys (id, name, key_hash, prefix, secret_ciphertext, providers_json, enabled, max_inflight, model_aggregation, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		key.ID, key.Name, key.KeyHash, key.Prefix, key.SecretCiphertext, string(payload), boolToInt(key.Enabled), key.MaxInFlight,
		boolToInt(key.ModelAggregation), formatTime(key.CreatedAt), formatTime(key.UpdatedAt),
	)
	if err != nil {
		return accounts.APIKey{}, fmt.Errorf("create api key: %w", err)
	}
	return s.GetAPIKey(ctx, key.ID)
}

func (s *Store) SaveAPIKey(ctx context.Context, key accounts.StoredAPIKey) (accounts.APIKey, error) {
	if key.Providers == nil {
		key.Providers = []string{}
	}
	if key.UpdatedAt.IsZero() {
		key.UpdatedAt = time.Now().UTC()
	}
	payload, err := json.Marshal(key.Providers)
	if err != nil {
		return accounts.APIKey{}, err
	}
	result, err := s.db.ExecContext(ctx, `
UPDATE api_keys SET name = ?, providers_json = ?, enabled = ?, max_inflight = ?, model_aggregation = ?, updated_at = ?
WHERE id = ?`, key.Name, string(payload), boolToInt(key.Enabled), key.MaxInFlight, boolToInt(key.ModelAggregation), formatTime(key.UpdatedAt), key.ID)
	if err != nil {
		return accounts.APIKey{}, fmt.Errorf("update api key: %w", err)
	}
	changed, _ := result.RowsAffected()
	if changed == 0 {
		return accounts.APIKey{}, accounts.ErrAPIKeyNotFound
	}
	return s.GetAPIKey(ctx, key.ID)
}

func (s *Store) ListAPIKeys(ctx context.Context) ([]accounts.APIKey, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, prefix, secret_ciphertext, providers_json, enabled, max_inflight, model_aggregation, last_used_at, created_at, updated_at
FROM api_keys ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	defer rows.Close()
	var keys []accounts.APIKey
	for rows.Next() {
		key, err := scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func (s *Store) GetAPIKey(ctx context.Context, id string) (accounts.APIKey, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, name, prefix, secret_ciphertext, providers_json, enabled, max_inflight, model_aggregation, last_used_at, created_at, updated_at
FROM api_keys WHERE id = ?`, strings.TrimSpace(id))
	key, err := scanAPIKey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return accounts.APIKey{}, accounts.ErrAPIKeyNotFound
	}
	if err != nil {
		return accounts.APIKey{}, fmt.Errorf("get api key: %w", err)
	}
	return key, nil
}

func (s *Store) GetAPIKeySecret(ctx context.Context, id string) (string, bool, error) {
	var ciphertext string
	err := s.db.QueryRowContext(ctx, `SELECT secret_ciphertext FROM api_keys WHERE id = ?`, strings.TrimSpace(id)).Scan(&ciphertext)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, accounts.ErrAPIKeyNotFound
	}
	if err != nil {
		return "", false, fmt.Errorf("get api key secret: %w", err)
	}
	return ciphertext, strings.TrimSpace(ciphertext) != "", nil
}

func (s *Store) LookupAPIKey(ctx context.Context, secret string) (accounts.APIKey, bool, error) {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return accounts.APIKey{}, false, nil
	}
	row := s.db.QueryRowContext(ctx, `
SELECT id, name, prefix, secret_ciphertext, providers_json, enabled, max_inflight, model_aggregation, last_used_at, created_at, updated_at
FROM api_keys WHERE key_hash = ?`, accounts.HashAPIKey(secret))
	key, err := scanAPIKey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return accounts.APIKey{}, false, nil
	}
	if err != nil {
		return accounts.APIKey{}, false, fmt.Errorf("lookup api key: %w", err)
	}
	return key, true, nil
}

func (s *Store) DeleteAPIKey(ctx context.Context, id string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM api_keys WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return fmt.Errorf("delete api key: %w", err)
	}
	changed, _ := result.RowsAffected()
	if changed == 0 {
		return accounts.ErrAPIKeyNotFound
	}
	return nil
}

func (s *Store) TouchAPIKey(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	now := formatTime(time.Now().UTC())
	_, err := s.db.ExecContext(ctx, `UPDATE api_keys SET last_used_at = ? WHERE id = ?`, now, id)
	if err != nil {
		return fmt.Errorf("touch api key: %w", err)
	}
	return nil
}

func scanAPIKey(row rowScanner) (accounts.APIKey, error) {
	var key accounts.APIKey
	var providersJSON string
	var secretCiphertext string
	var lastUsed, created, updated sql.NullString
	var enabled int
	var aggregation int
	if err := row.Scan(&key.ID, &key.Name, &key.Prefix, &secretCiphertext, &providersJSON, &enabled, &key.MaxInFlight, &aggregation, &lastUsed, &created, &updated); err != nil {
		return accounts.APIKey{}, err
	}
	key.Enabled = enabled != 0
	key.ModelAggregation = aggregation != 0
	key.Copyable = strings.TrimSpace(secretCiphertext) != ""
	if strings.TrimSpace(providersJSON) != "" && providersJSON != "null" {
		if err := json.Unmarshal([]byte(providersJSON), &key.Providers); err != nil {
			return accounts.APIKey{}, fmt.Errorf("decode api key providers: %w", err)
		}
	}
	if key.Providers == nil {
		key.Providers = []string{}
	}
	if lastUsed.Valid {
		parsed := parseTime(lastUsed.String)
		key.LastUsedAt = &parsed
	}
	key.CreatedAt = parseTime(created.String)
	key.UpdatedAt = parseTime(updated.String)
	return key, nil
}
