package app

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teambition/rrule-go"

	"gosuda.org/dalbang/internal/port"
)

// ruleCases is how many random rules the property draws.
const ruleCases = 600

// TestReadRRule_matchesAFullScan is a property over random rules, zones,
// anchors and times: the next time readRRule finds is the one rrule-go finds
// by stepping through every period from the anchor, which the oracle does
// over a history short enough to afford. A rule with no time left is
// skipped, since a full scan of it would run to the year 9999.
func TestReadRRule_matchesAFullScan(t *testing.T) {
	zones := []string{"UTC", "Asia/Seoul", "America/New_York", "Australia/Lord_Howe", "America/Santiago", "Europe/London"}
	rng := rand.New(rand.NewPCG(7, 11))
	read := 0

	for range ruleCases {
		rule := randomRule(rng)
		loc, err := time.LoadLocation(zones[rng.IntN(len(zones))])
		if err != nil {
			t.Fatal(err)
		}

		anchor := time.Date(2026, time.Month(1+rng.IntN(12)), 1+rng.IntN(28), rng.IntN(24), rng.IntN(60), 0, 0, loc)
		at := anchor.Add(time.Duration(rng.Int64N(int64(120 * 24 * time.Hour))))

		next, err := readRRule(rule, loc, anchor)
		if err != nil {
			continue
		}

		read++

		got, err := next(at)
		if err != nil {
			t.Fatalf("%s in %s: %v", rule, loc, err)
		}

		if got.IsZero() {
			continue
		}

		if want := fullScan(t, rule, anchor, at); !got.Equal(want) {
			t.Errorf("%s in %s from %v: after %v got %v, want %v", rule, loc, anchor, at, got, want)
		}
	}

	if read < ruleCases/3 {
		t.Errorf("only %d of %d random rules were read; the property checks too little", read, ruleCases)
	}
}

// fullScan is rule's first time after at, counted in anchor's zone from
// anchor through every period.
func fullScan(t *testing.T, rule string, anchor, at time.Time) time.Time {
	t.Helper()

	loc := anchor.Location()

	opt, err := rrule.StrToROptionInLocation(rule, loc)
	if err != nil {
		t.Fatalf("%s: %v", rule, err)
	}

	opt.Dtstart = anchor.In(loc).Truncate(time.Minute)

	r, err := rrule.NewRRule(*opt)
	if err != nil {
		t.Fatalf("%s: %v", rule, err)
	}

	return r.After(at, false)
}

func randomRule(rng *rand.Rand) string {
	freqs := []string{"YEARLY", "MONTHLY", "WEEKLY", "DAILY", "HOURLY", "MINUTELY"}
	intervals := map[string][]int{
		"YEARLY": {1, 2}, "MONTHLY": {1, 2, 3}, "WEEKLY": {1, 2, 3}, "DAILY": {1, 1, 2, 3},
		"HOURLY": {1, 2, 3, 6, 8}, "MINUTELY": {1, 5, 15, 45, 90, 120, 360},
	}
	freq := freqs[rng.IntN(len(freqs))]
	parts := []string{"FREQ=" + freq}

	if iv := intervals[freq][rng.IntN(len(intervals[freq]))]; iv > 1 {
		parts = append(parts, fmt.Sprintf("INTERVAL=%d", iv))
	}

	maybe := func(name string, values ...string) {
		if rng.IntN(3) == 0 {
			parts = append(parts, name+"="+values[rng.IntN(len(values))])
		}
	}

	maybe("BYMONTH", "1", "2,5", "6,7,8", "12")
	maybe("BYMONTHDAY", "1", "15", "-1", "29", "31", "10,20")
	maybe("BYDAY", "MO", "SA,SU", "MO,TU,WE,TH,FR", "1MO", "-1FR", "2TU,4TH")
	maybe("BYYEARDAY", "1", "100", "-1", "60,200")
	maybe("BYWEEKNO", "1", "20", "-1", "53")
	maybe("BYHOUR", "0", "9", "3,15", "23")
	maybe("BYMINUTE", "0", "30", "15,45", "59")
	maybe("BYSETPOS", "1", "-1", "2")
	maybe("WKST", "MO", "SU", "WE")

	return strings.Join(parts, ";")
}

// TestReadRRule_costsTheSameAtAnyAge: a routine half a century old finds
// its next time, and a rule whose parts name no day is refused, as fast as
// a new one, where a scan from the anchor took about 14 seconds and one to
// the end of the calendar 6.
func TestReadRRule_costsTheSameAtAnyAge(t *testing.T) {
	now := time.Now()
	old := now.AddDate(-56, 0, 0)

	for _, rule := range []string{"FREQ=MINUTELY", "FREQ=HOURLY;BYMINUTE=7", "FREQ=DAILY;BYDAY=MO;BYHOUR=9"} {
		start := time.Now()

		next, err := readRRule(rule, time.UTC, old)
		if err != nil {
			t.Fatalf("%s: %v", rule, err)
		}

		if at, err := next(now); err != nil || !at.After(now) || at.Sub(now) > 8*24*time.Hour {
			t.Errorf("%s: next(now) = %v, %v; want a time in the coming week", rule, at, err)
		}

		if took := time.Since(start); took > time.Second {
			t.Errorf("%s from 56 years ago took %v", rule, took)
		}
	}

	start := time.Now()
	if _, err := readSchedule(port.ScheduleTrigger{Syntax: port.ScheduleRRule, Rule: "FREQ=MINUTELY;BYMONTH=4;BYMONTHDAY=31;BYHOUR=3", TimeZone: "UTC"}, now, now); err == nil {
		t.Error("a rule naming 31 April was read")
	}

	if took := time.Since(start); took > time.Second {
		t.Errorf("refusing a rule that names no day took %v", took)
	}
}

// TestReadRRule_refusesUnboundedShapes: the shapes whose next time rrule-go
// finds only by an unbounded scan, or never, are refused before any search.
// They are read under one deadline, since rrule-go loops forever on some.
func TestReadRRule_refusesUnboundedShapes(t *testing.T) {
	rules := []string{
		"FREQ=MINUTELY;DTSTART=19700101T000000Z",
		"DTSTART:19700101T000000Z\nRRULE:FREQ=MINUTELY",
		"FREQ=MINUTELY;COUNT=100000000",
		"FREQ=HOURLY;INTERVAL=24;BYHOUR=5",
		"FREQ=MINUTELY;INTERVAL=1440;BYHOUR=5",
		"FREQ=MINUTELY;INTERVAL=60;BYMINUTE=30",
		"FREQ=HOURLY;INTERVAL=7",
		"FREQ=MINUTELY;BYSETPOS=2",
		"FREQ=DAILY;BYSETPOS=3",
		"FREQ=DAILY;INTERVAL=7;BYDAY=MO",
		"FREQ=YEARLY;BYEASTER=0",
	}
	read := make(chan string, len(rules))
	done := make(chan struct{})

	var wg sync.WaitGroup

	wg.Go(func() {
		defer close(done)

		for _, rule := range rules {
			if _, err := readRRule(rule, time.UTC, time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)); err == nil {
				read <- rule
			}
		}
	})

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the rules were still being read after 5 seconds")
	}

	close(read)

	for rule := range read {
		t.Errorf("%q was read", rule)
	}
}
