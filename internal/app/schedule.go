package app

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/go-co-op/gocron/v2"
	"github.com/teambition/rrule-go"

	"gosuda.org/dalbang/internal/port"
)

// occurrences is a schedule rule read in its time zone: next returns its
// first time strictly after t, and the zero time when it names none.
type occurrences func(t time.Time) (time.Time, error)

// errRuleNamesNoTime refuses a rule with no time after the moment it is
// saved, such as an RRULE whose UNTIL has passed.
var errRuleNamesNoTime = errors.New("the rule names no time from now on")

// readSchedule reads s as the scheduler runs it, and fails with an
// *InvalidError for trigger.rule when it cannot, or when the rule names no
// time after now or more than one time in a minute. An RRULE counts from
// anchor, the start of the minute its routine was made in, so its times are
// the same on every server start.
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

	if err == nil {
		err = namesTime(next, now)
	}

	if err != nil {
		return nil, &port.InvalidError{Field: "trigger.rule", Reason: "the scheduler cannot read it: " + err.Error()}
	}

	return next, nil
}

func namesTime(next occurrences, now time.Time) error {
	at, err := next(now)
	if err == nil && at.IsZero() {
		err = errRuleNamesNoTime
	}

	return err
}

func readCron(rule string, loc *time.Location, now time.Time) (occurrences, error) {
	c := gocron.NewDefaultCron(false)
	if err := c.IsValid(rule, loc, now); err != nil {
		return nil, err
	}

	return func(t time.Time) (time.Time, error) { return c.Next(t), nil }, nil
}

// The RRULE shapes refused below are those whose next time rrule-go could
// only find by scanning without bound: from a DTSTART of the rule's own, past
// every time a COUNT counts, across periods a BYSETPOS leaves empty, or in an
// inner loop that never ends when an INTERVAL never reaches BYHOUR or
// BYMINUTE.
var (
	// errSubMinute refuses an RRULE that names more than one time in a
	// minute: every run past the first in five minutes would be skipped.
	errSubMinute = errors.New("a rule names at most one time a minute")
	errOwnStart  = errors.New("a rule has no DTSTART: it counts from the minute its routine was made")
	errCount     = errors.New("a rule ends with UNTIL, not COUNT")
	errEaster    = errors.New("BYEASTER is not part of RFC 5545")
	errSetPos    = errors.New("BYSETPOS needs FREQ=WEEKLY, MONTHLY or YEARLY")
	errDayStep   = errors.New("the INTERVAL of an HOURLY or MINUTELY rule divides a day")
	errDailyStep = errors.New("a DAILY rule with an INTERVAL names no BYMONTH, BYWEEKNO, BYYEARDAY, BYMONTHDAY or BYDAY")
	errUnreached = errors.New("the INTERVAL never reaches a time BYHOUR and BYMINUTE name")
)

// readRRule reads rule from anchor. Its occurrences cost the same however
// old the routine is: each search starts at a period of the rule near the
// time asked about, never at anchor.
func readRRule(rule string, loc *time.Location, anchor time.Time) (occurrences, error) {
	opt, err := rrule.StrToROptionInLocation(rule, loc)
	if err != nil {
		return nil, err
	}

	if err := refuseUnbounded(*opt); err != nil {
		return nil, err
	}

	opt.Dtstart = anchor.In(loc).Truncate(time.Minute)

	// NewRRule fills in what the rule leaves to DTSTART, such as the hour of
	// a DAILY rule; a search that starts at another period keeps those.
	base, err := rrule.NewRRule(*opt)
	if err != nil {
		return nil, err
	}

	p := rrulePlan{opt: base.Options, loc: loc}
	p.fillClock()

	if !p.reachesItsTimes() {
		return nil, errUnreached
	}

	return p.after, nil
}

func refuseUnbounded(o rrule.ROption) error {
	iv := max(o.Interval, 1)
	refusals := []struct {
		refused bool
		err     error
	}{
		{o.Freq == rrule.SECONDLY || len(o.Bysecond) > 1, errSubMinute},
		{!o.Dtstart.IsZero(), errOwnStart},
		{o.Count > 0, errCount},
		{len(o.Byeaster) > 0, errEaster},
		{len(o.Bysetpos) > 0 && o.Freq > rrule.WEEKLY, errSetPos},
		{!stepsDivideADay(o.Freq, iv), errDayStep},
		{o.Freq == rrule.DAILY && iv > 1 && namesDays(o), errDailyStep},
	}

	for _, r := range refusals {
		if r.refused {
			return r.err
		}
	}

	return nil
}

const minutesADay = 24 * 60

// stepsDivideADay reports whether steps of iv periods of freq, when they are
// hours or minutes, fall at the same times every day.
func stepsDivideADay(freq rrule.Frequency, iv int) bool {
	switch freq {
	case rrule.HOURLY:
		return 24%iv == 0
	case rrule.MINUTELY:
		return minutesADay%iv == 0
	default:
		return true
	}
}

// namesDays reports whether o filters the days its times fall on.
func namesDays(o rrule.ROption) bool {
	return len(o.Bymonth)+len(o.Byweekno)+len(o.Byyearday)+len(o.Bymonthday)+len(o.Byweekday) > 0
}

// rrulePlan is an RRULE with everything it takes from its DTSTART written
// out, so a search can start at any of its periods and find the same times.
type rrulePlan struct {
	opt rrule.ROption
	loc *time.Location
}

// fillClock writes out the parts of the time of day that rrule-go takes from
// DTSTART without saying so in Options: the hour of a rule coarser than
// HOURLY, the minute of one coarser than MINUTELY, and the second.
func (p *rrulePlan) fillClock() {
	start := p.opt.Dtstart

	if len(p.opt.Byhour) == 0 && p.opt.Freq < rrule.HOURLY {
		p.opt.Byhour = []int{start.Hour()}
	}

	if len(p.opt.Byminute) == 0 && p.opt.Freq < rrule.MINUTELY {
		p.opt.Byminute = []int{start.Minute()}
	}

	if len(p.opt.Bysecond) == 0 {
		p.opt.Bysecond = []int{start.Second()}
	}
}

// reachesItsTimes reports whether the hours, or the times of day, that an
// HOURLY or MINUTELY rule's INTERVAL steps through from DTSTART include one
// its BYHOUR and BYMINUTE name. Since the INTERVAL divides a day, the steps
// are those congruent to DTSTART's modulo the INTERVAL.
func (p rrulePlan) reachesItsTimes() bool {
	iv, start := p.opt.Interval, p.opt.Dtstart

	switch p.opt.Freq {
	case rrule.HOURLY:
		return len(p.opt.Byhour) == 0 || slices.ContainsFunc(p.opt.Byhour, func(h int) bool { return h%iv == start.Hour()%iv })
	case rrule.MINUTELY:
		phase := (start.Hour()*60 + start.Minute()) % iv

		return slices.ContainsFunc(orAll(p.opt.Byhour, 24), func(h int) bool {
			return slices.ContainsFunc(orAll(p.opt.Byminute, 60), func(m int) bool { return (h*60+m)%iv == phase })
		})
	default:
		return true
	}
}

func orAll(values []int, n int) []int {
	if len(values) > 0 {
		return values
	}

	all := make([]int, n)
	for i := range all {
		all[i] = i
	}

	return all
}

// searchLead is how far before the time asked about a search starts: more
// than any daylight saving shift, so a wall-clock period that a shift moves
// past that time is still searched.
const searchLead = 48 * time.Hour

// after returns the rule's first time after t. A rule that names its days
// with BYxxx parts and has periods of a day or less searches day by day, on
// the next day its parts name only, since rrule-go would otherwise step
// through every period of every day those parts leave out. Any other rule
// names a time in each period, or has periods of a week or more.
func (p rrulePlan) after(t time.Time) (time.Time, error) {
	if p.opt.Freq <= rrule.WEEKLY || !namesDays(p.opt) {
		o := p.opt
		o.Dtstart = p.periodAtOrBefore(t.Add(-searchLead))

		return firstAfter(o, p.loc, t)
	}

	from := civilDay(t.In(p.loc))

	// The first day may hold no time after t; the next day its parts
	// name holds only later ones.
	for range 2 {
		named, err := firstAfter(p.dayProbe(from), time.UTC, dayDate(from).Add(-time.Second))
		if err != nil || named.IsZero() {
			return time.Time{}, err
		}

		day := civilDay(named)

		at, err := firstAfter(p.on(day), p.loc, t)
		if err != nil || !at.IsZero() {
			return at, err
		}

		from = day + 1
	}

	return time.Time{}, nil
}

// firstAfter returns the first time of o, read on the wall clock of loc,
// after t, or the zero time when o names none before its UNTIL.
//
// rrule-go steps through a rule's periods on the wall clock and stops only
// at a time it names or at the end of its calendar, the year 9999. The
// Gregorian calendar repeats every 400 years, so firstAfter steps through
// the same wall-clock periods some centuries later, between 400 and 800
// years before that end, which bounds the search of a rule that names no
// time any more, and moves each time it names back. UNTIL is checked on the
// times moved back, as rrule-go checks it.
func firstAfter(o rrule.ROption, loc *time.Location, t time.Time) (time.Time, error) {
	start, until := o.Dtstart, o.Until
	years := 400 * max(0, (lastSearchYear-start.Year())/400)
	o.Dtstart = time.Date(start.Year()+years, start.Month(), start.Day(), start.Hour(), start.Minute(), start.Second(), 0, time.UTC)
	o.Until = time.Time{}

	r, err := rrule.NewRRule(o)
	if err != nil {
		return time.Time{}, err
	}

	next := r.Iterator()

	for {
		v, ok := next()
		if !ok {
			return time.Time{}, nil
		}

		at := time.Date(v.Year()-years, v.Month(), v.Day(), v.Hour(), v.Minute(), v.Second(), 0, loc)

		switch {
		case !until.IsZero() && at.After(until):
			return time.Time{}, nil
		case at.After(t):
			return at, nil
		}
	}
}

// lastSearchYear is the latest year a search starts in: 400 years before
// rrule-go's last.
const lastSearchYear = 9999 - 400

// on is the rule cut to the civil day day: its times that day and no others.
func (p rrulePlan) on(day int64) rrule.ROption {
	o := p.opt
	midnight := p.midnight(day)
	o.Byyearday = []int{midnight.YearDay()}
	o.Dtstart = p.periodAtOrBefore(midnight.Add(-searchLead))

	if end := p.midnight(day + 1); o.Until.IsZero() || end.Before(o.Until) {
		o.Until = end
	}

	return o
}

// dayProbe is a YEARLY rule, in UTC, with one time on each day the rule's
// day parts name, from the year of the civil day from. BYDAY's ordinals mean
// nothing in a rule of a day or less, so they go.
func (p rrulePlan) dayProbe(from int64) rrule.ROption {
	probe := rrule.ROption{
		Freq: rrule.YEARLY, Dtstart: time.Date(dayDate(from).Year(), time.January, 1, 0, 0, 0, 0, time.UTC), Wkst: p.opt.Wkst,
		Bymonth: p.opt.Bymonth, Byweekno: p.opt.Byweekno, Byyearday: p.opt.Byyearday, Bymonthday: p.opt.Bymonthday,
		Byhour: []int{0}, Byminute: []int{0}, Bysecond: []int{0},
	}

	for _, w := range p.opt.Byweekday {
		probe.Byweekday = append(probe.Byweekday, weekdays[w.Day()])
	}

	// A YEARLY rule without day parts but BYMONTH would take its day of
	// the month from DTSTART.
	if len(probe.Byweekno)+len(probe.Byyearday)+len(probe.Bymonthday)+len(probe.Byweekday) == 0 {
		probe.Bymonthday = orAll(nil, 32)[1:]
	}

	return probe
}

var weekdays = [...]rrule.Weekday{rrule.MO, rrule.TU, rrule.WE, rrule.TH, rrule.FR, rrule.SA, rrule.SU}

// periodAtOrBefore returns the start of the latest period of the rule that
// starts at or before limit, counted from DTSTART in whole intervals on the
// wall clock, as rrule-go steps; DTSTART itself when limit is before the
// second period. A period start the time zone skips moves one period back.
func (p rrulePlan) periodAtOrBefore(limit time.Time) time.Time {
	start := p.opt.Dtstart
	if !limit.After(start) {
		return start
	}

	steps, at := p.periods(limit.In(p.loc))

	for k := steps; k > 0; k-- {
		if t, ok := at(k); ok && !t.After(limit) {
			return t
		}
	}

	return start
}

// periods returns how many whole intervals of the rule lie from DTSTART's
// period to the one holding the wall-clock time l, and the start of the
// period k intervals on, with whether the time zone has it.
func (p rrulePlan) periods(l time.Time) (steps int64, at func(k int64) (time.Time, bool)) {
	start, iv := p.opt.Dtstart, p.opt.Interval

	switch p.opt.Freq {
	case rrule.YEARLY:
		steps = int64(l.Year()-start.Year()) / int64(iv)
		at = func(k int64) (time.Time, bool) {
			return p.dayStart(time.Date(start.Year()+int(k)*iv, time.January, 1, 0, 0, 0, 0, time.UTC))
		}
	case rrule.MONTHLY:
		m0 := int64(start.Year())*12 + int64(start.Month()) - 1
		steps = (int64(l.Year())*12 + int64(l.Month()) - 1 - m0) / int64(iv)
		at = func(k int64) (time.Time, bool) {
			m := m0 + k*int64(iv)

			return p.dayStart(time.Date(int(m/12), time.Month(m%12+1), 1, 0, 0, 0, 0, time.UTC))
		}
	case rrule.WEEKLY:
		w0 := civilDay(start) - int64((pyWeekday(start)-p.opt.Wkst.Day()+7)%7)
		steps = (civilDay(l) - w0) / int64(7*iv)
		at = func(k int64) (time.Time, bool) { return p.dayStart(dayDate(w0 + k*int64(7*iv))) }
	case rrule.DAILY:
		d0 := civilDay(start)
		steps = (civilDay(l) - d0) / int64(iv)
		at = func(k int64) (time.Time, bool) { return p.dayStart(dayDate(d0 + k*int64(iv))) }
	case rrule.HOURLY:
		h0 := civilDay(start)*24 + int64(start.Hour())
		steps = (civilDay(l)*24 + int64(l.Hour()) - h0) / int64(iv)
		at = func(k int64) (time.Time, bool) { return p.clockAt(h0+k*int64(iv), 60) }
	default:
		m0 := civilDay(start)*minutesADay + int64(start.Hour()*60+start.Minute())
		steps = (civilDay(l)*minutesADay + int64(l.Hour()*60+l.Minute()) - m0) / int64(iv)
		at = func(k int64) (time.Time, bool) { return p.clockAt(m0+k*int64(iv), 1) }
	}

	return steps, at
}

// dayStart is the first moment of the civil day of date in the rule's zone,
// and whether that moment falls on that day.
func (p rrulePlan) dayStart(date time.Time) (time.Time, bool) {
	t := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, p.loc)

	return t, civilDay(t) == civilDay(date)
}

// clockAt is the wall-clock time n units of unit minutes after the civil
// epoch in the rule's zone, and whether the zone has that time.
func (p rrulePlan) clockAt(n int64, unit int64) (time.Time, bool) {
	minutes := n * unit
	date := dayDate(floorDiv(minutes, minutesADay))
	m := int(minutes - civilDay(date)*minutesADay)
	t := time.Date(date.Year(), date.Month(), date.Day(), m/60, m%60, 0, 0, p.loc)

	return t, civilDay(t) == civilDay(date) && t.Hour() == m/60 && t.Minute() == m%60
}

func (p rrulePlan) midnight(day int64) time.Time {
	t, _ := p.dayStart(dayDate(day))

	return t
}

// civilDay numbers the calendar date t shows, days since 1970-01-01.
func civilDay(t time.Time) int64 {
	return floorDiv(time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).Unix(), 24*60*60)
}

func dayDate(day int64) time.Time { return time.Unix(day*24*60*60, 0).UTC() }

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}

	return q
}

// pyWeekday numbers t's weekday from Monday, as rrule-go's WKST does.
func pyWeekday(t time.Time) int { return (int(t.Weekday()) + 6) % 7 }
