package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/proxy"
	"github.com/caigee-cmd/cli2api/internal/secrets"
	_ "modernc.org/sqlite"
)

type Store struct {
	// path is the on-disk SQLite path. It is used by the verified secret
	// migration restore path; :memory: stores leave it empty.
	path string
	// db is the single writer pool. Keeping it at one connection serializes
	// write transactions at database/sql instead of relying on SQLITE_BUSY.
	db *sql.DB
	// readDB is a separate query-only pool. Request-log statistics and cost
	// aggregation can scan for hundreds of milliseconds; sharing the writer
	// connection made the asynchronous log queue back up and eventually drop
	// rows. WAL readers can run concurrently with the writer's snapshot.
	readDB *sql.DB
	// providerPolicyCache avoids reading the JSON secret on every account
	// Get/List. Provider clients call Get per upstream request to resolve proxy
	// settings, so this is a hot read path. Save/delete secret invalidates it.
	providerPolicy providerPolicyCache
	// providerPolicySave serializes the read-modify-write in
	// SaveProviderPolicy so two concurrent console saves for different
	// provider regions cannot overwrite each other's policy entry.
	providerPolicySave sync.Mutex
	// secrets is the optional external master-key ring. A nil ring preserves
	// the legacy plaintext behavior used by tests and tools that open a store
	// directly; production startup installs it through OpenStoreWithSecrets.
	secrets          *secrets.Keyring
	schemaBackupDir  string
	lastSchemaBackup sqliteBackupEvidence
}

// sqliteDSN turns a database path into the driver DSN.
//
// PRAGMAs such as foreign_keys and busy_timeout are per-connection settings,
// not properties of the file. Running one through db.Exec only configured
// whichever connection that Exec happened to take; every later connection
// database/sql opened (after an idle recycle or a connection-level error)
// started with the defaults, so the ON DELETE CASCADE clauses on
// request_attempts, request_usage_details and request_stream_diagnostics
// silently stopped firing, and lock contention immediately returned
// SQLITE_BUSY instead of waiting. Carrying both pragmas in the DSN makes the
// driver apply them at open time on every connection.
func sqliteDSN(path string) string {
	if strings.Contains(path, "?") {
		// Already a hand-built DSN; leave it alone rather than corrupting it.
		return path
	}
	// foreign_keys / busy_timeout stay on every pooled connection. WAL is the
	// durable journal for personal deploys (crash recovery + concurrent readers
	// against MaxOpenConns=1 writers). synchronous=NORMAL pairs with WAL.
	// cache_size(-8192) ≈ 8 MiB page cache (negative = KiB); temp_store=MEMORY
	// keeps usage-summary temps off disk. Bounded RSS trade for fewer reads.
	return path + "?_foreign_keys=on&_busy_timeout=5000&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-8192)&_pragma=temp_store(MEMORY)"
}

// sqliteReadConns bounds concurrent console/detail reads. Four connections let
// slow aggregations overlap request-log writes without creating an unbounded
// pool on a small personal deployment. Keep-alive reuse also avoids reopening
// the SQLite file for every detail request.
const sqliteReadConns = 4

// sqliteReadDSN keeps every read-pool connection query-only while retaining
// the per-connection busy timeout and page cache. journal_mode/synchronous are
// owned by the writer DSN and intentionally omitted here so opening a reader
// cannot try to mutate the database.
func sqliteReadDSN(path string) string {
	pragmas := "_foreign_keys=on&_busy_timeout=5000&_pragma=query_only(1)&_pragma=cache_size(-8192)&_pragma=temp_store(MEMORY)"
	if strings.Contains(path, "?") {
		return path + "&" + pragmas
	}
	return path + "?" + pragmas
}

func sqliteMemoryPath(path string) bool {
	path = strings.TrimSpace(path)
	lower := strings.ToLower(path)
	if lower == ":memory:" || strings.HasPrefix(lower, "file::memory:") {
		return true
	}
	if !strings.HasPrefix(lower, "file:") {
		return false
	}
	parsed, err := url.Parse(path)
	return err == nil && strings.EqualFold(parsed.Scheme, "file") && strings.EqualFold(parsed.Query().Get("mode"), "memory")
}

// secureSQLiteDataDirectory enforces a private owner-only directory for the
// secure production store. Chmod is safe for data the process owns and fixes
// the shared temporary-directory mode used by test runners and legacy installs.
func secureSQLiteDataDirectory(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if runtime.GOOS == "windows" || sqliteMemoryPath(path) {
		return nil
	}
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create sqlite directory: %w", err)
	}
	info, err := os.Stat(directory)
	if err != nil {
		return fmt.Errorf("inspect sqlite directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("sqlite data path parent is not a directory")
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(directory, 0o700); err != nil {
			return fmt.Errorf("secure sqlite data directory permissions: %w", err)
		}
		info, err = os.Stat(directory)
		if err != nil {
			return fmt.Errorf("verify sqlite directory permissions: %w", err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("sqlite data directory %q must be private; set its mode to 0700", directory)
		}
	}
	return nil
}

func OpenStore(path string) (*Store, error) {
	return openStore(path, nil)
}

// openStore opens SQLite with the optional external keyring already installed
// before schema migrations run. Production startup must pass a non-nil keyring
// so a legacy database upgrade never writes an unencrypted pre-migration
// SQLite snapshot into <data>/backups.
func openStore(path string, keyring *secrets.Keyring) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("sqlite path required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create sqlite directory: %w", err)
	}
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	// foreign_keys and busy_timeout are applied per connection from sqliteDSN
	// at open time; do not rely on a one-shot Exec here, which would only cover
	// whichever pooled connection it happened to run on.
	store := &Store{db: db, path: path, secrets: keyring}
	if err := store.runMigrationsWithBackup(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	readDB, err := sql.Open("sqlite", sqliteReadDSN(path))
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("open sqlite readers: %w", err)
	}
	readDB.SetMaxOpenConns(sqliteReadConns)
	readDB.SetMaxIdleConns(sqliteReadConns)
	if err := readDB.PingContext(context.Background()); err != nil {
		readDB.Close()
		db.Close()
		return nil, fmt.Errorf("initialize sqlite readers: %w", err)
	}
	store.readDB = readDB
	if !sqliteMemoryPath(path) && keyring != nil && runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o600); err != nil {
			_ = readDB.Close()
			_ = db.Close()
			return nil, fmt.Errorf("secure sqlite database permissions: %w", err)
		}
	} else if !sqliteMemoryPath(path) {
		_ = os.Chmod(path, 0o600)
	}
	return store, nil
}

func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	forgetResponseStateConfig(s)
	var errs []error
	if s.readDB != nil && s.readDB != s.db {
		if err := s.readDB.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close sqlite readers: %w", err))
		}
	}
	if s.db != nil {
		if err := s.db.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close sqlite writer: %w", err))
		}
	}
	return errors.Join(errs...)
}

// sqliteFreelistReclaimPages is the freelist threshold before VACUUM. Below
// this, the rewrite cost outweighs reclaim (512 pages ≈ 2MiB at 4KiB pages).
const sqliteFreelistReclaimPages = 512

// ReclaimSQLiteFreelist runs VACUUM when freelist_count is high enough to be
// worth the exclusive lock. The write pool has one connection, but query-only
// readers may still hold a snapshot; busy_timeout bounds that wait. Callers
// invoke it from the hourly purge path only after rows were actually removed.
func (s *Store) ReclaimSQLiteFreelist(ctx context.Context) (reclaimed bool, freelist int, err error) {
	if s == nil || s.db == nil {
		return false, 0, fmt.Errorf("sqlite store unavailable")
	}
	if err := s.db.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&freelist); err != nil {
		return false, 0, fmt.Errorf("pragma freelist_count: %w", err)
	}
	if freelist < sqliteFreelistReclaimPages {
		return false, freelist, nil
	}
	if _, err := s.db.ExecContext(ctx, `VACUUM`); err != nil {
		return false, freelist, fmt.Errorf("vacuum: %w", err)
	}
	return true, freelist, nil
}

// DB exposes the SQLite handle for tests that close or reopen the same file
// while a Manager persist goroutine is still running.
func (s *Store) DB() *sql.DB {
	if s == nil {
		return nil
	}
	return s.db
}

// readHandle returns the query-only pool, falling back to the writer for tests
// or replacement handles that were opened before read/write separation existed.
func (s *Store) readHandle() *sql.DB {
	if s == nil {
		return nil
	}
	if s.readDB != nil {
		return s.readDB
	}
	return s.db
}

// ReplaceDB swaps the SQLite handle. Persist-failure tests close the original
// connection and reopen the same file while Manager is still running. The
// replacement has no separate reader pool, so readHandle falls back to it.
func (s *Store) ReplaceDB(db *sql.DB) {
	if s == nil {
		return
	}
	if s.readDB != nil && s.readDB != s.db {
		_ = s.readDB.Close()
	}
	s.readDB = nil
	s.db = db
	s.invalidateProviderPolicyCache()
}

func validateAccountProxy(providerID, region, raw string) error {
	return accounts.ValidateAccountProxy(providerID, region, raw)
}

func (s *Store) Create(ctx context.Context, input accounts.CreateAccount) (accounts.Account, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return accounts.Account{}, fmt.Errorf("account name required")
	}
	descriptor, region, err := providers.Resolve(input.Provider, input.Region)
	if err != nil {
		return accounts.Account{}, err
	}
	_, hasPolicy, err := s.GetProviderPolicy(ctx, descriptor.ID, region.ID)
	if err != nil {
		return accounts.Account{}, err
	}
	if hasPolicy {
		// Provider policy owns these fields. A proxy on the create payload is
		// the account override and stays on the row; Get/List fill an empty
		// proxy from the policy without writing that fallback back.
		input.CreditFloor = nil
		input.PercentFloor = nil
		input.CheckinTime = ""
		input.WorkBuddyCheckinTime = ""
		input.EnabledModels = nil
		input.SetModelRouting = false
	}
	if err := validateAccountProxy(input.Provider, input.Region, input.ProxyURL); err != nil {
		return accounts.Account{}, err
	}
	if input.CreditFloor != nil && *input.CreditFloor < 0 {
		return accounts.Account{}, fmt.Errorf("credit_floor must be >= 0")
	}
	if input.PercentFloor != nil && *input.PercentFloor < 0 {
		return accounts.Account{}, fmt.Errorf("percent_floor must be >= 0")
	}
	maxInFlight := accounts.DefaultMaxInFlightValue(input.MaxInFlight)
	priority := accounts.DefaultPriorityValue(input.Priority)
	now := time.Now().UTC()
	autoCheckin := accounts.DefaultWorkBuddyAutoCheckin(input.WorkBuddyAutoCheckin)
	checkinTime, err := s.resolveWorkBuddyCheckinTime(ctx, input.WorkBuddyCheckinTime)
	if err != nil {
		return accounts.Account{}, err
	}
	override := strings.TrimSpace(input.CheckinTime)
	genericAutoCheckin := false
	if descriptor.ID == "workbuddy" {
		genericAutoCheckin = autoCheckin
		if override == "" {
			override = strings.TrimSpace(input.WorkBuddyCheckinTime)
		}
	}
	if input.AutoCheckin != nil {
		genericAutoCheckin = *input.AutoCheckin
	}
	if err := accounts.ValidateCheckinSettings(descriptor.ID, region.ID, genericAutoCheckin, override); err != nil {
		return accounts.Account{}, err
	}
	schedule, err := accounts.NormalizeAvailabilitySchedule(accounts.AvailabilitySchedule{
		Start: input.AvailableStart, End: input.AvailableEnd,
		Timezone: input.AvailableTimezone, Days: input.AvailableDays,
	})
	if err != nil {
		return accounts.Account{}, err
	}
	availableStart, availableEnd := schedule.Start, schedule.End
	if descriptor.ID == "workbuddy" {
		autoCheckin = genericAutoCheckin
		if override != "" {
			checkinTime = override
		}
	}
	checkinAutoTime := ""
	if _, supported := providers.CheckinFor(descriptor.ID, region.ID); supported {
		checkinAutoTime = accounts.DefaultCheckinAutoTime(descriptor.ID)
	}
	account := accounts.Account{
		ID:                   newAccountID(),
		Name:                 name,
		Provider:             descriptor.ID,
		ProviderRegion:       region.ID,
		AuthType:             "none",
		Enabled:              input.Enabled,
		MaxInFlight:          maxInFlight,
		Priority:             priority,
		CreditFloor:          input.CreditFloor,
		PercentFloor:         input.PercentFloor,
		NoCooldown:           input.NoCooldown != nil && *input.NoCooldown,
		AvailableStart:       availableStart,
		AvailableEnd:         availableEnd,
		AvailableTimezone:    schedule.Timezone,
		AvailableDays:        schedule.Days,
		WorkBuddyAutoCheckin: autoCheckin,
		WorkBuddyCheckinTime: checkinTime,
		AutoCheckin:          genericAutoCheckin,
		CheckinTime:          override,
		CheckinAutoTime:      checkinAutoTime,
		ProxyURL:             strings.TrimSpace(input.ProxyURL),
		StoredProxyURL:       strings.TrimSpace(input.ProxyURL),
		Status:               "offline",
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	_, err = s.db.ExecContext(ctx, `
	INSERT INTO accounts (
	  id, name, provider, provider_region, auth_type, enabled, max_inflight, priority, credit_floor, percent_floor, drop_system_prompt,
	  workbuddy_auto_checkin, workbuddy_checkin_time, proxy_url, status, created_at, updated_at, auto_checkin, checkin_time, checkin_auto_time, no_cooldown,
	  available_start, available_end, available_timezone, available_days
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		account.ID, account.Name, account.Provider, account.ProviderRegion, account.AuthType,
		account.Enabled, account.MaxInFlight, account.Priority, account.CreditFloor, account.PercentFloor, 0,
		account.WorkBuddyAutoCheckin, account.WorkBuddyCheckinTime, account.ProxyURL, account.Status,
		formatTime(account.CreatedAt), formatTime(account.UpdatedAt),
		account.AutoCheckin, account.CheckinTime, account.CheckinAutoTime, account.NoCooldown,
		account.AvailableStart, account.AvailableEnd, account.AvailableTimezone, account.AvailableDays,
	)
	if err != nil {
		return accounts.Account{}, fmt.Errorf("create account: %w", err)
	}
	if hasPolicy {
		// Return the effective account so Manager can start it with the
		// provider policy, but do not persist those values on the row.
		account, err = s.Get(ctx, account.ID)
		if err != nil {
			_ = s.Delete(ctx, account.ID)
			return accounts.Account{}, err
		}
	}
	return account, nil
}

func (s *Store) Get(ctx context.Context, id string) (accounts.Account, error) {
	account, err := s.getRaw(ctx, id)
	if err != nil {
		return accounts.Account{}, err
	}
	policy, found, err := s.GetProviderPolicy(ctx, account.Provider, account.ProviderRegion)
	if err != nil {
		return accounts.Account{}, err
	}
	if found {
		// Effective account: identity fields come from the row, provider-owned
		// fields come from the provider policy. This overlay is not persisted.
		accounts.ApplyProviderPolicy(&account, policy)
	}
	return account, nil
}

func (s *Store) getRaw(ctx context.Context, id string) (accounts.Account, error) {
	row := s.db.QueryRowContext(ctx, `
	SELECT id, name, provider, provider_region, remote_uid, auth_type, enabled, max_inflight, priority, credit_floor, percent_floor,
	       drop_system_prompt, workbuddy_auto_checkin, workbuddy_checkin_time, proxy_url, last_checkin_at, last_checkin_msg, last_checkin_status,
	       last_checkin_source, last_checkin_synced_at, checkin_auto_time,
	       status, last_error, last_error_kind, cooldown_until, quota_json, created_at, updated_at, auto_checkin, checkin_time, no_cooldown,
	       available_start, available_end, available_timezone, available_days
	FROM accounts WHERE id = ?`, strings.TrimSpace(id))
	account, err := scanAccount(row)
	if errors.Is(err, sql.ErrNoRows) {
		return accounts.Account{}, accounts.ErrAccountNotFound
	}
	if err != nil {
		return accounts.Account{}, fmt.Errorf("get account: %w", err)
	}
	if err := s.loadAccountRouting(ctx, &account); err != nil {
		return accounts.Account{}, err
	}
	return account, nil
}

type rowScanner interface {
	Scan(...any) error
}

func scanAccount(row rowScanner) (accounts.Account, error) {
	var account accounts.Account
	var cooldown, quotaJSON, created, updated sql.NullString
	var creditFloor, percentFloor sql.NullFloat64
	var dropSystemPrompt int
	err := row.Scan(
		&account.ID, &account.Name, &account.Provider, &account.ProviderRegion, &account.RemoteUID,
		&account.AuthType, &account.Enabled, &account.MaxInFlight, &account.Priority, &creditFloor, &percentFloor,
		&dropSystemPrompt, &account.WorkBuddyAutoCheckin, &account.WorkBuddyCheckinTime, &account.ProxyURL, &account.LastCheckinAt, &account.LastCheckinMsg, &account.LastCheckinStatus,
		&account.LastCheckinSource, &account.LastCheckinSyncedAt, &account.CheckinAutoTime,
		&account.Status, &account.LastError, &account.LastErrorKind, &cooldown, &quotaJSON, &created, &updated,
		&account.AutoCheckin, &account.CheckinTime, &account.NoCooldown,
		&account.AvailableStart, &account.AvailableEnd, &account.AvailableTimezone, &account.AvailableDays,
	)
	if err != nil {
		return accounts.Account{}, err
	}
	account.ProxyURL = strings.TrimSpace(account.ProxyURL)
	account.StoredProxyURL = account.ProxyURL
	if creditFloor.Valid {
		value := creditFloor.Float64
		account.CreditFloor = &value
	}
	if percentFloor.Valid {
		value := percentFloor.Float64
		account.PercentFloor = &value
	}
	if account.Provider == "" {
		account.Provider = "qoder"
	}
	if account.ProviderRegion == "" {
		account.ProviderRegion = "global"
	}
	if account.WorkBuddyCheckinTime == "" {
		account.WorkBuddyCheckinTime = accounts.DefaultWorkBuddyCheckinTime
	}
	if _, supported := providers.CheckinFor(account.Provider, account.ProviderRegion); supported && account.CheckinAutoTime == "" {
		// The first upstream sync overwrites this with the observed window. The
		// in-memory fallback makes the scheduler use the new auto rule immediately
		// after upgrade instead of waiting for the first sweep.
		account.CheckinAutoTime = accounts.DefaultCheckinAutoTime(account.Provider)
	}
	account.CreatedAt = parseTime(created.String)
	account.UpdatedAt = parseTime(updated.String)
	if cooldown.Valid && cooldown.String != "" {
		parsed := parseTime(cooldown.String)
		account.CooldownUntil = &parsed
	}
	if quotaJSON.Valid && quotaJSON.String != "" {
		var quota accounts.QuotaSnapshot
		if json.Unmarshal([]byte(quotaJSON.String), &quota) == nil {
			account.Quota = &quota
		}
	}
	return account, nil
}

func newAccountID() string {
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Sprintf("acc_%d", time.Now().UnixNano())
	}
	return "acc_" + hex.EncodeToString(raw)
}

func formatTime(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}

func parseTime(value string) time.Time {
	parsed, _ := time.Parse(time.RFC3339Nano, value)
	return parsed
}

// CountAccounts returns how many account rows exist without loading credentials
// or quota JSON. Overview summary and similar hot console paths use it instead
// of List when they only need a headcount.
func (s *Store) CountAccounts(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count accounts: %w", err)
	}
	return n, nil
}

// ListLiveMeta returns the thin account rows /api/live needs. It skips
// quota_json, credentials, provider policies, and routing tables.
func (s *Store) ListLiveMeta(ctx context.Context) ([]accounts.LiveAccountMeta, error) {
	rows, err := s.db.QueryContext(ctx, `
	SELECT id, name, provider, enabled, max_inflight
	FROM accounts ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("list live account meta: %w", err)
	}
	defer rows.Close()
	out := make([]accounts.LiveAccountMeta, 0, 32)
	for rows.Next() {
		var meta accounts.LiveAccountMeta
		if err := rows.Scan(&meta.ID, &meta.Name, &meta.Provider, &meta.Enabled, &meta.MaxInFlight); err != nil {
			return nil, fmt.Errorf("scan live account meta: %w", err)
		}
		out = append(out, meta)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list live account meta: %w", err)
	}
	return out, nil
}

func (s *Store) List(ctx context.Context) ([]accounts.Account, error) {
	raw, err := s.ListRaw(ctx)
	if err != nil {
		return nil, err
	}
	envelope, err := s.readProviderPolicies(ctx)
	if err != nil {
		return nil, err
	}
	for i := range raw {
		policy, ok := envelope.Policies[accounts.ProviderPolicyKey(raw[i].Provider, raw[i].ProviderRegion)]
		if ok {
			accounts.ApplyProviderPolicy(&raw[i], policy)
		}
	}
	return raw, nil
}

func (s *Store) ListRaw(ctx context.Context) ([]accounts.Account, error) {
	rows, err := s.db.QueryContext(ctx, `
	SELECT id, name, provider, provider_region, remote_uid, auth_type, enabled, max_inflight, priority, credit_floor, percent_floor,
	       drop_system_prompt, workbuddy_auto_checkin, workbuddy_checkin_time, proxy_url, last_checkin_at, last_checkin_msg, last_checkin_status,
	       last_checkin_source, last_checkin_synced_at, checkin_auto_time,
	       status, last_error, last_error_kind, cooldown_until, quota_json, created_at, updated_at, auto_checkin, checkin_time, no_cooldown,
	       available_start, available_end, available_timezone, available_days
	FROM accounts ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("list accounts: %w", err)
	}
	defer rows.Close()
	var accounts []accounts.Account
	for rows.Next() {
		account, err := scanAccount(rows)
		if err != nil {
			return nil, fmt.Errorf("scan account: %w", err)
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.loadAccountRoutingList(ctx, accounts); err != nil {
		return nil, err
	}
	return accounts, nil
}

func (s *Store) Update(ctx context.Context, id string, input accounts.UpdateAccount) error {
	account, err := s.getRaw(ctx, id)
	if err != nil {
		return err
	}
	policy, hasPolicy, err := s.GetProviderPolicy(ctx, account.Provider, account.ProviderRegion)
	if err != nil {
		return err
	}
	if hasPolicy {
		// A provider-owned field cannot be edited through the account surface.
		// PATCH identity/scheduling fields only, leaving the provider policy as
		// the sole source of truth.
		input = accounts.StripProviderOwnedSettings(input)
	}
	if name := strings.TrimSpace(input.Name); name != "" {
		account.Name = name
	}
	if input.Enabled != nil {
		account.Enabled = *input.Enabled
	}
	if input.MaxInFlight != nil && *input.MaxInFlight > 0 {
		account.MaxInFlight = *input.MaxInFlight
	}
	if input.Priority != nil && *input.Priority > 0 {
		account.Priority = *input.Priority
	}
	if input.CreditFloor != nil {
		if *input.CreditFloor < 0 {
			return fmt.Errorf("credit_floor must be >= 0")
		}
		value := *input.CreditFloor
		account.CreditFloor = &value
	} else if input.SetCreditFloor {
		account.CreditFloor = nil
	}
	if input.PercentFloor != nil {
		if *input.PercentFloor < 0 {
			return fmt.Errorf("percent_floor must be >= 0")
		}
		value := *input.PercentFloor
		account.PercentFloor = &value
	} else if input.SetPercentFloor {
		account.PercentFloor = nil
	}
	if input.NoCooldown != nil {
		account.NoCooldown = *input.NoCooldown
	}
	if input.SetAvailableWindow {
		sched := accounts.AvailabilitySchedule{
			Start: account.AvailableStart, End: account.AvailableEnd,
			Timezone: account.AvailableTimezone, Days: account.AvailableDays,
		}
		if input.AvailableStart != nil {
			sched.Start = *input.AvailableStart
		}
		if input.AvailableEnd != nil {
			sched.End = *input.AvailableEnd
		}
		if input.AvailableTimezone != nil {
			sched.Timezone = *input.AvailableTimezone
		}
		if input.AvailableDays != nil {
			sched.Days = *input.AvailableDays
		}
		sched, err = accounts.NormalizeAvailabilitySchedule(sched)
		if err != nil {
			return err
		}
		account.AvailableStart = sched.Start
		account.AvailableEnd = sched.End
		account.AvailableTimezone = sched.Timezone
		account.AvailableDays = sched.Days
	}
	if input.WorkBuddyAutoCheckin != nil {
		account.WorkBuddyAutoCheckin = *input.WorkBuddyAutoCheckin
		if account.Provider == "workbuddy" {
			account.AutoCheckin = *input.WorkBuddyAutoCheckin
		}
	}
	if input.WorkBuddyCheckinTime != nil {
		account.WorkBuddyCheckinTime, err = s.resolveWorkBuddyCheckinTime(ctx, *input.WorkBuddyCheckinTime)
		if err != nil {
			return err
		}
		if account.Provider == "workbuddy" {
			account.CheckinTime = strings.TrimSpace(*input.WorkBuddyCheckinTime)
		}
	}
	if input.AutoCheckin != nil {
		account.AutoCheckin = *input.AutoCheckin
	}
	if input.CheckinTime != nil {
		account.CheckinTime = strings.TrimSpace(*input.CheckinTime)
	}
	checkinForValidation := account.CheckinTime
	if hasPolicy {
		checkinForValidation = policy.CheckinTime
	}
	if err := accounts.ValidateCheckinSettings(account.Provider, account.ProviderRegion, account.AutoCheckin, checkinForValidation); err != nil {
		return err
	}
	if account.Provider == "workbuddy" {
		account.WorkBuddyAutoCheckin = account.AutoCheckin
		if !hasPolicy {
			account.WorkBuddyCheckinTime, err = accounts.ResolveCheckinTime(ctx, s, account)
			if err != nil {
				return err
			}
		}
	}
	if input.SetModelRouting {
		account.EnabledModels = accounts.NormalizeEnabledModels(input.EnabledModels)
	}
	if input.ProxyURL != nil {
		proxyURL := proxy.Preserve(account.ProxyURL, *input.ProxyURL)
		if err := validateAccountProxy(account.Provider, account.ProviderRegion, proxyURL); err != nil {
			return err
		}
		account.ProxyURL = proxyURL
	}
	account.UpdatedAt = time.Now().UTC()
	var result sql.Result
	if hasPolicy {
		// Leave provider-owned columns inert, except proxy_url. That column is
		// the account override; an empty value inherits the policy at read time.
		result, err = s.db.ExecContext(ctx, `
	UPDATE accounts SET name = ?, enabled = ?, max_inflight = ?, priority = ?, workbuddy_auto_checkin = ?, proxy_url = ?, updated_at = ?, auto_checkin = ?, no_cooldown = ?,
	                    available_start = ?, available_end = ?, available_timezone = ?, available_days = ?
	WHERE id = ?`, account.Name, account.Enabled, account.MaxInFlight, account.Priority,
			account.WorkBuddyAutoCheckin, account.ProxyURL, formatTime(account.UpdatedAt), account.AutoCheckin, account.NoCooldown,
			account.AvailableStart, account.AvailableEnd, account.AvailableTimezone, account.AvailableDays, account.ID)
	} else {
		result, err = s.db.ExecContext(ctx, `
	UPDATE accounts SET name = ?, enabled = ?, max_inflight = ?, priority = ?, credit_floor = ?, percent_floor = ?, drop_system_prompt = ?,
	                    workbuddy_auto_checkin = ?, workbuddy_checkin_time = ?, proxy_url = ?, updated_at = ?, auto_checkin = ?, checkin_time = ?, no_cooldown = ?,
	                    available_start = ?, available_end = ?, available_timezone = ?, available_days = ?
	WHERE id = ?`, account.Name, account.Enabled, account.MaxInFlight, account.Priority, account.CreditFloor, account.PercentFloor, 0,
			account.WorkBuddyAutoCheckin, account.WorkBuddyCheckinTime, account.ProxyURL, formatTime(account.UpdatedAt), account.AutoCheckin, account.CheckinTime, account.NoCooldown,
			account.AvailableStart, account.AvailableEnd, account.AvailableTimezone, account.AvailableDays, account.ID)
	}
	if err != nil {
		return fmt.Errorf("update account: %w", err)
	}
	changed, _ := result.RowsAffected()
	if changed == 0 {
		return accounts.ErrAccountNotFound
	}
	if input.SetModelRouting {
		if err := s.saveAccountRouting(ctx, account.ID, account.EnabledModels); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) loadAccountRouting(ctx context.Context, account *accounts.Account) error {
	if account == nil || account.ID == "" {
		return nil
	}
	modelRows, err := s.db.QueryContext(ctx, `SELECT model_id FROM account_enabled_models WHERE account_id = ? ORDER BY model_id`, account.ID)
	if err != nil {
		return fmt.Errorf("load enabled models: %w", err)
	}
	defer modelRows.Close()
	var enabled []string
	for modelRows.Next() {
		var modelID string
		if err := modelRows.Scan(&modelID); err != nil {
			return fmt.Errorf("scan enabled model: %w", err)
		}
		enabled = append(enabled, modelID)
	}
	if err := modelRows.Err(); err != nil {
		return err
	}
	account.EnabledModels = enabled
	account.ModelsRestricted = len(enabled) > 0
	return nil
}

func (s *Store) loadAccountRoutingList(ctx context.Context, list []accounts.Account) error {
	if len(list) == 0 {
		return nil
	}
	ids := make([]string, 0, len(list))
	for i := range list {
		if list[i].ID != "" {
			ids = append(ids, list[i].ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	// One chunked query instead of one SELECT per account: the account list is
	// reloaded on Manager start, /api/accounts and every provider-settings read.
	enabled := make(map[string][]string, len(ids))
	const chunk = 400
	for start := 0; start < len(ids); start += chunk {
		end := start + chunk
		if end > len(ids) {
			end = len(ids)
		}
		args := make([]any, 0, end-start)
		for _, id := range ids[start:end] {
			args = append(args, id)
		}
		query := `SELECT account_id, model_id FROM account_enabled_models WHERE account_id IN (?` +
			strings.Repeat(",?", end-start-1) + `) ORDER BY account_id, model_id`
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("load enabled models: %w", err)
		}
		for rows.Next() {
			var accountID, modelID string
			if err := rows.Scan(&accountID, &modelID); err != nil {
				rows.Close()
				return fmt.Errorf("scan enabled model: %w", err)
			}
			enabled[accountID] = append(enabled[accountID], modelID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	for i := range list {
		models := enabled[list[i].ID]
		list[i].EnabledModels = models
		list[i].ModelsRestricted = len(models) > 0
	}
	return nil
}

func (s *Store) saveAccountRouting(ctx context.Context, accountID string, enabled []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM account_enabled_models WHERE account_id = ?`, accountID); err != nil {
		return fmt.Errorf("clear enabled models: %w", err)
	}
	for _, modelID := range enabled {
		if _, err := tx.ExecContext(ctx, `INSERT INTO account_enabled_models (account_id, model_id) VALUES (?, ?)`, accountID, modelID); err != nil {
			return fmt.Errorf("save enabled model: %w", err)
		}
	}
	return tx.Commit()
}

func (s *Store) WorkBuddyCheckinTimeDefault(ctx context.Context) string {
	value, ok, err := s.GetSecret(ctx, accounts.WorkBuddyCheckinTimeSecret)
	if err != nil || !ok {
		return accounts.DefaultWorkBuddyCheckinTime
	}
	normalized, err := accounts.NormalizeWorkBuddyCheckinTime(value)
	if err != nil {
		return accounts.DefaultWorkBuddyCheckinTime
	}
	return normalized
}

func (s *Store) resolveWorkBuddyCheckinTime(ctx context.Context, value string) (string, error) {
	return accounts.ResolveWorkBuddyCheckinTime(value, s.WorkBuddyCheckinTimeDefault(ctx))
}

func (s *Store) Delete(ctx context.Context, id string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM accounts WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return fmt.Errorf("delete account: %w", err)
	}
	changed, _ := result.RowsAffected()
	if changed == 0 {
		return accounts.ErrAccountNotFound
	}
	return nil
}

func (s *Store) SetModelContext(ctx context.Context, modelID string, contextLength int) error {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return fmt.Errorf("model id required")
	}
	if err := accounts.ValidateModelContextLength(contextLength); err != nil {
		return err
	}
	if contextLength == 0 {
		_, err := s.db.ExecContext(ctx, `DELETE FROM model_settings WHERE model_id = ?`, modelID)
		if err != nil {
			return fmt.Errorf("delete model context: %w", err)
		}
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO model_settings (model_id, context_length, updated_at) VALUES (?, ?, ?)
ON CONFLICT(model_id) DO UPDATE SET context_length=excluded.context_length, updated_at=excluded.updated_at`,
		modelID, contextLength, formatTime(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("save model context: %w", err)
	}
	return nil
}

func (s *Store) GetModelContext(ctx context.Context, modelID string) (int, bool, error) {
	var contextLength int
	err := s.db.QueryRowContext(ctx, `SELECT context_length FROM model_settings WHERE model_id = ?`, strings.TrimSpace(modelID)).Scan(&contextLength)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("get model context: %w", err)
	}
	return contextLength, true, nil
}

func (s *Store) ListModelContexts(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT model_id, context_length FROM model_settings`)
	if err != nil {
		return nil, fmt.Errorf("list model contexts: %w", err)
	}
	defer rows.Close()
	result := make(map[string]int)
	for rows.Next() {
		var modelID string
		var contextLength int
		if err := rows.Scan(&modelID, &contextLength); err != nil {
			return nil, fmt.Errorf("scan model context: %w", err)
		}
		result[modelID] = contextLength
	}
	return result, rows.Err()
}

func providerModelKey(provider, modelID string) (string, string, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	modelID = strings.TrimSpace(modelID)
	if provider == "" || modelID == "" {
		return "", "", fmt.Errorf("provider and model id required")
	}
	return provider, modelID, nil
}

func (s *Store) SetProviderModelSetting(ctx context.Context, provider, modelID string, setting accounts.ProviderModelSetting) error {
	provider, modelID, err := providerModelKey(provider, modelID)
	if err != nil {
		return err
	}
	setting.ReasoningEffort = strings.ToLower(strings.TrimSpace(setting.ReasoningEffort))
	if !setting.MaxMode && setting.ReasoningEffort == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM provider_model_settings WHERE provider = ? AND model_id = ?`, provider, modelID)
		if err != nil {
			return fmt.Errorf("delete provider model setting: %w", err)
		}
		return nil
	}
	maxMode := 0
	if setting.MaxMode {
		maxMode = 1
	}
	_, err = s.db.ExecContext(ctx, `
	INSERT INTO provider_model_settings (provider, model_id, max_mode, reasoning_effort, updated_at) VALUES (?, ?, ?, ?, ?)
	ON CONFLICT(provider, model_id) DO UPDATE SET max_mode=excluded.max_mode, reasoning_effort=excluded.reasoning_effort, updated_at=excluded.updated_at`,
		provider, modelID, maxMode, setting.ReasoningEffort, formatTime(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("save provider model setting: %w", err)
	}
	return nil
}

func (s *Store) GetProviderModelSetting(ctx context.Context, provider, modelID string) (accounts.ProviderModelSetting, error) {
	provider, modelID, err := providerModelKey(provider, modelID)
	if err != nil {
		return accounts.ProviderModelSetting{}, err
	}
	var maxMode int
	var effort string
	err = s.db.QueryRowContext(ctx, `SELECT max_mode, reasoning_effort FROM provider_model_settings WHERE provider = ? AND model_id = ?`, provider, modelID).Scan(&maxMode, &effort)
	if errors.Is(err, sql.ErrNoRows) {
		return accounts.ProviderModelSetting{}, nil
	}
	if err != nil {
		return accounts.ProviderModelSetting{}, fmt.Errorf("get provider model setting: %w", err)
	}
	return accounts.ProviderModelSetting{MaxMode: maxMode != 0, ReasoningEffort: strings.TrimSpace(effort)}, nil
}

func (s *Store) SetProviderModelMaxMode(ctx context.Context, provider, modelID string, maxMode bool) error {
	setting, err := s.GetProviderModelSetting(ctx, provider, modelID)
	if err != nil {
		return err
	}
	setting.MaxMode = maxMode
	return s.SetProviderModelSetting(ctx, provider, modelID, setting)
}

func (s *Store) GetProviderModelMaxMode(ctx context.Context, provider, modelID string) (bool, error) {
	setting, err := s.GetProviderModelSetting(ctx, provider, modelID)
	if err != nil {
		return false, err
	}
	return setting.MaxMode, nil
}

func (s *Store) ListProviderModelMaxModes(ctx context.Context, provider string) (map[string]bool, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		return nil, fmt.Errorf("provider required")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT model_id, max_mode FROM provider_model_settings WHERE provider = ?`, provider)
	if err != nil {
		return nil, fmt.Errorf("list provider model settings: %w", err)
	}
	defer rows.Close()
	result := make(map[string]bool)
	for rows.Next() {
		var modelID string
		var maxMode int
		if err := rows.Scan(&modelID, &maxMode); err != nil {
			return nil, fmt.Errorf("scan provider model setting: %w", err)
		}
		result[modelID] = maxMode != 0
	}
	return result, rows.Err()
}

func (s *Store) GetSecret(ctx context.Context, name string) (string, bool, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", false, fmt.Errorf("secret name required")
	}
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM app_secrets WHERE name = ?`, name).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("get secret: %w", err)
	}
	plaintext, err := s.openSecretString(appSecretPurpose(name), value)
	if err != nil {
		return "", false, fmt.Errorf("decrypt secret %q: %w", name, err)
	}
	return plaintext, true, nil
}

func (s *Store) SetSecret(ctx context.Context, name, value string) error {
	name = strings.TrimSpace(name)
	value = strings.TrimSpace(value)
	if name == "" {
		return fmt.Errorf("secret name required")
	}
	if value == "" {
		return fmt.Errorf("secret value required")
	}
	sealed, err := s.sealSecretString(appSecretPurpose(name), value)
	if err != nil {
		return fmt.Errorf("encrypt secret %q: %w", name, err)
	}
	now := formatTime(time.Now().UTC())
	_, err = s.db.ExecContext(ctx, `
INSERT INTO app_secrets (name, value, created_at, updated_at) VALUES (?, ?, ?, ?)
ON CONFLICT(name) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
		name, sealed, now, now)
	if err != nil {
		return fmt.Errorf("save secret: %w", err)
	}
	if name == accounts.ProviderPolicySecret {
		s.invalidateProviderPolicyCache()
	}
	return nil
}

// SetSecretOrEmpty stores a secret, allowing an explicitly empty value to
// persist. Use it when "cleared" is a meaningful state that must be
// distinguished from "never configured" (for example the global proxy, where
// an absent row triggers first-run bootstrap from the environment).
func (s *Store) SetSecretOrEmpty(ctx context.Context, name, value string) error {
	name = strings.TrimSpace(name)
	value = strings.TrimSpace(value)
	if name == "" {
		return fmt.Errorf("secret name required")
	}
	sealed, err := s.sealSecretString(appSecretPurpose(name), value)
	if err != nil {
		return fmt.Errorf("encrypt secret %q: %w", name, err)
	}
	now := formatTime(time.Now().UTC())
	_, err = s.db.ExecContext(ctx, `
INSERT INTO app_secrets (name, value, created_at, updated_at) VALUES (?, ?, ?, ?)
ON CONFLICT(name) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
		name, sealed, now, now)
	if err != nil {
		return fmt.Errorf("save secret: %w", err)
	}
	if name == accounts.ProviderPolicySecret {
		s.invalidateProviderPolicyCache()
	}
	return nil
}

func (s *Store) DeleteSecret(ctx context.Context, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("secret name required")
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM app_secrets WHERE name = ?`, name); err != nil {
		return fmt.Errorf("delete secret: %w", err)
	}
	if name == accounts.ProviderPolicySecret {
		s.invalidateProviderPolicyCache()
	}
	return nil
}

func (s *Store) SaveCredential(ctx context.Context, accountID, authType string, credential accounts.NativeCredential) error {
	if len(credential.UserBlob) == 0 || strings.TrimSpace(credential.MachineID) == "" {
		return fmt.Errorf("native credential requires user blob and machine id")
	}
	sealedBlob, err := s.sealSecretBytes(accountCredentialPurpose(accountID), credential.UserBlob)
	if err != nil {
		return fmt.Errorf("encrypt credential for %q: %w", accountID, err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := formatTime(time.Now().UTC())
	if _, err := tx.ExecContext(ctx, `
INSERT INTO account_credentials (account_id, user_blob, machine_id, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(account_id) DO UPDATE SET user_blob=excluded.user_blob, machine_id=excluded.machine_id, updated_at=excluded.updated_at`,
		accountID, sealedBlob, strings.TrimSpace(credential.MachineID), now); err != nil {
		return fmt.Errorf("save credential: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET auth_type = ?, updated_at = ? WHERE id = ?`, authType, now, accountID); err != nil {
		return fmt.Errorf("update credential type: %w", err)
	}
	return tx.Commit()
}

func (s *Store) LoadCredential(ctx context.Context, accountID string) (accounts.NativeCredential, error) {
	var credential accounts.NativeCredential
	var sealedBlob []byte
	err := s.db.QueryRowContext(ctx, `
SELECT user_blob, machine_id FROM account_credentials WHERE account_id = ?`, accountID).
		Scan(&sealedBlob, &credential.MachineID)
	if errors.Is(err, sql.ErrNoRows) {
		return accounts.NativeCredential{}, accounts.ErrAccountNotFound
	}
	if err != nil {
		return accounts.NativeCredential{}, fmt.Errorf("load credential: %w", err)
	}
	plaintext, err := s.openSecretBytes(accountCredentialPurpose(accountID), sealedBlob)
	if err != nil {
		return accounts.NativeCredential{}, fmt.Errorf("decrypt credential for %q: %w", accountID, err)
	}
	credential.UserBlob = plaintext
	return credential, nil
}

func (s *Store) SaveCredentialPayload(ctx context.Context, accountID, format string, payload []byte) error {
	if len(payload) == 0 {
		return fmt.Errorf("credential payload required")
	}
	account, err := s.Get(ctx, accountID)
	if err != nil {
		return err
	}
	if err := providers.ValidateCredentialFormat(account.Provider, format); err != nil {
		return err
	}
	sealedPayload, err := s.sealSecretBytes(credentialPayloadPurpose(accountID, format), payload)
	if err != nil {
		return fmt.Errorf("encrypt credential payload for %q: %w", accountID, err)
	}
	now := formatTime(time.Now().UTC())
	_, err = s.db.ExecContext(ctx, `
INSERT INTO account_credential_payloads (account_id, format, payload, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(account_id, format) DO UPDATE SET payload=excluded.payload, updated_at=excluded.updated_at`,
		accountID, format, sealedPayload, now)
	if err != nil {
		return fmt.Errorf("save credential payload: %w", err)
	}
	return nil
}

// SetCredentialAuthType records the credential kind (e.g. "pat" / "oauth")
// without touching the stored blob. SaveCredentialPayload writes a PAT but
// historically left auth_type at its create-time default, so a PAT account
// showed as "none" on the card (hiding export, blanking the type filter). Login
// calls this after a successful PAT import to keep the account metadata honest.
func (s *Store) SetCredentialAuthType(ctx context.Context, accountID, authType string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE accounts SET auth_type = ?, updated_at = ? WHERE id = ?`,
		strings.TrimSpace(authType), formatTime(time.Now().UTC()), strings.TrimSpace(accountID))
	if err != nil {
		return fmt.Errorf("update credential type: %w", err)
	}
	changed, _ := result.RowsAffected()
	if changed == 0 {
		return accounts.ErrAccountNotFound
	}
	return nil
}

// LoadCredentialPayload returns the account's current credential payload.
// The schema permits one payload per format, but this compatibility interface
// has no format selector. Callers therefore receive the most recently updated
// row, with format as a deterministic tie-breaker. A future caller that needs
// to address a non-current format directly should use a format-specific loader.
func (s *Store) LoadCredentialPayload(ctx context.Context, accountID string) (string, []byte, error) {
	var format string
	var sealedPayload []byte
	err := s.db.QueryRowContext(ctx, `
SELECT format, payload FROM account_credential_payloads
WHERE account_id = ?
ORDER BY updated_at DESC, format ASC
LIMIT 1`, accountID).
		Scan(&format, &sealedPayload)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, accounts.ErrAccountNotFound
	}
	if err != nil {
		return "", nil, fmt.Errorf("load credential payload: %w", err)
	}
	payload, err := s.openSecretBytes(credentialPayloadPurpose(accountID, format), sealedPayload)
	if err != nil {
		return "", nil, fmt.Errorf("decrypt credential payload for %q: %w", accountID, err)
	}
	return format, payload, nil
}

// SealAPIKeySecret encrypts a console API-key secret with the store's
// external keyring under the dedicated API-key purpose. A store opened without
// a keyring keeps the legacy plaintext behavior for tests and tools; production
// startup uses OpenStoreWithSecrets so this method never persists plaintext.
func (s *Store) SealAPIKeySecret(plaintext string) (string, error) {
	if s == nil {
		return "", fmt.Errorf("sqlite store unavailable")
	}
	sealed, err := s.sealSecretString(secretPurposeAPIKey, plaintext)
	if err != nil {
		return "", fmt.Errorf("seal API key secret: %w", err)
	}
	return sealed, nil
}

// OpenAPIKeySecret decrypts a console API-key secret sealed by
// SealAPIKeySecret. With a configured keyring it fails closed on plaintext,
// corrupt ciphertext, or a key that does not match the envelope.
func (s *Store) OpenAPIKeySecret(ciphertext string) (string, error) {
	if s == nil {
		return "", fmt.Errorf("sqlite store unavailable")
	}
	plaintext, err := s.openSecretString(secretPurposeAPIKey, ciphertext)
	if err != nil {
		return "", fmt.Errorf("open API key secret: %w", err)
	}
	return plaintext, nil
}

func (s *Store) SaveQuota(ctx context.Context, id string, quota *accounts.QuotaSnapshot) error {
	if quota == nil {
		return nil
	}
	payload, err := json.Marshal(quota)
	if err != nil {
		return fmt.Errorf("marshal quota: %w", err)
	}
	status := "ready"
	if quota.Exceeded {
		status = "quota_exhausted"
	}
	result, err := s.db.ExecContext(ctx, `
UPDATE accounts SET quota_json = ?, status = CASE
  WHEN ? = 'quota_exhausted' THEN 'quota_exhausted'
  WHEN status = 'quota_exhausted' THEN 'ready'
  ELSE status
END, updated_at = ?
WHERE id = ?`, string(payload), status, formatTime(time.Now().UTC()), id)
	if err != nil {
		return fmt.Errorf("save quota: %w", err)
	}
	changed, _ := result.RowsAffected()
	if changed == 0 {
		return accounts.ErrAccountNotFound
	}
	return nil
}

// ObserveHealth updates the probe-derived fields (remote_uid, last_error,
// last_error_kind) but leaves the account's status column untouched. It is used
// by the detached refresh path for a disabled account: probing must not promote
// a deliberately disabled account to ready/login_required/error, and there is no
// pool item to carry that state anyway. A status left over from when the account
// was active is reset to "offline" so a stale "ready" cannot contradict the
// disabled flag on the card.
func (s *Store) ObserveHealth(ctx context.Context, id, remoteUID, lastError, lastKind string) error {
	result, err := s.db.ExecContext(ctx, `
UPDATE accounts SET remote_uid = ?, status = CASE
  WHEN status IN ('ready', 'error', 'login_required', 'cooling') THEN 'offline'
  ELSE status
END, last_error = ?, last_error_kind = ?, updated_at = ?
WHERE id = ?`, remoteUID, lastError, lastKind, formatTime(time.Now().UTC()), id)
	if err != nil {
		return fmt.Errorf("observe account health: %w", err)
	}
	changed, _ := result.RowsAffected()
	if changed == 0 {
		return accounts.ErrAccountNotFound
	}
	return nil
}

func (s *Store) Observe(ctx context.Context, id, remoteUID, status, lastError, lastKind string) error {
	result, err := s.db.ExecContext(ctx, `
UPDATE accounts SET remote_uid = ?, status = CASE
  WHEN accounts.status = 'quota_exhausted' AND ? = 'ready' THEN accounts.status
  ELSE ?
END, last_error = ?, last_error_kind = ?, updated_at = ?
WHERE id = ?`, remoteUID, status, status, lastError, lastKind, formatTime(time.Now().UTC()), id)
	if err != nil {
		return fmt.Errorf("observe account: %w", err)
	}
	changed, _ := result.RowsAffected()
	if changed == 0 {
		return accounts.ErrAccountNotFound
	}
	return nil
}

func newCheckinRecordID() string {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Sprintf("checkin_%d", time.Now().UnixNano())
	}
	return "checkin_" + hex.EncodeToString(raw)
}

// RecordCheckin keeps the legacy signature. It only writes last_checkin_at for
// confirmed success (the historical callers' contract); every other status is
// stored as a claim attempt without fabricating a claim timestamp.
func (s *Store) RecordCheckin(ctx context.Context, id, status, msg string, at time.Time) error {
	status = strings.TrimSpace(status)
	if status == "" {
		status = "success"
	}
	return s.RecordCheckinWithContract(ctx, id, accounts.CheckinContractRecord{
		Status:            status,
		Message:           msg,
		At:                at,
		CanWriteClaimTime: status == "success",
	})
}

// RecordCheckinWithContract persists one check-in claim with provider-neutral
// contract evidence. Only a verified success/already contract with
// CanWriteClaimTime() updates accounts.last_checkin_at; error, pending,
// pending_verification and status-only observations never move claim time.
func (s *Store) RecordCheckinWithContract(ctx context.Context, id string, record accounts.CheckinContractRecord) error {
	if record.At.IsZero() {
		record.At = time.Now().UTC()
	} else {
		record.At = record.At.UTC()
	}
	accountID := strings.TrimSpace(id)
	status := strings.TrimSpace(record.Status)
	if status == "" {
		status = "error"
		record.FailureReason = func() string {
			if s := strings.TrimSpace(record.FailureReason); s != "" {
				return s
			}
			return "missing checkin status"
		}()
	}
	message := strings.TrimSpace(record.Message)
	source := strings.TrimSpace(record.Source)
	if source == "" {
		source = "local"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin record checkin: %w", err)
	}
	defer tx.Rollback()
	now := formatTime(time.Now().UTC())
	claimTime := ""
	if record.CanWriteClaimTime {
		if strings.TrimSpace(record.VerifiedAt) != "" {
			claimTime = strings.TrimSpace(record.VerifiedAt)
		} else {
			claimTime = formatTime(record.At)
		}
	}
	query := `
UPDATE accounts SET last_checkin_msg = ?, last_checkin_status = ?,
       last_checkin_source = ?, last_checkin_synced_at = ?, updated_at = ?`
	args := []any{message, status, source, now, now}
	if claimTime != "" {
		query += `, last_checkin_at = ?`
		args = append(args, claimTime)
	}
	query += ` WHERE id = ?`
	args = append(args, accountID)
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("record checkin: %w", err)
	}
	changed, _ := result.RowsAffected()
	if changed == 0 {
		return accounts.ErrAccountNotFound
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO checkin_records (
  id, account_id, status, message, created_at, provider_request_id, reward, verified_at, failure_reason
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		newCheckinRecordID(), accountID, status, message, formatTime(record.At),
		strings.TrimSpace(record.ProviderRequestID), nullableFloat(record.Reward),
		strings.TrimSpace(record.VerifiedAt), strings.TrimSpace(record.FailureReason)); err != nil {
		return fmt.Errorf("insert checkin record: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit checkin record: %w", err)
	}
	return nil
}

func (s *Store) RecordCheckinStatus(ctx context.Context, id string, update accounts.CheckinStatusUpdate) error {
	accountID := strings.TrimSpace(id)
	if accountID == "" {
		return accounts.ErrAccountNotFound
	}
	if update.SyncedAt.IsZero() {
		update.SyncedAt = time.Now().UTC()
	}
	status := strings.TrimSpace(update.Status)
	if status == "" {
		status = "unknown"
	}
	source := strings.TrimSpace(update.Source)
	if source == "" {
		source = "upstream"
	}
	setCheckinAt := "last_checkin_at"
	if strings.TrimSpace(update.CheckinAt) == "" {
		setCheckinAt = ""
	}
	// One statement keeps a status read from touching the checkin_records
	// history: verification is not a new attempt.
	query := `
UPDATE accounts SET last_checkin_status = ?, last_checkin_msg = ?, last_checkin_source = ?,
       last_checkin_synced_at = ?, updated_at = ?`
	args := []any{status, strings.TrimSpace(update.Message), source, formatTime(update.SyncedAt), formatTime(time.Now().UTC())}
	if setCheckinAt != "" {
		query += ", last_checkin_at = ?"
		args = append(args, strings.TrimSpace(update.CheckinAt))
	}
	if auto := strings.TrimSpace(update.AutoTime); auto != "" {
		query += ", checkin_auto_time = ?"
		args = append(args, auto)
	}
	query += " WHERE id = ?"
	args = append(args, accountID)
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("record checkin status: %w", err)
	}
	changed, _ := result.RowsAffected()
	if changed == 0 {
		return accounts.ErrAccountNotFound
	}
	return nil
}

func (s *Store) ListCheckinRecords(ctx context.Context, accountID string, limit int) ([]accounts.CheckinRecord, error) {
	if _, err := s.Get(ctx, accountID); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, account_id, status, message, created_at, provider_request_id, reward, verified_at, failure_reason
FROM checkin_records WHERE account_id = ?
ORDER BY created_at DESC, id DESC LIMIT ?`, strings.TrimSpace(accountID), limit)
	if err != nil {
		return nil, fmt.Errorf("list checkin records: %w", err)
	}
	defer rows.Close()
	records := make([]accounts.CheckinRecord, 0)
	for rows.Next() {
		var record accounts.CheckinRecord
		var created string
		var reward sql.NullFloat64
		if err := rows.Scan(&record.ID, &record.AccountID, &record.Status, &record.Message, &created,
			&record.ProviderRequestID, &reward, &record.VerifiedAt, &record.FailureReason); err != nil {
			return nil, fmt.Errorf("scan checkin record: %w", err)
		}
		record.CreatedAt = parseTime(created)
		if reward.Valid {
			value := reward.Float64
			record.Reward = &value
		}
		records = append(records, record)
	}
	return records, rows.Err()
}

// canonicalCooldownModel normalizes a model key for storage. Unlike
// accounts.CanonicalModelID it leaves the empty key alone: "" is a real primary-key
// value meaning "account-wide", and accounts.CanonicalModelID would rewrite it to
// "auto", collapsing the account row into the model namespace.
func canonicalCooldownModel(model string) string {
	if strings.TrimSpace(model) == "" {
		return ""
	}
	return accounts.CanonicalModelID(model)
}

// SaveCooldowns replaces the persisted cooldown set for one account. Rows
// whose deadline already passed are dropped instead of being written, so a
// long-lived process cannot accumulate expired entries.
func (s *Store) SaveCooldowns(ctx context.Context, accountID string, rows []accounts.CooldownRow) error {
	if accountID == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin cooldown save: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM account_cooldowns WHERE account_id = ?`, accountID); err != nil {
		return fmt.Errorf("clear cooldowns: %w", err)
	}
	now := time.Now().UTC()
	for _, row := range rows {
		if row.DownUntil.IsZero() || !now.Before(row.DownUntil) {
			continue
		}
		source := accounts.NormalizeCooldownSource(row.Source)
		if _, err := tx.ExecContext(ctx, `
INSERT INTO account_cooldowns (account_id, model, source, down_until, backoff_level, kind, message, model_kind, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(account_id, model, source) DO UPDATE SET
  down_until = excluded.down_until,
  backoff_level = excluded.backoff_level,
  kind = excluded.kind,
  message = excluded.message,
  model_kind = excluded.model_kind,
  updated_at = excluded.updated_at`,
			accountID, canonicalCooldownModel(row.Model), source, formatTime(row.DownUntil), clampBackoffLevel(row.BackoffLevel),
			row.Kind, row.Message, row.ModelKind, formatTime(now)); err != nil {
			return fmt.Errorf("save cooldown: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM account_cooldowns WHERE account_id = ? AND down_until <= ?`,
		accountID, formatTime(now)); err != nil {
		return fmt.Errorf("prune cooldowns: %w", err)
	}
	return tx.Commit()
}

// LoadCooldowns returns every cooldown whose deadline is still in the future.
// Expired rows are pruned in the same statement so repeated restarts do not
// re-read stale entries.
func (s *Store) LoadCooldowns(ctx context.Context) ([]accounts.CooldownRow, error) {
	now := formatTime(time.Now().UTC())
	if _, err := s.db.ExecContext(ctx, `DELETE FROM account_cooldowns WHERE down_until <= ?`, now); err != nil {
		return nil, fmt.Errorf("prune expired cooldowns: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT account_id, model, source, down_until, backoff_level, kind, message, model_kind
FROM account_cooldowns WHERE down_until > ? ORDER BY account_id, model, source`, now)
	if err != nil {
		return nil, fmt.Errorf("load cooldowns: %w", err)
	}
	defer rows.Close()
	var out []accounts.CooldownRow
	for rows.Next() {
		var row accounts.CooldownRow
		var until, model, source string
		if err := rows.Scan(&row.AccountID, &model, &source, &until, &row.BackoffLevel, &row.Kind, &row.Message, &row.ModelKind); err != nil {
			return nil, fmt.Errorf("scan cooldown: %w", err)
		}
		row.DownUntil = parseTime(until)
		row.Model = canonicalCooldownModel(model)
		row.Source = accounts.NormalizeCooldownSource(source)
		out = append(out, row)
	}
	return out, rows.Err()
}

func (s *Store) RecordPoolState(ctx context.Context, state accounts.PoolState) error {
	var cooldown any
	if !state.DownUntil.IsZero() && time.Now().Before(state.DownUntil) {
		cooldown = formatTime(state.DownUntil)
	}
	status := "ready"
	if state.LastErrorKind == accounts.KindAuth {
		status = "login_required"
	} else if cooldown != nil {
		status = "cooling"
	}
	_, err := s.db.ExecContext(ctx, `
	UPDATE accounts SET status = ?, last_error = ?, last_error_kind = ?, cooldown_until = ?, updated_at = ?
	WHERE id = ?`, status, state.LastError, state.LastErrorKind, cooldown, formatTime(time.Now().UTC()), state.ID)
	if err != nil {
		return fmt.Errorf("record pool state: %w", err)
	}
	return nil
}

const backoffMaxLevel = 8

func clampBackoffLevel(level int) int {
	if level < 0 {
		return 0
	}
	if level > backoffMaxLevel {
		return backoffMaxLevel
	}
	return level
}
