package store

import (
	"testing"
	"time"
)

func TestReleaseSettingsOpen(t *testing.T) {
	hel, _ := time.LoadLocation("Europe/Helsinki")
	at := func(day, hour, min int) time.Time { return time.Date(2026, 12, day, hour, min, 0, 0, hel) } // the 21st is a Monday
	rs := ReleaseSettings{Days: "531", From: "22:00", To: "02:00", TZ: "Europe/Helsinki"}
	if err := rs.Validate(); err != nil || rs.Days != "135" {
		t.Fatalf("%v %q", err, rs.Days)
	}
	for _, c := range []struct {
		t    time.Time
		open bool
	}{
		{at(21, 22, 0), true},   // Monday 22:00
		{at(22, 1, 59), true},   // Tuesday 01:59: Monday's window
		{at(22, 2, 0), false},   // it ended
		{at(22, 23, 0), false},  // Tuesday
		{at(24, 0, 30), true},   // Thursday 00:30: Wednesday's window
		{at(25, 0, 30), false},  // Friday 00:30: Thursday's
		{at(25, 21, 59), false}, // not yet
		{at(25, 22, 0).UTC(), true},
	} {
		if got := rs.Open(c.t); got != c.open {
			t.Errorf("%s: %v", c.t, got)
		}
	}
	day := ReleaseSettings{From: "09:00", To: "17:00", TZ: "Europe/Helsinki"}
	if !day.Open(at(26, 9, 0)) || day.Open(at(26, 17, 0)) || !(ReleaseSettings{}).Open(at(26, 3, 0)) {
		t.Error("daytime window")
	}
	for name, bad := range map[string]ReleaseSettings{
		"half a range": {From: "09:00"},
		"bad time":     {From: "9", To: "10:00"},
		"empty range":  {From: "09:00", To: "09:00"},
		"bad day":      {Days: "18"},
		"bad zone":     {TZ: "Mars/Olympus"},
		"outside repo": {Changelog: "../x.md"},
		"absolute":     {Changelog: "/etc/x"},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	every := ReleaseSettings{Days: "1234567", Changelog: "./docs/CHANGES.md"}
	if err := every.Validate(); err != nil || every.Days != "" || every.Changelog != "docs/CHANGES.md" || every.Limited() {
		t.Errorf("%+v %v", every, err)
	}
}
