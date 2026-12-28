// Package cron does a project's scheduled work inside Shipwerk: it calls
// the project's apps and gives the service agent tasks, such as a daily
// audit of the code.
package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a parsed cron expression: minute, hour, day of month, month
// and day of week.
type Schedule struct {
	minute, hour, dom, month, dow uint64 // a bit per allowed value
	anyDom, anyDow                bool
}

// ParseSchedule reads five cron fields: numbers, * , ranges (1-5), lists
// (1,3) and steps (*/15). Sunday is 0 or 7.
func ParseSchedule(s string) (Schedule, error) {
	f := strings.Fields(s)
	if len(f) != 5 {
		return Schedule{}, fmt.Errorf("a schedule has five fields: minute, hour, day of month, month and day of week, such as 30 3 * * *")
	}
	var out Schedule
	for i, p := range []struct {
		name     string
		min, max int
		to       *uint64
	}{{"minute", 0, 59, &out.minute}, {"hour", 0, 23, &out.hour}, {"day of month", 1, 31, &out.dom},
		{"month", 1, 12, &out.month}, {"day of week", 0, 7, &out.dow}} {
		bits, err := field(f[i], p.min, p.max)
		if err != nil {
			return Schedule{}, fmt.Errorf("%s: %v", p.name, err)
		}
		*p.to = bits
	}
	if out.dow&(1<<7) != 0 {
		out.dow |= 1
	}
	// As in cron, a field that starts with * doesn't choose days.
	out.anyDom, out.anyDow = strings.HasPrefix(f[2], "*"), strings.HasPrefix(f[4], "*")
	if out.Next(time.Now()).IsZero() {
		return Schedule{}, fmt.Errorf("no such day ever comes")
	}
	return out, nil
}

func field(s string, lo, hi int) (uint64, error) {
	var bits uint64
	for _, part := range strings.Split(s, ",") {
		rng, stepText, stepped := strings.Cut(part, "/")
		step := 1
		if stepped {
			n, err := strconv.Atoi(stepText)
			if err != nil || n < 1 || n > hi {
				return 0, fmt.Errorf("%q isn't a step", part)
			}
			step = n
		}
		from, to := lo, hi
		if rng != "*" {
			a, b, isRange := strings.Cut(rng, "-")
			var err error
			if from, err = strconv.Atoi(a); err != nil {
				return 0, fmt.Errorf("%q isn't a number from %d to %d", part, lo, hi)
			}
			switch {
			case isRange:
				if to, err = strconv.Atoi(b); err != nil {
					return 0, fmt.Errorf("%q isn't a range", part)
				}
			case !stepped:
				to = from
			}
		}
		if from < lo || to > hi || from > to {
			return 0, fmt.Errorf("%q isn't from %d to %d", part, lo, hi)
		}
		for v := from; v <= to; v += step {
			bits |= 1 << v
		}
	}
	return bits, nil
}

// Next is the first time after t that the schedule names, in t's location;
// zero if there is none within five years. A time that the change to summer
// time skips doesn't come that day.
func (s Schedule) Next(t time.Time) time.Time {
	end := t.AddDate(5, 0, 0)
	t = t.Truncate(time.Minute).Add(time.Minute)
	for t.Before(end) {
		switch {
		case s.month&(1<<int(t.Month())) == 0 || !s.day(t):
			t = later(t, time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, t.Location()))
		case s.hour&(1<<t.Hour()) == 0:
			t = t.Add(time.Duration(60-t.Minute()) * time.Minute)
		case s.minute&(1<<t.Minute()) == 0:
			t = t.Add(time.Minute)
		default:
			return t
		}
	}
	return time.Time{}
}

// later is next, or an hour after t where a time change at midnight would
// send next back.
func later(t, next time.Time) time.Time {
	if next.After(t) {
		return next
	}
	return t.Add(time.Hour)
}

// day tells whether the schedule names t's day: with both a day of month
// and a day of week, either is enough, as in cron.
func (s Schedule) day(t time.Time) bool {
	dom, dow := s.dom&(1<<t.Day()) != 0, s.dow&(1<<int(t.Weekday())) != 0
	if s.anyDom || s.anyDow {
		return dom && dow
	}
	return dom || dow
}
