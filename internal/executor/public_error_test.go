package executor

import (
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestPublicErrorMessageDoesNotRelayUpstreamBody(t *testing.T) {
	const marker = "SENSITIVE_MARKER_123"
	classified := ClassifyError(&providers.Error{
		Kind:    accounts.KindUnavailable,
		Status:  502,
		Message: "workbuddy rejected: " + marker + " Authorization: Bearer abcdefghijklmnop",
	})
	public := PublicErrorMessage(classified)
	if strings.Contains(public, marker) {
		t.Fatalf("upstream body leaked to the public message: %q", public)
	}
	if strings.Contains(public, "Bearer") {
		t.Fatalf("credential shape leaked to the public message: %q", public)
	}
	if public != "upstream service error" {
		t.Fatalf("public message = %q", public)
	}
}

func TestRedactSensitiveCleansValidationText(t *testing.T) {
	message := RedactSensitive("bad key sk-abcdefghijklmnopqrstuvw and url https://x.test/?token=secretvalue")
	if strings.Contains(message, "sk-abcdefghijklmnopqrstuvw") || strings.Contains(message, "secretvalue") {
		t.Fatalf("redaction missed a credential: %q", message)
	}
}
