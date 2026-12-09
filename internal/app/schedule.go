package app

import (
	"errors"
	"fmt"
	"time"

	"github.com/go-co-op/gocron/v2"
	"github.com/teambition/rrule-go"

	"gosuda.org/dalbang/internal/port"
)

// occurrences is a schedule rule read in its time zone: next returns its
// first time strictly after t, and the zero time when it names none.
type occurrences func(t time.Time) time.Time

// errRuleNamesNoTime refuses a rule with no time after the moment it is
// saved, such as an RRULE whose UNTIL has passed.
var errRuleNamesNoTime = errors.New("the rule names no time from now on")

// readSchedule reads s as the scheduler runs it, and fails with an
// *InvalidError for trigger.rule when it cannot, or when the rule names no
// time after now or more than one time in a minute. An RRULE without its own
// DTSTART counts from anchor, the start of the minute its routine was made
// in, so its times are the same on every server start.
func readSchedule(s port.ScheduleTrigger, anchor, now time.Time) (occurrences, error) {
	loc, err := time.LoadLocation(s.TimeZone)
	if err != nil {
		return nil, &port.InvalidError{Field: "trigger.time_zone", Reason: "must be an IANA time zone such as Asia/Seoul or UTC"}
	}

	var next occurrences

	switch s.Syntax {
	case port.ScheduleCron:
		next, err = readCron(s.Rule, loc, now)
	case port.ScheduleRRule:
		next, err = readRRule(s.Rule, loc, anchor)
	default:
		err = fmt.Errorf("unknown syntax %q", s.Syntax)
	}

	if err == nil && next(now).IsZero() {
		err = errRuleNamesNoTime
	}

	if err != nil {
		return nil, &port.InvalidError{Field: "trigger.rule", Reason: "the scheduler cannot read it: " + err.Error()}
	}

	return next, nil
}

func readCron(rule string, loc *time.Location, now time.Time) (occurrences, error) {
	c := gocron.NewDefaultCron(false)
	if err := c.IsValid(rule, loc, now); err != nil {
		return nil, err
	}

	return c.Next, nil
}

// errSubMinute refuses an RRULE that names more than one time in a minute:
// every run past the first in five minutes would be skipped anyway.
var errSubMinute = errors.New("a rule names at most one time a minute")

func readRRule(rule string, loc *time.Location, anchor time.Time) (occurrences, error) {
	opt, err := rrule.StrToROptionInLocation(rule, loc)
	if err != nil {
		return nil, err
	}

	if opt.Freq == rrule.SECONDLY || len(opt.Bysecond) > 1 {
		return nil, errSubMinute
	}

	if opt.Dtstart.IsZero() {
		opt.Dtstart = anchor.In(loc).Truncate(time.Minute)
	}

	r, err := rrule.NewRRule(*opt)
	if err != nil {
		return nil, err
	}

	return func(t time.Time) time.Time { return r.After(t, false) }, nil
}
