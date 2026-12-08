package port_test

import (
	"testing"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// TestTokenBudget_reached: a budget that is reached one token late lets a
// task overspend, one reached early stops it while tokens remain, and a zero
// budget must never stop a task. Cached input is part of Input, so it counts
// once.
func TestTokenBudget_reached(t *testing.T) {
	cases := []struct {
		name   string
		budget port.TokenBudget
		used   port.TokenUsage
		want   bool
	}{
		{"no budget", 0, port.TokenUsage{Input: 1 << 40, Output: 1 << 40}, false},
		{"one token left", 100, port.TokenUsage{Input: 60, CachedInput: 60, Output: 39}, false},
		{"exactly spent", 100, port.TokenUsage{Input: 60, CachedInput: 60, Output: 40}, true},
		{"overspent by output", 100, port.TokenUsage{Output: 101}, true},
		{"nothing used", 1, port.TokenUsage{}, false},
	}

	for _, tc := range cases {
		if got := tc.budget.Reached(tc.used); got != tc.want {
			t.Errorf("%s: Reached = %t, want %t", tc.name, got, tc.want)
		}
	}
}

// TestTokenBudget_validate: a negative budget would read as reached by an
// account that used nothing, so the deployment's setting refuses it.
func TestTokenBudget_validate(t *testing.T) {
	for _, b := range []port.TokenBudget{0, 1, 1 << 40} {
		if err := b.Validate(); err != nil {
			t.Errorf("Validate(%d) = %v, want nil", b, err)
		}
	}

	if code, _ := port.Classify(port.TokenBudget(-1).Validate()); code != port.CodeInvalid {
		t.Errorf("Validate(-1) has code %q, want %q", code, port.CodeInvalid)
	}
}

// TestUsageMonth_isTheUTCCalendarMonth: the month turns at midnight UTC on
// the first, whatever zone t is in, and the range is half-open, so a record
// at the turn counts in the new month only.
func TestUsageMonth_isTheUTCCalendarMonth(t *testing.T) {
	seoul := time.FixedZone("KST", 9*60*60)
	dec := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	jan := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	leapDay := time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		name       string
		t          time.Time
		start, end time.Time
	}{
		{"the turn itself", dec, dec, jan},
		{"the last nanosecond", jan.Add(-time.Nanosecond), dec, jan},
		{"New Year in Seoul, still December in UTC", time.Date(2027, 1, 1, 8, 59, 0, 0, seoul), dec, jan},
		{"the next month", jan, jan, time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)},
		{"a leap February", leapDay, leapDay.AddDate(0, 0, -28), leapDay.AddDate(0, 0, 1)},
	}

	for _, tc := range cases {
		start, end := port.UsageMonth(tc.t)
		if !start.Equal(tc.start) || !end.Equal(tc.end) {
			t.Errorf("%s: UsageMonth(%v) = [%v, %v), want [%v, %v)", tc.name, tc.t, start, end, tc.start, tc.end)
		}
	}
}
