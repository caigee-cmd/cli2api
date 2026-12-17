package accounts

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// AvailabilitySchedule is the daily (and optional weekday) window for an account.
// Empty Start+End means always available. Days empty means every weekday.
// Timezone empty means the process local zone; otherwise an IANA name.
type AvailabilitySchedule struct {
	Start    string
	End      string
	Timezone string
	Days     string // comma-separated Go weekdays 0=Sun … 6=Sat; empty = all
}

// NormalizeAvailabilitySchedule validates and canonicalizes a schedule.
func NormalizeAvailabilitySchedule(s AvailabilitySchedule) (AvailabilitySchedule, error) {
	start, end, err := NormalizeAvailableWindow(s.Start, s.End)
	if err != nil {
		return AvailabilitySchedule{}, err
	}
	zone := strings.TrimSpace(s.Timezone)
	if zone != "" {
		if _, err := time.LoadLocation(zone); err != nil {
			return AvailabilitySchedule{}, fmt.Errorf("available_timezone must be a valid IANA timezone")
		}
	}
	days, err := NormalizeAvailableDays(s.Days)
	if err != nil {
		return AvailabilitySchedule{}, err
	}
	return AvailabilitySchedule{Start: start, End: end, Timezone: zone, Days: days}, nil
}

// NormalizeAvailableWindow validates a daily availability window.
// Both empty means always available. Both must be set together as HH:mm.
// Equal start/end means a full 24h window.
func NormalizeAvailableWindow(start, end string) (string, string, error) {
	start = strings.TrimSpace(start)
	end = strings.TrimSpace(end)
	if start == "" && end == "" {
		return "", "", nil
	}
	if start == "" || end == "" {
		return "", "", fmt.Errorf("available_start and available_end must both be set or both empty")
	}
	if _, err := NormalizeCheckinTime(start); err != nil {
		return "", "", fmt.Errorf("available_start must use HH:mm")
	}
	if _, err := NormalizeCheckinTime(end); err != nil {
		return "", "", fmt.Errorf("available_end must use HH:mm")
	}
	return start, end, nil
}

// NormalizeAvailableDays accepts "" (all days) or a comma-separated list of
// Go weekday numbers 0–6. Returns a sorted unique CSV.
func NormalizeAvailableDays(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	seen := map[int]bool{}
	parts := strings.Split(raw, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || n > 6 {
			return "", fmt.Errorf("available_days must be comma-separated weekdays 0–6 (Sun–Sat)")
		}
		seen[n] = true
	}
	if len(seen) == 0 {
		return "", nil
	}
	if len(seen) == 7 {
		return "", nil // all days ≡ unrestricted
	}
	out := make([]string, 0, len(seen))
	for d := 0; d <= 6; d++ {
		if seen[d] {
			out = append(out, strconv.Itoa(d))
		}
	}
	return strings.Join(out, ","), nil
}

// AccountAvailableAt reports whether now falls inside the schedule.
func AccountAvailableAt(start, end string, now time.Time) bool {
	return ScheduleAvailableAt(AvailabilitySchedule{Start: start, End: end}, now)
}

// ScheduleAvailableAt evaluates the full schedule (window + days + timezone).
func ScheduleAvailableAt(s AvailabilitySchedule, now time.Time) bool {
	local := scheduleNow(s.Timezone, now)
	if !dayAllowed(s.Days, local.Weekday()) {
		return false
	}
	start := strings.TrimSpace(s.Start)
	end := strings.TrimSpace(s.End)
	if start == "" && end == "" {
		return true
	}
	if start == "" || end == "" {
		return true
	}
	sm, err1 := parseHHMMMinutes(start)
	em, err2 := parseHHMMMinutes(end)
	if err1 != nil || err2 != nil {
		return true
	}
	if sm == em {
		return true
	}
	cur := local.Hour()*60 + local.Minute()
	if sm < em {
		return cur >= sm && cur < em
	}
	return cur >= sm || cur < em
}

// NextAvailableAt is the next instant the daily window opens (timezone-aware).
// Zero means already open (or always-on). Weekday restrictions are respected.
func NextAvailableAt(start, end string, now time.Time) time.Time {
	return ScheduleNextOpen(AvailabilitySchedule{Start: start, End: end}, now)
}

// ScheduleNextOpen returns the next open instant for the full schedule.
func ScheduleNextOpen(s AvailabilitySchedule, now time.Time) time.Time {
	if ScheduleAvailableAt(s, now) {
		return time.Time{}
	}
	local := scheduleNow(s.Timezone, now)
	loc := local.Location()
	start := strings.TrimSpace(s.Start)
	sm := 0
	if start != "" {
		var err error
		sm, err = parseHHMMMinutes(start)
		if err != nil {
			return time.Time{}
		}
	}
	// Search up to 8 days ahead for the next allowed weekday + window open.
	for day := 0; day < 8; day++ {
		candidateDay := local.AddDate(0, 0, day)
		if !dayAllowed(s.Days, candidateDay.Weekday()) {
			continue
		}
		open := time.Date(candidateDay.Year(), candidateDay.Month(), candidateDay.Day(), sm/60, sm%60, 0, 0, loc)
		if !open.After(now) && day == 0 {
			// Same day but window already closed → try tomorrow onward.
			continue
		}
		if open.Before(now) || open.Equal(now) {
			continue
		}
		return open
	}
	return time.Time{}
}

func scheduleNow(timezone string, now time.Time) time.Time {
	zone := strings.TrimSpace(timezone)
	if zone == "" {
		return now.In(time.Local)
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return now.In(time.Local)
	}
	return now.In(loc)
}

func dayAllowed(days string, weekday time.Weekday) bool {
	days = strings.TrimSpace(days)
	if days == "" {
		return true
	}
	want := int(weekday)
	for _, part := range strings.Split(days, ",") {
		part = strings.TrimSpace(part)
		n, err := strconv.Atoi(part)
		if err == nil && n == want {
			return true
		}
	}
	return false
}

func parseHHMMMinutes(value string) (int, error) {
	parsed, err := time.Parse("15:04", value)
	if err != nil || parsed.Format("15:04") != value {
		return 0, fmt.Errorf("invalid HH:mm")
	}
	return parsed.Hour()*60 + parsed.Minute(), nil
}
