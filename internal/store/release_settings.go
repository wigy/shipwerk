package store

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
)

// ReleaseSettings are a project's own release choices: the changelog file
// each release adds its notes to, and when automatic releases (the
// release_live checkpoint) may happen.
type ReleaseSettings struct {
	// Changelog is the file's path in the repository; empty: no changelog.
	Changelog string
	// Days are ISO weekday numbers (1 Monday … 7 Sunday) in order; empty:
	// every day.
	Days string
	// From and To are HH:MM; both empty: any time. From after To spans
	// midnight (22:00–02:00).
	From, To string
	// TZ is an IANA time zone; empty: the server's.
	TZ string
	// Outside also releases commits no job made on their own, once CI passed
	// on them.
	Outside bool
}

var clock = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// Validate checks and normalizes the settings.
func (rs *ReleaseSettings) Validate() error {
	rs.Changelog = strings.TrimSpace(rs.Changelog)
	rs.From, rs.To, rs.TZ = strings.TrimSpace(rs.From), strings.TrimSpace(rs.To), strings.TrimSpace(rs.TZ)
	if rs.Changelog != "" {
		clean := path.Clean(strings.TrimPrefix(rs.Changelog, "./"))
		if path.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.ContainsAny(clean, "\\\n\r\x00") || len(clean) > 200 {
			return ValidationError("changelog: a file in the repository, such as CHANGELOG.md")
		}
		rs.Changelog = clean
	}
	days := ""
	for d := '1'; d <= '7'; d++ {
		if strings.ContainsRune(rs.Days, d) {
			days += string(d)
		}
	}
	if strings.Trim(rs.Days, "1234567") != "" {
		return ValidationError("days: ISO weekday numbers 1–7")
	}
	if days == "1234567" {
		days = ""
	}
	rs.Days = days
	switch {
	case (rs.From == "") != (rs.To == ""):
		return ValidationError("release times: give both the start and the end, or neither")
	case rs.From != "" && (!clock.MatchString(rs.From) || !clock.MatchString(rs.To)):
		return ValidationError("release times: HH:MM, such as 03:00")
	case rs.From != "" && rs.From == rs.To:
		return ValidationError("release times: the end must differ from the start")
	}
	if _, err := rs.Location(); err != nil {
		return ValidationError("time zone: not one Shipwerk knows (use a name such as Europe/Helsinki)")
	}
	return nil
}

// Location is the settings' time zone.
func (rs ReleaseSettings) Location() (*time.Location, error) {
	if rs.TZ == "" {
		return time.Local, nil
	}
	return time.LoadLocation(rs.TZ)
}

// Limited reports whether releases are limited to certain times.
func (rs ReleaseSettings) Limited() bool { return rs.Days != "" || rs.From != "" }

// Open reports whether automatic releases may happen at now. A window
// that spans midnight belongs to the day it starts.
func (rs ReleaseSettings) Open(now time.Time) bool {
	loc, err := rs.Location()
	if err != nil {
		return false
	}
	t := now.In(loc)
	day := t
	if rs.From != "" {
		m := t.Hour()*60 + t.Minute()
		from, to := minutes(rs.From), minutes(rs.To)
		switch {
		case from < to && (m < from || m >= to):
			return false
		case from > to && m >= to && m < from:
			return false
		case from > to && m < to:
			day = t.AddDate(0, 0, -1) // after midnight: the window started yesterday
		}
	}
	if rs.Days == "" {
		return true
	}
	wd := int(day.Weekday())
	if wd == 0 {
		wd = 7
	}
	return strings.ContainsRune(rs.Days, rune('0'+wd))
}

func minutes(hhmm string) int {
	var h, m int
	fmt.Sscanf(hhmm, "%d:%d", &h, &m)
	return h*60 + m
}

var dayNames = []string{"", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}

// Window describes when automatic releases may happen, for people.
func (rs ReleaseSettings) Window() string {
	if !rs.Limited() {
		return "any time"
	}
	days := "every day"
	if rs.Days != "" {
		var names []string
		for _, d := range rs.Days {
			names = append(names, dayNames[d-'0'])
		}
		days = strings.Join(names, ", ")
	}
	at := ""
	if rs.From != "" {
		at = " " + rs.From + "–" + rs.To
	}
	tz := rs.TZ
	if tz == "" {
		tz = time.Local.String() + ", the server's time"
	}
	return days + at + " (" + tz + ")"
}

// ProjectReleaseSettings returns a project's release settings.
func (s *Store) ProjectReleaseSettings(ctx context.Context, projectID int64) (ReleaseSettings, error) {
	var rs ReleaseSettings
	err := s.db.QueryRowContext(ctx, `SELECT changelog_path, release_days, release_from, release_to, release_tz, release_outside FROM projects WHERE id = ?`,
		projectID).Scan(&rs.Changelog, &rs.Days, &rs.From, &rs.To, &rs.TZ, &rs.Outside)
	return rs, notFound(err)
}

// SetProjectReleaseSettings validates and stores a project's release
// settings.
func (s *Store) SetProjectReleaseSettings(ctx context.Context, projectID int64, rs ReleaseSettings) error {
	if err := rs.Validate(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE projects SET changelog_path = ?, release_days = ?, release_from = ?, release_to = ?, release_tz = ?, release_outside = ? WHERE id = ?`,
		rs.Changelog, rs.Days, rs.From, rs.To, rs.TZ, rs.Outside, projectID)
	return err
}
