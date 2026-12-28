package store

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestResponseStateEncryptedIsolatedAndBoundToIdentity(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	ring := testKeyring(t, "active-1", testMasterKey(1), nil)
	if err := store.ConfigureResponseState(ring, ResponseStateLimits{MaxEntries: 8, MaxBytes: 4096, TTL: time.Hour}); err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"secret":"plaintext-marker"}`)
	if err := store.PutResponseState(ctx, ResponseState{
		APIKeyID: "key-a", SessionID: "session-a", ResponseID: "resp-1", Payload: payload,
	}); err != nil {
		t.Fatal(err)
	}
	var ciphertext []byte
	if err := store.DB().QueryRowContext(ctx, `
SELECT ciphertext FROM response_states WHERE api_key_id = 'key-a' AND session_id = 'session-a' AND response_id = 'resp-1'`).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ciphertext, []byte("plaintext-marker")) {
		t.Fatalf("plaintext leaked into response_states: %q", ciphertext)
	}
	if !bytes.HasPrefix(ciphertext, []byte("v2.active-1.")) {
		t.Fatalf("ciphertext prefix = %q", ciphertext)
	}
	got, err := store.GetResponseState(ctx, "key-a", "session-a", "resp-1")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Payload, payload) || got.SizeBytes != int64(len(ciphertext)) {
		t.Fatalf("got = %+v", got)
	}
	if got.ExpiresAt.Before(got.CreatedAt) || got.ExpiresAt.After(time.Now().UTC().Add(time.Hour+time.Minute)) {
		t.Fatalf("expires_at out of range: %+v", got)
	}

	// Same response id under a different API key or session is a different row.
	if err := store.PutResponseState(ctx, ResponseState{
		APIKeyID: "key-b", SessionID: "session-a", ResponseID: "resp-1", Payload: []byte("other-key"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutResponseState(ctx, ResponseState{
		APIKeyID: "key-a", SessionID: "session-b", ResponseID: "resp-1", Payload: []byte("other-session"),
	}); err != nil {
		t.Fatal(err)
	}
	otherKey, err := store.GetResponseState(ctx, "key-b", "session-a", "resp-1")
	if err != nil || string(otherKey.Payload) != "other-key" {
		t.Fatalf("other key state = %+v err=%v", otherKey, err)
	}
	otherSession, err := store.GetResponseState(ctx, "key-a", "session-b", "resp-1")
	if err != nil || string(otherSession.Payload) != "other-session" {
		t.Fatalf("other session state = %+v err=%v", otherSession, err)
	}
	if _, err := store.GetResponseState(ctx, "key-b", "session-b", "resp-1"); !errors.Is(err, ErrResponseStateNotFound) {
		t.Fatalf("cross-scope read error = %v", err)
	}

	encrypted, err := store.GetEncryptedResponseState(ctx, "key-a", "session-a", "resp-1")
	if err != nil || !bytes.Equal(encrypted.Ciphertext, ciphertext) || len(encrypted.Payload) != 0 {
		t.Fatalf("encrypted state = %+v err=%v", encrypted, err)
	}

	// AAD is bound to all three identity components. With a cipher installed,
	// an intentionally wrong-scope ciphertext is rejected at write time rather
	// than persisting an undecryptable row.
	wrongScope, err := ring.Seal(ResponseStatePurpose("key-a", "session-a", "resp-1"), []byte("bound"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutEncryptedResponseState(ctx, ResponseState{
		APIKeyID: "key-b", SessionID: "session-a", ResponseID: "resp-bound", Ciphertext: []byte(wrongScope),
	}); err == nil {
		t.Fatal("wrong-scope ciphertext unexpectedly accepted")
	}

	// A wrong external key must fail closed, not return ciphertext as data.
	wrongRing := testKeyring(t, "active-1", testMasterKey(2), nil)
	store.SetResponseStateCipher(wrongRing)
	if _, err := store.GetResponseState(ctx, "key-a", "session-a", "resp-1"); err == nil {
		t.Fatal("wrong key decrypted response state")
	}
	store.SetResponseStateCipher(ring)

	if deleted, err := store.DeleteResponseState(ctx, "key-a", "session-a", "resp-1"); err != nil || !deleted {
		t.Fatalf("delete = %v err=%v", deleted, err)
	}
	if deleted, err := store.DeleteResponseState(ctx, "key-a", "session-a", "resp-1"); err != nil || deleted {
		t.Fatalf("second delete = %v err=%v", deleted, err)
	}
	if _, err := store.GetResponseState(ctx, "key-a", "session-a", "resp-1"); !errors.Is(err, ErrResponseStateNotFound) {
		t.Fatalf("deleted read error = %v", err)
	}
}

func TestResponseStateRequiresCipherAndEnforcesLimits(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	ring := testKeyring(t, "active-1", testMasterKey(1), nil)

	if err := store.PutResponseState(ctx, ResponseState{
		APIKeyID: "k", SessionID: "s", ResponseID: "r", Payload: []byte("state"),
	}); !errors.Is(err, ErrResponseStateCipherUnavailable) {
		t.Fatalf("missing cipher error = %v", err)
	}
	sealed, err := ring.Seal(ResponseStatePurpose("k", "s", "caller"), []byte("state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutEncryptedResponseState(ctx, ResponseState{
		APIKeyID: "k", SessionID: "s", ResponseID: "caller", Ciphertext: []byte(sealed),
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.GetEncryptedResponseState(ctx, "k", "s", "caller"); err != nil || string(got.Ciphertext) != sealed {
		t.Fatalf("caller encrypted state = %+v err=%v", got, err)
	}

	if err := store.ConfigureResponseState(ring, ResponseStateLimits{MaxEntries: 2, MaxBytes: 4096, TTL: time.Hour}); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC()
	for i, id := range []string{"one", "two", "three"} {
		if err := store.PutResponseState(ctx, ResponseState{
			APIKeyID: "k", SessionID: "s", ResponseID: id, Payload: []byte(id),
			CreatedAt: base.Add(time.Duration(i) * time.Second), UpdatedAt: base.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("put %s: %v", id, err)
		}
	}
	var count int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM response_states WHERE api_key_id = 'k' AND session_id = 's'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("stored count = %d, want 2", count)
	}
	if _, err := store.GetResponseState(ctx, "k", "s", "one"); !errors.Is(err, ErrResponseStateNotFound) {
		t.Fatalf("oldest state was not evicted: %v", err)
	}
	if _, err := store.GetResponseState(ctx, "k", "s", "three"); err != nil {
		t.Fatalf("newest state missing: %v", err)
	}

	// Byte cap rejects a single oversized state and evicts older rows.
	if err := store.ConfigureResponseState(ring, ResponseStateLimits{MaxEntries: 10, MaxBytes: 32, TTL: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutResponseState(ctx, ResponseState{
		APIKeyID: "k", SessionID: "s", ResponseID: "huge", Payload: bytes.Repeat([]byte("x"), 128),
	}); !errors.Is(err, ErrResponseStateTooLarge) {
		t.Fatalf("oversized state error = %v", err)
	}
	if err := store.ConfigureResponseState(ring, ResponseStateLimits{MaxEntries: 10, MaxBytes: 120, TTL: time.Hour}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"bytes-a", "bytes-b", "bytes-c"} {
		if err := store.PutResponseState(ctx, ResponseState{
			APIKeyID: "k", SessionID: "s", ResponseID: id, Payload: []byte(id),
		}); err != nil {
			t.Fatalf("put %s: %v", id, err)
		}
	}
	var total int64
	if err := store.DB().QueryRowContext(ctx, `SELECT COALESCE(SUM(size_bytes), 0) FROM response_states`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total > 120 {
		t.Fatalf("stored bytes = %d, want <= 120", total)
	}

	// TTL is capped and expired rows are removed by Get and by cleanup.
	if err := store.ConfigureResponseState(ring, ResponseStateLimits{MaxEntries: 10, MaxBytes: 4096, TTL: 20 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutResponseState(ctx, ResponseState{
		APIKeyID: "k", SessionID: "s", ResponseID: "ttl", Payload: []byte("ttl"),
		ExpiresAt: time.Now().UTC().Add(24 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	row, err := store.GetEncryptedResponseState(ctx, "k", "s", "ttl")
	if err != nil {
		t.Fatal(err)
	}
	if row.ExpiresAt.After(time.Now().UTC().Add(time.Second)) {
		t.Fatalf("ttl was not capped: expires=%s", row.ExpiresAt)
	}
	if _, err := store.PurgeExpiredResponseStates(ctx, time.Now().UTC().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetResponseState(ctx, "k", "s", "ttl"); !errors.Is(err, ErrResponseStateNotFound) {
		t.Fatalf("expired state still readable: %v", err)
	}
}

func TestResponseStateExpiredRowIsDeletedOnRead(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	ring := testKeyring(t, "active-1", testMasterKey(1), nil)
	if err := store.ConfigureResponseState(ring, ResponseStateLimits{TTL: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutResponseState(ctx, ResponseState{
		APIKeyID: "k", SessionID: "s", ResponseID: "expired", Payload: []byte("x"), TTL: 5 * time.Millisecond,
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if _, err := store.GetResponseState(ctx, "k", "s", "expired"); !errors.Is(err, ErrResponseStateNotFound) {
		t.Fatalf("expired read error = %v", err)
	}
	var count int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM response_states WHERE response_id = 'expired'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("expired row count = %d", count)
	}
}

func TestResponseStateConfigIsReleasedOnStoreClose(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "response-state-close.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetResponseStateLimits(ResponseStateLimits{MaxEntries: 4, MaxBytes: 1024, TTL: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, ok := responseStateConfigs.Load(store); !ok {
		t.Fatal("response state config was not installed")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := responseStateConfigs.Load(store); ok {
		t.Fatal("response state config survived Store.Close")
	}
}

func TestResponseStateRejectsEmptyScopeIDs(t *testing.T) {
	ctx := context.Background()
	store := openLifecycleTestStore(t)
	ring := testKeyring(t, "active-1", testMasterKey(1), nil)
	if err := store.ConfigureResponseState(ring, ResponseStateLimits{TTL: time.Hour}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		keyID   string
		session string
		respID  string
	}{
		{"empty_key", "", "session", "resp"},
		{"empty_session", "key", "", "resp"},
		{"empty_response", "key", "session", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := ResponseState{
				APIKeyID: tc.keyID, SessionID: tc.session, ResponseID: tc.respID,
				Payload: []byte("state"),
			}
			if err := store.PutResponseState(ctx, state); !errors.Is(err, ErrInvalidResponseStateScope) {
				t.Fatalf("PutResponseState error = %v, want ErrInvalidResponseStateScope", err)
			}
			sealed, err := ring.Seal(ResponseStatePurpose(tc.keyID, tc.session, tc.respID), []byte("state"))
			if err != nil {
				t.Fatal(err)
			}
			state.Ciphertext = []byte(sealed)
			if err := store.PutEncryptedResponseState(ctx, state); !errors.Is(err, ErrInvalidResponseStateScope) {
				t.Fatalf("PutEncryptedResponseState error = %v, want ErrInvalidResponseStateScope", err)
			}
			if _, err := store.GetResponseState(ctx, tc.keyID, tc.session, tc.respID); !errors.Is(err, ErrInvalidResponseStateScope) {
				t.Fatalf("GetResponseState error = %v, want ErrInvalidResponseStateScope", err)
			}
			if _, err := store.GetEncryptedResponseState(ctx, tc.keyID, tc.session, tc.respID); !errors.Is(err, ErrInvalidResponseStateScope) {
				t.Fatalf("GetEncryptedResponseState error = %v, want ErrInvalidResponseStateScope", err)
			}
			if _, err := store.DeleteResponseState(ctx, tc.keyID, tc.session, tc.respID); !errors.Is(err, ErrInvalidResponseStateScope) {
				t.Fatalf("DeleteResponseState error = %v, want ErrInvalidResponseStateScope", err)
			}
		})
	}
	if _, err := store.DeleteResponseStatesBySession(ctx, "key", ""); !errors.Is(err, ErrInvalidResponseStateScope) {
		t.Fatalf("DeleteResponseStatesBySession empty session error = %v", err)
	}
	if _, err := store.DeleteResponseStatesBySession(ctx, "", "session"); !errors.Is(err, ErrInvalidResponseStateScope) {
		t.Fatalf("DeleteResponseStatesBySession empty key error = %v", err)
	}
	var count int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM response_states`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("invalid scope wrote %d rows", count)
	}
}
