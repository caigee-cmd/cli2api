package update

import (
	"os"
	"strings"
	"testing"
)

func TestPlanAuditReportHasAllSevenRootCauses(t *testing.T) {
	raw, err := os.ReadFile("../../docs/audit-report.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, marker := range []string{
		"准入", "凭据", "状态", "请求生命周期", "可靠性", "协议", "updater",
	} {
		if !strings.Contains(strings.ToLower(text), strings.ToLower(marker)) {
			t.Fatalf("audit report missing root-cause coverage: %s", marker)
		}
	}
}
