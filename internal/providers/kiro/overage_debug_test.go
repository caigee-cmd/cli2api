package kiro

import (
	"strings"
	"testing"
)

func TestOverageShapeLineRedactsAccountData(t *testing.T) {
	body := []byte(`{
		"overageConfiguration": {"overageStatus": "ENABLED"},
		"subscriptionInfo": {"overageCapability": "OVERAGE_CAPABLE", "subscriptionTitle": "KIRO PRO+"},
		"userInfo": {"email": "secret@example.com", "userId": "user-123"},
		"usageBreakdownList": [{
			"resourceType": "CREDIT", "currentUsage": 12, "overageRate": 0.04,
			"overageCapWithPrecision": 200, "currentOveragesWithPrecision": 80.5,
			"overageCharges": 3.22
		}]
	}`)
	line := overageShapeLine("https://q.example", body)
	for _, want := range []string{
		"overageStatus=ENABLED", "overageCapability=OVERAGE_CAPABLE",
		"currentOveragesWithPrecision=80.5", "overageCharges=3.22", "overageCapWithPrecision=200", "CREDIT",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("line missing %q: %s", want, line)
		}
	}
	for _, leaked := range []string{"secret@example.com", "user-123", "KIRO PRO+", "currentUsage=12"} {
		if strings.Contains(line, leaked) {
			t.Errorf("line leaked %q: %s", leaked, line)
		}
	}
}

func TestOverageShapeLineReportsBadJSON(t *testing.T) {
	if line := overageShapeLine("h", []byte("not json")); !strings.Contains(line, "decode_error") {
		t.Fatalf("line = %s", line)
	}
}
