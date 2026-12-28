package providers

import (
	"testing"
	"time"
)

func mustParse(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestCheckinClockFromTextUsesProviderCalendar(t *testing.T) {
	cases := []struct {
		name  string
		value string
		want  string
	}{
		{"naive wall clock", "2026-11-24 00:00:00", "00:00"},
		{"utc midnight is beijing morning", "2026-11-23T16:00:00Z", "00:00"},
		{"explicit beijing midnight", "2026-11-24T00:00:00+08:00", "00:00"},
		{"utc ten is beijing eighteen", "2026-11-24T10:00:00Z", "18:00"},
		{"minute precision", "2026-11-24 09:59", "09:59"},
		{"empty", "", ""},
		{"garbage", "not-a-time", ""},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := CheckinClockFromText(test.value); got != test.want {
				t.Fatalf("CheckinClockFromText(%q)=%q want %q", test.value, got, test.want)
			}
		})
	}
}

func TestCheckinAnswerProvisionalAtDayRollover(t *testing.T) {
	if !CheckinAnswerProvisional(mustParse(t, "2026-11-23T17:59:59Z")) { // 01:59 Beijing
		t.Fatal("01:59 Beijing must still be provisional")
	}
	if CheckinAnswerProvisional(mustParse(t, "2026-11-23T18:00:00Z")) { // 02:00 Beijing
		t.Fatal("02:00 Beijing must be settled")
	}
}

func TestCheckinClaimProvisionalOnlyAroundMidnight(t *testing.T) {
	if !CheckinClaimProvisional(mustParse(t, "2026-11-23T16:30:00Z")) { // 00:30 Beijing
		t.Fatal("00:30 claim answer must be provisional")
	}
	if !CheckinClaimProvisional(mustParse(t, "2026-11-23T17:59:59Z")) { // 01:59 Beijing
		t.Fatal("01:59 claim answer must be provisional")
	}
	if CheckinClaimProvisional(mustParse(t, "2026-11-23T18:00:00Z")) { // 02:00 Beijing
		t.Fatal("02:00 claim answer must be settled")
	}
}

func TestCheckinContractClaimTimeAndTransitions(t *testing.T) {
	verified := "2026-12-24T02:00:00Z"
	confirmed := CheckinContract{
		Status:            CheckinStatusSuccess,
		ProviderRequestID: "req-1",
		Reward:            5,
		VerifiedAt:        verified,
		Source:            CheckinSourceClaim,
	}
	if err := confirmed.Validate(); err != nil {
		t.Fatal(err)
	}
	if !confirmed.CanWriteClaimTime() {
		t.Fatal("verified claim must be allowed to write claim time")
	}
	statusOnly := CheckinContract{
		Status:     CheckinStatusAlready,
		VerifiedAt: verified,
		Source:     CheckinSourceStatus,
	}
	if statusOnly.CanWriteClaimTime() {
		t.Fatal("status-only sync cannot write claim time")
	}
	recheck := statusOnly
	recheck.Source = CheckinSourceRecheck
	if !recheck.CanWriteClaimTime() {
		t.Fatal("reliable recheck must be allowed to write claim time")
	}
	for _, status := range []CheckinStatus{
		CheckinStatusPending, CheckinStatusClaiming, CheckinStatusPendingVerification, CheckinStatusError,
	} {
		contract := CheckinContract{Status: status, VerifiedAt: verified, Source: CheckinSourceClaim}
		if contract.CanWriteClaimTime() {
			t.Fatalf("status %s must not write claim time", status)
		}
	}
	if _, err := (CheckinContract{Status: CheckinStatusPending}).Transition(CheckinStatusSuccess); err == nil {
		t.Fatal("pending -> success must be rejected without claiming")
	}
	next, err := (CheckinContract{Status: CheckinStatusClaiming}).Transition(CheckinStatusSuccess)
	if err != nil || next.Status != CheckinStatusSuccess {
		t.Fatalf("claiming -> success = %+v err=%v", next, err)
	}
	if _, err := next.Transition(CheckinStatusError); err == nil {
		t.Fatal("terminal success must not downgrade to error")
	}
}
