package console

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Both account endpoints read the body before touching Control. An oversized
// payload must be rejected at that boundary instead of being buffered whole.
func TestAccountBodyLimit(t *testing.T) {
	oversized := strings.Repeat("x", maxConsoleBodyBytes+1)
	cases := []struct {
		name   string
		path   string
		handle func(*Handler, http.ResponseWriter, *http.Request)
	}{
		{"import", "/api/accounts/import", (*Handler).HandleAccountImport},
		{"admin", "/api/accounts/acc-1/login/pat", (*Handler).HandleAccountByID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(oversized))
			rec := httptest.NewRecorder()
			tc.handle(&Handler{}, rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusRequestEntityTooLarge, rec.Body.String())
			}
		})
	}
}
