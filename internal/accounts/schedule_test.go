package accounts

import (
	"testing"
	"time"
)

func TestNormalizeAvailableWindow(t *testing.T) {
	start, end, err := NormalizeAvailableWindow("", "")
	if err != nil || start != "" || end != "" {
		t.Fatalf("empty = %q %q err=%v", start, end, err)
	}
	start, end, err = NormalizeAvailableWindow("09:00", "18:00")
	if err != nil || start != "09:00" || end != "18:00" {
		t.Fatalf("day = %q %q err=%v", start, end, err)
	}
	if _, _, err := NormalizeAvailableWindow("09:00", ""); err == nil {
		t.Fatal("half window must fail")
	}
	if _, _, err := NormalizeAvailableWindow("9:00", "18:00"); err == nil {
		t.Fatal("non-padded HH:mm must fail")
	}
}

func TestScheduleAvailableAtDayWindow(t *testing.T) {
	loc := time.Local
	at := func(h, m int) time.Time {
		return time.Date(2026, 3, 15, h, m, 0, 0, loc)
	}
	if !ScheduleAvailableAt(AvailabilitySchedule{}, at(12, 0)) {
		t.Fatal("always-on")
	}
	if !ScheduleAvailableAt(AvailabilitySchedule{Start: "09:00", End: "18:00"}, at(9, 0)) {
		t.Fatal("start inclusive")
	}
	if ScheduleAvailableAt(AvailabilitySchedule{Start: "09:00", End: "18:00"}, at(18, 0)) {
		t.Fatal("end exclusive")
	}
	if ScheduleAvailableAt(AvailabilitySchedule{Start: "09:00", End: "18:00"}, at(8, 59)) {
		t.Fatal("before open")
	}
}

func TestScheduleAvailableAtOvernight(t *testing.T) {
	loc := time.Local
	at := func(h, m int) time.Time {
		return time.Date(2026, 3, 15, h, m, 0, 0, loc)
	}
	s := AvailabilitySchedule{Start: "22:00", End: "06:00"}
	if !ScheduleAvailableAt(s, at(23, 0)) {
		t.Fatal("evening")
	}
	if !ScheduleAvailableAt(s, at(3, 0)) {
		t.Fatal("early morning")
	}
	if ScheduleAvailableAt(s, at(12, 0)) {
		t.Fatal("midday closed")
	}
}

func TestScheduleNextOpen(t *testing.T) {
	loc := time.Local
	now := time.Date(2026, 3, 15, 20, 0, 0, 0, loc)
	s := AvailabilitySchedule{Start: "09:00", End: "18:00"}
	if !ScheduleNextOpen(s, now).Equal(time.Date(2026, 3, 16, 9, 0, 0, 0, loc)) {
		t.Fatalf("next morning = %v", ScheduleNextOpen(s, now))
	}
	if !ScheduleNextOpen(AvailabilitySchedule{}, now).IsZero() {
		t.Fatal("always-on next is zero")
	}
	openNow := time.Date(2026, 3, 15, 10, 0, 0, 0, loc)
	if !ScheduleNextOpen(s, openNow).IsZero() {
		t.Fatal("already open next is zero")
	}
}

func TestNormalizeAvailabilityScheduleTimezoneAndDays(t *testing.T) {
	got, err := NormalizeAvailabilitySchedule(AvailabilitySchedule{
		Start: "09:00", End: "18:00", Timezone: "Asia/Shanghai", Days: "1,3,5,1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Timezone != "Asia/Shanghai" || got.Days != "1,3,5" {
		t.Fatalf("got=%+v", got)
	}
	if _, err := NormalizeAvailabilitySchedule(AvailabilitySchedule{Timezone: "Not/AZone"}); err == nil {
		t.Fatal("invalid timezone must fail")
	}
	if _, err := NormalizeAvailableDays("7"); err == nil {
		t.Fatal("weekday 7 must fail")
	}
	all, err := NormalizeAvailableDays("0,1,2,3,4,5,6")
	if err != nil || all != "" {
		t.Fatalf("all days should canonicalize empty, got %q err=%v", all, err)
	}
}

func TestScheduleAvailableAtWeekdaysAndTimezone(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	// Sunday 2026-03-15 12:00 Asia/Shanghai
	sunday := time.Date(2026, 3, 15, 12, 0, 0, 0, loc)
	weekdays := AvailabilitySchedule{Start: "09:00", End: "18:00", Timezone: "Asia/Shanghai", Days: "1,2,3,4,5"}
	if ScheduleAvailableAt(weekdays, sunday) {
		t.Fatal("Sunday must be closed for Mon–Fri schedule")
	}
	monday := time.Date(2026, 3, 16, 12, 0, 0, 0, loc)
	if !ScheduleAvailableAt(weekdays, monday) {
		t.Fatal("Monday midday must be open")
	}
	// UTC noon is 20:00 Shanghai — outside 09–18.
	utcNoon := time.Date(2026, 3, 16, 12, 0, 0, 0, time.UTC)
	if ScheduleAvailableAt(weekdays, utcNoon) {
		t.Fatal("timezone must close Shanghai evening for UTC noon")
	}
}

func TestScheduleNextOpenSkipsClosedWeekdays(t *testing.T) {
	loc := time.Local
	// Friday evening → next open is Monday 09:00 when only weekdays allowed.
	friday := time.Date(2026, 3, 13, 20, 0, 0, 0, loc) // Fri
	next := ScheduleNextOpen(AvailabilitySchedule{Start: "09:00", End: "18:00", Days: "1,2,3,4,5"}, friday)
	want := time.Date(2026, 3, 16, 9, 0, 0, 0, loc) // Mon
	if !next.Equal(want) {
		t.Fatalf("next=%v want %v", next, want)
	}
}

func TestScheduleNextOpenFullDayUsesMidnight(t *testing.T) {
	loc := time.Local
	saturday := time.Date(2026, 3, 14, 10, 0, 0, 0, loc) // Sat
	next := ScheduleNextOpen(AvailabilitySchedule{Start: "09:00", End: "09:00", Days: "1,2,3,4,5"}, saturday)
	want := time.Date(2026, 3, 16, 0, 0, 0, 0, loc) // Mon midnight
	if !next.Equal(want) {
		t.Fatalf("next=%v want %v", next, want)
	}
}

func TestScheduleAvailableAtOvernightWeekdays(t *testing.T) {
	loc := time.Local
	// Mon–Fri night shift 22:00–06:00: Saturday 03:00 is still Friday's window.
	s := AvailabilitySchedule{Start: "22:00", End: "06:00", Days: "1,2,3,4,5"}
	fridayNight := time.Date(2026, 3, 13, 23, 0, 0, 0, loc)    // Fri
	saturdayMorning := time.Date(2026, 3, 14, 3, 0, 0, 0, loc) // Sat
	saturdayMidday := time.Date(2026, 3, 14, 12, 0, 0, 0, loc)
	sundayMorning := time.Date(2026, 3, 15, 3, 0, 0, 0, loc) // Sun — Saturday was not allowed
	if !ScheduleAvailableAt(s, fridayNight) {
		t.Fatal("Friday night must be open")
	}
	if !ScheduleAvailableAt(s, saturdayMorning) {
		t.Fatal("Saturday 03:00 must stay open as Friday overnight continuation")
	}
	if ScheduleAvailableAt(s, saturdayMidday) {
		t.Fatal("Saturday midday must be closed")
	}
	if ScheduleAvailableAt(s, sundayMorning) {
		t.Fatal("Sunday morning must be closed (Saturday was not an allowed start day)")
	}
}
