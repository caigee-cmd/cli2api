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
