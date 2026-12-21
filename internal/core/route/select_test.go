package route_test

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/route"
)

func TestSelectPrefersReadyHigherPriority(t *testing.T) {
	items := []route.Candidate{
		{ID: "a", Provider: "workbuddy", Ready: true, DownUntilOK: true, HasModel: true, Priority: 10, MaxInFlight: 4},
		{ID: "b", Provider: "workbuddy", Ready: true, DownUntilOK: true, HasModel: true, Priority: 50, MaxInFlight: 4},
	}
	got, err := route.Select(route.Query{Provider: "workbuddy", Model: "m"}, items)
	if err != nil || got.ID != "b" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestSelectPreferPin(t *testing.T) {
	items := []route.Candidate{
		{ID: "a", Provider: "workbuddy", Ready: true, DownUntilOK: true, HasModel: true, Priority: 99},
		{ID: "pin", Provider: "workbuddy", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1},
	}
	got, err := route.Select(route.Query{Prefer: "pin", Model: "m"}, items)
	if err != nil || got.ID != "pin" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestSelectSkipsScheduleClosed(t *testing.T) {
	items := []route.Candidate{
		{ID: "closed", Provider: "workbuddy", Ready: true, DownUntilOK: true, HasModel: true, Priority: 99, ScheduleClosed: true},
		{ID: "open", Provider: "workbuddy", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1},
	}
	got, err := route.Select(route.Query{Provider: "workbuddy", Model: "m"}, items)
	if err != nil || got.ID != "open" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestSelectLeastBusy(t *testing.T) {
	items := []route.Candidate{
		{ID: "busy", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 99, InFlight: 2, MaxInFlight: 4},
		{ID: "idle", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1, InFlight: 0, MaxInFlight: 4},
	}
	got, err := route.Select(route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyLeastBusy}, items)
	if err != nil || got.ID != "idle" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestSelectLeastBusyTieRotatesFromLastID(t *testing.T) {
	items := []route.Candidate{
		{ID: "a", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1, InFlight: 0},
		{ID: "b", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 99, InFlight: 0},
		{ID: "c", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 50, InFlight: 0},
	}
	st := &route.State{LastID: "a"}
	got, err := route.SelectStateful(route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyLeastBusy}, items, st)
	if err != nil || got.ID != "b" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestSelectFillFirst(t *testing.T) {
	items := []route.Candidate{
		{ID: "low", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 10},
		{ID: "high-b", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 50},
		{ID: "high-a", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 50},
	}
	got, err := route.Select(route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyFillFirst}, items)
	if err != nil || got.ID != "high-a" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestSelectRoundRobinSuccessor(t *testing.T) {
	items := []route.Candidate{
		{ID: "a", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1},
		{ID: "b", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1},
		{ID: "c", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1},
	}
	st := &route.State{LastID: "a"}
	got, err := route.SelectStateful(route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyRoundRobin}, items, st)
	if err != nil || got.ID != "b" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestSelectLatchesLargestRegion(t *testing.T) {
	items := []route.Candidate{
		{ID: "cn1", Provider: "qoder", Region: "cn", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1},
		{ID: "g1", Provider: "qoder", Region: "global", Ready: true, DownUntilOK: true, HasModel: true, Priority: 99},
		{ID: "g2", Provider: "qoder", Region: "global", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1},
	}
	st := &route.State{}
	got, err := route.SelectStateful(route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyFillFirst}, items, st)
	if err != nil || got.Region != "global" {
		t.Fatalf("got=%+v err=%v latch=%q", got, err, st.LatchRegion)
	}
	if st.LatchRegion != "global" {
		t.Fatalf("LatchRegion=%q", st.LatchRegion)
	}
}

func TestSelectFEFOKeepsEarliestDay(t *testing.T) {
	// Same UTC+8 billing day math as executor: day = (expiry+8h)/86400.
	early := int64(1_700_000_000) // fixed instant
	late := early + 3*24*60*60
	items := []route.Candidate{
		{ID: "late", Provider: "workbuddy", ProviderFamily: "workbuddy", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1, FEFOExpiry: late},
		{ID: "early", Provider: "workbuddy", ProviderFamily: "workbuddy", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1, FEFOExpiry: early},
	}
	got, err := route.Select(route.Query{Provider: "workbuddy", Model: "m", Strategy: route.StrategyFEFO}, items)
	if err != nil || got.ID != "early" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestSelectFEFOEqualRemainingUsesSoonestReset(t *testing.T) {
	items := []route.Candidate{
		{ID: "b", Provider: "devin", ProviderFamily: "devin", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1, FEFORemaining: 10, FEFORemainingKnown: true, FEFOResetAt: 200},
		{ID: "a", Provider: "devin", ProviderFamily: "devin", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1, FEFORemaining: 10, FEFORemainingKnown: true, FEFOResetAt: 100},
	}
	got, err := route.SelectStateful(route.Query{Provider: "devin", Model: "m", Strategy: route.StrategyFEFO}, items, &route.State{LastID: "a"})
	if err != nil || got.ID != "a" {
		t.Fatalf("got=%+v err=%v, want earliest reset", got, err)
	}
}

func TestSelectFEFOMissingResetPreservesRoundRobin(t *testing.T) {
	items := []route.Candidate{
		{ID: "a", Provider: "devin", ProviderFamily: "devin", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1, FEFORemaining: 10, FEFORemainingKnown: true, FEFOResetAt: 100},
		{ID: "b", Provider: "devin", ProviderFamily: "devin", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1, FEFORemaining: 10, FEFORemainingKnown: true, FEFOResetAt: 0},
	}
	got, err := route.SelectStateful(route.Query{Provider: "devin", Model: "m", Strategy: route.StrategyFEFO}, items, &route.State{LastID: "a"})
	if err != nil || got.ID != "b" {
		t.Fatalf("got=%+v err=%v, want unchanged round-robin", got, err)
	}
}

func TestSelectFEFODifferentRemainingIgnoresReset(t *testing.T) {
	items := []route.Candidate{
		{ID: "a", Provider: "devin", ProviderFamily: "devin", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1, FEFORemaining: 5, FEFORemainingKnown: true, FEFOResetAt: 100},
		{ID: "b", Provider: "devin", ProviderFamily: "devin", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1, FEFORemaining: 10, FEFORemainingKnown: true, FEFOResetAt: 200},
	}
	got, err := route.SelectStateful(route.Query{Provider: "devin", Model: "m", Strategy: route.StrategyFEFO}, items, &route.State{LastID: "a"})
	if err != nil || got.ID != "b" {
		t.Fatalf("got=%+v err=%v, want unchanged round-robin", got, err)
	}
}

func TestSelectSmoothWRR(t *testing.T) {
	items := []route.Candidate{
		{ID: "heavy", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 3},
		{ID: "light", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1},
	}
	st := &route.State{Counters: map[string]int64{}}
	q := route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyWRR}
	var picks []string
	for i := 0; i < 4; i++ {
		got, err := route.SelectStateful(q, items, st)
		if err != nil {
			t.Fatalf("pick %d: %v", i, err)
		}
		picks = append(picks, got.ID)
	}
	// Smooth WRR with 3:1 over 4 picks → heavy,heavy,heavy,light (order may
	// interleave; count must be 3 heavy / 1 light).
	heavy, light := 0, 0
	for _, id := range picks {
		switch id {
		case "heavy":
			heavy++
		case "light":
			light++
		}
	}
	if heavy != 3 || light != 1 {
		t.Fatalf("picks=%v heavy=%d light=%d", picks, heavy, light)
	}
}
