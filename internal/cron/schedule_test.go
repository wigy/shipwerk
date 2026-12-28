package cron

import (
	"testing"
	"time"
)

func TestSchedule(t *testing.T) {
	hel, err := time.LoadLocation("Europe/Helsinki")
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, hel)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct{ expr, from, want string }{
		{"30 3 * * *", "2026-12-28 03:29", "2026-12-28 03:30"},
		{"30 3 * * *", "2026-12-28 03:30", "2026-12-29 03:30"},
		{"*/15 * * * *", "2026-12-28 10:46", "2026-12-28 11:00"},
		{"0 9-17/4 * * 1-5", "2026-12-26 12:00", "2026-12-28 09:00"}, // Saturday to Monday
		{"0 0 1 * *", "2026-12-28 10:00", "2027-01-01 00:00"},
		{"0 0 * * 7", "2026-12-28 10:00", "2027-01-03 00:00"},
		{"0 0 13 * 5", "2026-12-28 10:00", "2027-01-01 00:00"}, // the 13th or a Friday
		{"0 0 29 2 *", "2026-12-28 10:00", "2028-02-29 00:00"},
		{"5,10 4 * * *", "2026-12-28 04:05", "2026-12-28 04:10"},
		{"30 3 * * *", "2027-03-27 12:00", "2027-03-29 03:30"}, // 03:30 doesn't exist on the 28th
	} {
		s, err := ParseSchedule(c.expr)
		if err != nil {
			t.Errorf("%s: %v", c.expr, err)
			continue
		}
		if got := s.Next(at(c.from)); !got.Equal(at(c.want)) {
			t.Errorf("%s after %s: %s, want %s", c.expr, c.from, got, c.want)
		}
	}
	for _, bad := range []string{"", "* * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "a * * * *", "*/0 * * * *", "5-1 * * * *", "0 0 30 2 *", "1- * * * *"} {
		if _, err := ParseSchedule(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
