package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/config"
)

func TestRevealAPIKeyRequiresConsoleKey(t *testing.T) {
	srv := New(config.Config{
		Host: "127.0.0.1", Port: 3010, ProxyAPIKey: "secret",
		QoderHome: t.TempDir(), DataDir: t.TempDir(),
	})
	defer srv.Close()

	created, err := srv.Control.Keys.Create(context.Background(), accounts.CreateAPIKey{Name: "ci", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if created.Secret == "" || !created.Copyable {
		t.Fatalf("created=%+v", created)
	}

	list := httptest.NewRequest(http.MethodGet, "/api/keys", nil)
	list.Header.Set("Authorization", "Bearer secret")
	listRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(listRec, list)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list=%d %s", listRec.Code, listRec.Body.String())
	}
	if strings.Contains(listRec.Body.String(), created.Secret) || !strings.Contains(listRec.Body.String(), `"copyable":true`) {
		t.Fatalf("list body=%s", listRec.Body.String())
	}

	body, _ := json.Marshal(map[string]string{"id": created.ID, "console_key": "wrong"})
	req := httptest.NewRequest(http.MethodPost, "/api/keys/reveal", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "console_key_invalid") {
		t.Fatalf("wrong console key=%d %s", rec.Code, rec.Body.String())
	}

	body, _ = json.Marshal(map[string]string{"id": created.ID, "console_key": "secret"})
	req = httptest.NewRequest(http.MethodPost, "/api/keys/reveal", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("reveal=%d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Secret != created.Secret {
		t.Fatalf("revealed=%q want=%q", out.Secret, created.Secret)
	}

	named := httptest.NewRequest(http.MethodPost, "/api/keys/reveal", bytes.NewReader(body))
	named.Header.Set("Authorization", "Bearer "+created.Secret)
	named.Header.Set("Content-Type", "application/json")
	namedRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(namedRec, named)
	if namedRec.Code != http.StatusForbidden || !strings.Contains(namedRec.Body.String(), "console_key_required") {
		t.Fatalf("named key=%d %s", namedRec.Code, namedRec.Body.String())
	}
}
