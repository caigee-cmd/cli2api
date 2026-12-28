package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/app"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/config"
	"github.com/caigee-cmd/cli2api/internal/endpoint"
	"github.com/caigee-cmd/cli2api/internal/executor"
	applogs "github.com/caigee-cmd/cli2api/internal/logs"
	sqlstore "github.com/caigee-cmd/cli2api/internal/store"
)

// These regressions drive real loopback HTTP requests (httptest server plus a
// real http.Client) through the assembled gateway, console and server routes.
// They cover what the store-level privacy tests cannot: that the default
// request pipeline and the default console access control do not widen what
// reaches SQLite, a backup, or another identity.

const (
	privacyPromptSentinel   = "PRIVACY_PROMPT_SENTINEL_9f2c1d4e"
	privacyResponseSentinel = "PRIVACY_RESPONSE_SENTINEL_4b7e11aa"
	privacyKeySecret        = "sk-privacy-SENTINELCRED-abcdef0123456789"
	privacyConsoleKey       = "console-SENTINLECONSOLE-9876543210"
	privacyOtherKeySecret   = "sk-privacy-OTHERCRED-zyxwvu9876543210"
)

// privacyForbiddenMarkers are the substrings that must never reach the request
// log, the SQLite files, or a backup. The API-key prefix format keeps only the
// first 8 and last 4 characters of a secret, so the middle segments below are
// the part a plaintext credential leak would expose.
func privacyForbiddenMarkers() []string {
	return []string{
		privacyPromptSentinel,
		privacyResponseSentinel,
		privacyKeySecret,
		privacyConsoleKey,
		"SENTINELCRED",
		"SENTINLECONSOLE",
	}
}

type privacyHarness struct {
	server  *Server
	store   *sqlstore.Store
	dbPath  string
	baseURL string
}

func newPrivacyHarness(t *testing.T) *privacyHarness {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"`+privacyResponseSentinel+`"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`)
	}))
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "account-a", URL: upstream.URL, Provider: "qoder", Region: "global", Runtime: "child_process"})
	chatExecutor := executor.NewChatExecutor(pool, "")
	chatExecutor.HTTPClient = upstream.Client()
	server := &Server{App: &app.App{Executor: chatExecutor, Pool: pool}}

	directory := t.TempDir()
	dbPath := filepath.Join(directory, "qoder.db")
	store, err := sqlstore.OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	server.Recorder = applogs.NewRequestRecorder(store)
	server.Auth = auth.NewVerifier(privacyConsoleKey, store)
	server.RebuildHTTP()

	loopback := httptest.NewServer(server.Handler())
	harness := &privacyHarness{
		server:  server,
		store:   store,
		dbPath:  dbPath,
		baseURL: loopback.URL,
	}
	t.Cleanup(func() {
		loopback.Close()
		server.Recorder.Close()
		_ = store.Close()
		upstream.Close()
	})
	return harness
}

func (h *privacyHarness) insertKey(t *testing.T, name, secret string) accounts.APIKey {
	t.Helper()
	stored, err := h.store.InsertAPIKey(context.Background(), accounts.StoredAPIKey{
		Name: name, Prefix: accounts.APIKeyPrefix(secret), KeyHash: accounts.HashAPIKey(secret),
		Providers: []string{"qoder"}, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	stored.Secret = secret
	return stored
}

func (h *privacyHarness) do(t *testing.T, method, path, body, secret string) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request, err := http.NewRequest(method, h.baseURL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if secret != "" {
		request.Header.Set("Authorization", "Bearer "+secret)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response, payload
}

func (h *privacyHarness) chat(t *testing.T, secret, prompt string) {
	t.Helper()
	body := `{"model":"qoder/glm-5.2","messages":[{"role":"user","content":"` + prompt + `"}]}`
	response, payload := h.do(t, http.MethodPost, endpoint.ChatCompletionsPath, body, secret)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("chat status = %d body=%s", response.StatusCode, payload)
	}
	if !bytes.Contains(payload, []byte(privacyResponseSentinel)) {
		t.Fatalf("chat response did not reach the client: %s", payload)
	}
}

func (h *privacyHarness) waitForLogs(t *testing.T, want int) accounts.RequestLogList {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last accounts.RequestLogList
	for time.Now().Before(deadline) {
		list, err := h.store.ListRequestLogs(context.Background(), accounts.RequestLogFilter{Limit: 50})
		if err == nil {
			last = list
			if list.Total >= want {
				return list
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("request logs never reached %d rows: %+v", want, last)
	return last
}

func assertNoMarkers(t *testing.T, label string, data []byte) {
	t.Helper()
	for _, marker := range privacyForbiddenMarkers() {
		if bytes.Contains(data, []byte(marker)) {
			t.Fatalf("%s contains %q", label, marker)
		}
	}
}

func TestDefaultRequestLogsAndBackupsOmitBodyAndCredentials(t *testing.T) {
	harness := newPrivacyHarness(t)
	key := harness.insertKey(t, "privacy", privacyKeySecret)

	harness.chat(t, key.Secret, privacyPromptSentinel)
	list := harness.waitForLogs(t, 1)
	if len(list.Items) == 0 {
		t.Fatal("no request log row was written")
	}
	row := list.Items[0]
	if row.APIKeyID != key.ID {
		t.Fatalf("log api_key_id = %q, want %q", row.APIKeyID, key.ID)
	}
	if row.RequestedModel == "" || row.Status == "" {
		t.Fatalf("log row is missing metadata, so the privacy scan would be vacuous: %+v", row)
	}

	// The persisted row itself must carry metadata only.
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	assertNoMarkers(t, "request log row", encoded)

	// Every SQLite sidecar on disk, not just the queried rows.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, err := os.ReadFile(harness.dbPath + suffix)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			// Windows SQLite memory-maps -shm with byte-range locks, so an
			// open store's shm index cannot be read by another handle. It holds
			// no persisted request data; the main database and WAL are scanned.
			if runtime.GOOS == "windows" && suffix == "-shm" {
				continue
			}
			t.Fatal(err)
		}
		assertNoMarkers(t, "sqlite file "+harness.dbPath+suffix, data)
	}

	// A default backup must capture the log row and still carry no body or
	// credential material.
	backup, err := harness.store.Backup(context.Background(), filepath.Join(t.TempDir(), "backups"), 3)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := os.ReadFile(backup.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(snapshot, []byte(row.ID)) {
		t.Fatalf("backup %s did not capture the request log row", backup.Path)
	}
	assertNoMarkers(t, "backup "+backup.Path, snapshot)
}

func TestManagementRoutesEnforceConsoleKeyOnLegacyAndVersionedPaths(t *testing.T) {
	srv := New(config.Config{
		Host: "127.0.0.1", Port: 3010, ProxyAPIKey: privacyConsoleKey,
		QoderHome: t.TempDir(), DataDir: t.TempDir(), RuntimeDir: t.TempDir(),
	})
	t.Cleanup(func() { _ = srv.Close() })
	loopback := httptest.NewServer(srv.Handler())
	t.Cleanup(loopback.Close)

	named, err := srv.Control.Keys.Create(context.Background(), accounts.CreateAPIKey{
		Name: "ci", Providers: []string{"qoder"}, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	send := func(path, secret string) (*http.Response, []byte) {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, loopback.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if secret != "" {
			request.Header.Set("Authorization", "Bearer "+secret)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		payload, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response, payload
	}

	for _, base := range []string{"/api", endpoint.ConsoleAPIVersionPrefix} {
		for _, route := range []string{"/overview", "/accounts", "/logs/requests", "/system/settings"} {
			path := base + route

			anonymous, payload := send(path, "")
			if anonymous.StatusCode != http.StatusUnauthorized {
				t.Fatalf("%s without key: status = %d body=%s", path, anonymous.StatusCode, payload)
			}
			if !bytes.Contains(payload, []byte(`"code":"invalid_api_key"`)) {
				t.Fatalf("%s without key: body = %s", path, payload)
			}

			scoped, payload := send(path, named.Secret)
			if scoped.StatusCode != http.StatusForbidden {
				t.Fatalf("%s with a named key: status = %d body=%s", path, scoped.StatusCode, payload)
			}
			if !bytes.Contains(payload, []byte(`"code":"console_key_required"`)) {
				t.Fatalf("%s with a named key: body = %s", path, payload)
			}

			operator, payload := send(path, privacyConsoleKey)
			if operator.StatusCode == http.StatusUnauthorized || operator.StatusCode == http.StatusForbidden {
				t.Fatalf("%s with the console key: status = %d body=%s", path, operator.StatusCode, payload)
			}
			if got := operator.Header.Get(endpoint.ConsoleAPIVersionHeader); got != endpoint.ConsoleAPIVersion {
				t.Fatalf("%s version header = %q, want %q", path, got, endpoint.ConsoleAPIVersion)
			}
		}
	}

	unsupported, payload := send("/api/v2/overview", privacyConsoleKey)
	if unsupported.StatusCode != http.StatusBadRequest || !bytes.Contains(payload, []byte(`"code":"unsupported_api_version"`)) {
		t.Fatalf("unsupported console version: status = %d body=%s", unsupported.StatusCode, payload)
	}
}

func TestIdentitiesCannotReadEachOthersRequestData(t *testing.T) {
	harness := newPrivacyHarness(t)
	first := harness.insertKey(t, "first", privacyKeySecret)
	second := harness.insertKey(t, "second", privacyOtherKeySecret)

	harness.chat(t, first.Secret, privacyPromptSentinel)
	harness.chat(t, second.Secret, "another conversation")
	harness.waitForLogs(t, 2)

	read := func(path, secret string) accounts.RequestLogList {
		t.Helper()
		response, payload := harness.do(t, http.MethodGet, path, "", secret)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d body=%s", path, response.StatusCode, payload)
		}
		var list accounts.RequestLogList
		if err := json.Unmarshal(payload, &list); err != nil {
			t.Fatalf("%s decode: %v body=%s", path, err, payload)
		}
		return list
	}

	firstOnly := read("/api/logs/requests?api_key="+first.ID, privacyConsoleKey)
	if firstOnly.Total != 1 || len(firstOnly.Items) != 1 || firstOnly.Items[0].APIKeyID != first.ID {
		t.Fatalf("first identity filter = %+v", firstOnly)
	}
	secondOnly := read(endpoint.ConsoleAPIVersionPrefix+"/logs/requests?api_key="+second.ID, privacyConsoleKey)
	if secondOnly.Total != 1 || len(secondOnly.Items) != 1 || secondOnly.Items[0].APIKeyID != second.ID {
		t.Fatalf("second identity filter = %+v", secondOnly)
	}
	all := read("/api/logs/requests", privacyConsoleKey)
	if all.Total != 2 {
		t.Fatalf("unfiltered console view = %d rows, want 2", all.Total)
	}

	// A scoped key can never read the console log surface, on either the legacy
	// or the versioned path, so it cannot observe the other identity's rows.
	for _, path := range []string{
		"/api/logs/requests",
		endpoint.ConsoleAPIVersionPrefix + "/logs/requests",
		"/api/logs/requests/" + secondOnly.Items[0].ID,
		endpoint.ConsoleAPIVersionPrefix + "/logs/requests/" + secondOnly.Items[0].ID,
	} {
		response, payload := harness.do(t, http.MethodGet, path, "", first.Secret)
		if response.StatusCode != http.StatusForbidden {
			t.Fatalf("%s with a scoped key: status = %d body=%s", path, response.StatusCode, payload)
		}
		if !bytes.Contains(payload, []byte(`"code":"console_key_required"`)) {
			t.Fatalf("%s with a scoped key: body = %s", path, payload)
		}
	}
}
