package gateway

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
)

func TestPublicErrorExitsDoNotRelayProviderBodies(t *testing.T) {
	const marker = "SENSITIVE_MARKER_123"
	classified := executor.Classified{
		Kind:    accounts.KindUnavailable,
		Status:  http.StatusBadGateway,
		Source:  "provider_http",
		Code:    "upstream_error",
		Message: "workbuddy rejected: " + marker + " Authorization: Bearer abcdefghijklmnop",
	}
	executionErr := executor.NewExecutionError(classified, nil)

	t.Run("http", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		WriteClassifiedErr(recorder, executionErr)
		if recorder.Code != http.StatusBadGateway {
			t.Fatalf("status = %d", recorder.Code)
		}
		if strings.Contains(recorder.Body.String(), marker) || strings.Contains(recorder.Body.String(), "Bearer") {
			t.Fatalf("HTTP error leaked provider body: %s", recorder.Body.String())
		}
		if !strings.Contains(recorder.Body.String(), "upstream service error") {
			t.Fatalf("HTTP error lost its public message: %s", recorder.Body.String())
		}
	})

	t.Run("compat sse", func(t *testing.T) {
		var output bytes.Buffer
		if err := writeStructuredStreamError(&output, executionErr); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(output.String(), marker) || strings.Contains(output.String(), "Bearer") {
			t.Fatalf("SSE error leaked provider body: %s", output.String())
		}
		if !strings.Contains(output.String(), "upstream service error") {
			t.Fatalf("SSE error lost its public message: %s", output.String())
		}
	})
}
