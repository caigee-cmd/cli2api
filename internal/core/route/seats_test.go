package route_test

import (
	"errors"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/route"
)

func TestOrderSeatsPriority(t *testing.T) {
	seats := []route.SeatMetric{
		{Index: 0, ID: "b", Priority: 2},
		{Index: 1, ID: "a", Priority: 1},
		{Index: 2, ID: "c", Priority: 1},
	}
	got := route.OrderSeats(route.SeatPriority, seats, route.SeatOrderOptions{})
	if len(got) != 3 || got[0].ID != "a" || got[1].ID != "c" || got[2].ID != "b" {
		t.Fatalf("got=%v", got)
	}
}

func TestOrderSeatsLeastBusy(t *testing.T) {
	seats := []route.SeatMetric{
		{Index: 0, ID: "busy", Priority: 1, InFlight: 3},
		{Index: 1, ID: "idle", Priority: 2, InFlight: 0},
	}
	got := route.OrderSeats(route.SeatLeastBusy, seats, route.SeatOrderOptions{})
	if got[0].ID != "idle" {
		t.Fatalf("got=%v", got)
	}
}

func TestWalkSeatsLocksWithoutFallback(t *testing.T) {
	order := []string{"a", "b"}
	tried := 0
	err := route.WalkSeats(order, false, func(s string) error {
		tried++
		return errors.New("miss")
	}, func(error) bool { return true }, errors.New("none"))
	if tried != 1 {
		t.Fatalf("tried=%d want 1", tried)
	}
	if err == nil || err.Error() != "miss" {
		t.Fatalf("err=%v", err)
	}
}

func TestWalkSeatsContinuesOnMiss(t *testing.T) {
	order := []string{"a", "b"}
	var hits []string
	err := route.WalkSeats(order, true, func(s string) error {
		hits = append(hits, s)
		if s == "a" {
			return errors.New("miss")
		}
		return nil
	}, func(error) bool { return true }, errors.New("none"))
	if err != nil || len(hits) != 2 || hits[1] != "b" {
		t.Fatalf("hits=%v err=%v", hits, err)
	}
}
