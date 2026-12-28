package store

import (
	"context"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// CredentialEnvelopeStore is the persistence contract for credentials and
// secrets that must be sealed at rest. The SQLite implementation binds every
// ciphertext to its logical purpose (category, account, format) through the
// external key ring installed by OpenStoreWithSecrets. The interface reuses the
// existing Store methods instead of introducing a parallel credential API.
type CredentialEnvelopeStore interface {
	GetSecret(ctx context.Context, name string) (string, bool, error)
	SetSecret(ctx context.Context, name, value string) error
	SetSecretOrEmpty(ctx context.Context, name, value string) error
	SaveCredential(ctx context.Context, accountID, authType string, credential accounts.NativeCredential) error
	LoadCredential(ctx context.Context, accountID string) (accounts.NativeCredential, error)
	SaveCredentialPayload(ctx context.Context, accountID, format string, payload []byte) error
	LoadCredentialPayload(ctx context.Context, accountID string) (string, []byte, error)
	SealAPIKeySecret(plaintext string) (string, error)
	OpenAPIKeySecret(ciphertext string) (string, error)
	CredentialMigrationState(ctx context.Context) (CredentialMigrationState, error)
}

// CredentialMigrationState is the read-only view of the store's credential
// envelope migration completion and compatibility evidence. It lets routers
// and updaters inspect the durability fact without importing SQLite or secrets.
type CredentialMigrationState struct {
	Completed            bool
	MasterKeyID          string
	CompletedAt          string
	BackupSHA256         string
	BackupQuickCheck     string
	BackupVerifiedAt     string
	MinCompatibleVersion string
}

// RequestLifecycleStore is the durable request ledger contract. Start is
// idempotent, transitions are monotonic, and Finish is an idempotent UPSERT
// whose terminal state always wins over any later non-terminal write.
type RequestLifecycleStore interface {
	StartRequest(ctx context.Context, log accounts.RequestLog) error
	TransitionRequest(ctx context.Context, id string, state RequestLifecycleState, observedAt time.Time) error
	FinishRequest(ctx context.Context, log accounts.RequestLog) error
	GetRequestLifecycle(ctx context.Context, id string) (RequestLifecycle, error)
	GetRequestLog(ctx context.Context, id string) (accounts.RequestLog, error)
	InsertRequestLog(ctx context.Context, log accounts.RequestLog) error
	UpdateRequestLog(ctx context.Context, log accounts.RequestLog) error
	InsertRequestLogIfAbsent(ctx context.Context, log accounts.RequestLog) (bool, error)
	UpdateRequestLogMonotonic(ctx context.Context, log accounts.RequestLog) (bool, error)
	InsertRequestAttempt(ctx context.Context, attempt accounts.RequestAttempt) error
	InsertRequestStreamDiagnostic(ctx context.Context, diagnostic accounts.RequestStreamDiagnostic) error
	InsertRequestUsageDetail(ctx context.Context, detail accounts.RequestUsageDetail) error
	ReconcileStaleRequestLogs(ctx context.Context, now time.Time, staleBefore time.Duration) (int64, error)
	ExpireRequestLogDetail(ctx context.Context, olderThan time.Duration) (int64, error)
	PurgeRequestLogs(ctx context.Context, olderThan time.Duration, maxRows int) (int64, error)
}

// ResponseStateStore stores opaque conversation/response state. The composite
// key isolates state by API key, session, and response id. Callers either
// inject a ResponseStateCipher (for example a secrets.Keyring) and use the
// plaintext Payload methods, or seal the state themselves and use the
// Encrypted methods. The store never creates or persists a master key.
type ResponseStateStore interface {
	PutResponseState(ctx context.Context, state ResponseState) error
	GetResponseState(ctx context.Context, apiKeyID, sessionID, responseID string) (ResponseState, error)
	DeleteResponseState(ctx context.Context, apiKeyID, sessionID, responseID string) (bool, error)
	PurgeExpiredResponseStates(ctx context.Context, now time.Time) (int64, error)
	PutEncryptedResponseState(ctx context.Context, state ResponseState) error
	GetEncryptedResponseState(ctx context.Context, apiKeyID, sessionID, responseID string) (ResponseState, error)
}

// UsageProvenanceStore persists request usage amounts with source,
// estimated and reconciliation evidence.
type UsageProvenanceStore interface {
	InsertRequestUsageDetail(ctx context.Context, detail accounts.RequestUsageDetail) error
	GetRequestLog(ctx context.Context, id string) (accounts.RequestLog, error)
}

// StateEventStore persists ordered, versioned state observations for accounts
// and other state machines. A stale state_version is ignored rather than
// overwriting a newer observation.
type StateEventStore interface {
	AppendStateEvent(ctx context.Context, event StateEvent) (bool, error)
	ListStateEvents(ctx context.Context, scope, entityID string, afterVersion uint64, limit int) ([]StateEvent, error)
	LatestStateVersion(ctx context.Context, scope, entityID string) (uint64, error)
	PruneStateEvents(ctx context.Context, before time.Time) (int64, error)
}

var (
	_ CredentialEnvelopeStore = (*Store)(nil)
	_ RequestLifecycleStore   = (*Store)(nil)
	_ ResponseStateStore      = (*Store)(nil)
	_ StateEventStore         = (*Store)(nil)
	_ UsageProvenanceStore    = (*Store)(nil)
)
