package console

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConsoleAccountBodiesAreBounded(t *testing.T) {
	oversized := strings.Repeat("x", maxConsoleBodyBytes+1)
	cases := []struct {
		name   string
		path   string
		method string
	}{
		{"import", "/api/accounts/import", http.MethodPost},
		{"bundle import", "/api/accounts/import/bundle", http.MethodPost},
		{"account action", "/api/accounts/acc_1/worker", http.MethodPost},
		{"login action", "/api/accounts/acc_1/login/device", http.MethodPost},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(oversized))
			rec := httptest.NewRecorder()
			h := &Handler{}
			switch tc.name {
			case "import":
				h.HandleAccountImport(rec, req)
			case "bundle import":
				h.HandleAccountBundleImport(rec, req)
			default:
				h.HandleAccountByID(rec, req)
			}
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("status = %d, want 413; body=%s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "request_body_too_large") {
				t.Fatalf("body = %s", rec.Body.String())
			}
		})
	}
}
