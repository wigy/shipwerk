package telemetry

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// BriefOptions choose what a brief covers.
type BriefOptions struct {
	// Since is where the period starts; zero means the last 7 days.
	Since time.Time
	// Env is the environment; empty picks production, else qa, else all.
	Env string
	// Version limits the brief to one build (e.g. the one QA tests); empty
	// covers all and compares the latest version with the one before.
	Version string
	// Limit is the most rows per list (default 10).
	Limit int
}

// briefNameLen bounds names in a brief, to keep prompts small.
const briefNameLen = 160

// Brief describes for an agent's prompt what the project's running app
// reported: its routes and queries by total time with errors and
// latency, what fails, what got slower in the latest version, and its
// business events by count. Only names (routes, query shapes, event names)
// and numbers: no attribute values or sampled statements. "" when nothing
// was reported, or d is nil.
func (d *DB) Brief(ctx context.Context, projectID int64, o BriefOptions) (string, error) {
	if d == nil {
		return "", nil
	}
	if o.Since.IsZero() {
		o.Since = time.Now().Add(-7 * 24 * time.Hour)
	}
	if o.Limit == 0 {
		o.Limit = 10
	}
	seen, err := d.Seen(ctx, projectID, o.Since)
	if err != nil || seen.Last.IsZero() {
		return "", err
	}
	if o.Env == "" {
		for _, e := range []string{"production", "qa"} {
			if slices.Contains(seen.Envs, e) {
				o.Env = e
				break
			}
		}
	}
	stats := map[string][]Stat{}
	for _, kind := range Kinds {
		if stats[kind], err = d.Stats(ctx, Filter{ProjectID: projectID, Since: o.Since, Env: o.Env, Version: o.Version, Kind: kind}); err != nil {
			return "", err
		}
	}
	if len(stats[KindHTTP])+len(stats[KindDB])+len(stats[KindEvent])+len(stats[KindCrash]) == 0 {
		return "", nil
	}

	var b strings.Builder
	where := "all environments"
	if o.Env != "" {
		where = "the " + o.Env + " environment"
	}
	fmt.Fprintf(&b, "Reported by the running app over OpenTelemetry since %s UTC, in %s", o.Since.UTC().Format("2006-01-02 15:04"), where)
	versions, err := d.versions(ctx, projectID, o)
	if err != nil {
		return "", err
	}
	if o.Version != "" {
		fmt.Fprintf(&b, ", version %s", o.Version)
	} else if len(versions) > 0 {
		fmt.Fprintf(&b, " (versions, newest first: %s)", strings.Join(versions, ", "))
	}
	b.WriteString(". Durations are per call; p95 is the 95th percentile. Queries are shown with their values replaced by ?.\n")

	table := func(heading, col string, rows []Stat) {
		if len(rows) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n### %s\n\n| %s | Calls | Errors | Avg | p95 | Max |\n|---|---:|---:|---:|---:|---:|\n", heading, col)
		for _, s := range rows[:min(len(rows), o.Limit)] {
			fmt.Fprintf(&b, "| `%s` | %d | %s | %s | %s | %s |\n", cell(s.Name), s.Count, errorCell(s), ms(s.AvgMS()), ms(s.P95MS()), ms(s.MaxMS))
		}
		if len(rows) > o.Limit {
			fmt.Fprintf(&b, "\n%d more not shown.\n", len(rows)-o.Limit)
		}
	}
	table("HTTP routes, by total time", "Route", stats[KindHTTP])
	table("Database queries, by total time", "Query", stats[KindDB])

	var failing []Stat
	for _, kind := range []string{KindHTTP, KindDB} {
		for _, s := range stats[kind] {
			if s.Errors > 0 {
				failing = append(failing, s)
			}
		}
	}
	slices.SortFunc(failing, func(a, c Stat) int { return int(c.Errors - a.Errors) })
	if len(failing) > 0 {
		b.WriteString("\n### Failing\n\n")
		for _, s := range failing[:min(len(failing), o.Limit)] {
			fmt.Fprintf(&b, "- `%s`: %d of %d failed (%s)\n", cell(s.Name), s.Errors, s.Count, pct(s.ErrorRate()))
		}
	}

	if o.Version == "" {
		if lines, err := d.regressions(ctx, projectID, o, versions); err != nil {
			return "", err
		} else if len(lines) > 0 {
			b.WriteString("\n### Slower in the latest version\n\n" + strings.Join(lines[:min(len(lines), o.Limit)], "\n") + "\n")
		}
	}

	if cr := stats[KindCrash]; len(cr) > 0 {
		b.WriteString("\n### Crashes (exceptions the app reported), by count\n\n")
		for _, s := range cr[:min(len(cr), o.Limit)] {
			fmt.Fprintf(&b, "- `%s`: %d\n", cell(s.Name), s.Count)
		}
		if len(cr) > o.Limit {
			fmt.Fprintf(&b, "\n%d more not shown.\n", len(cr)-o.Limit)
		}
	}

	if ev := stats[KindEvent]; len(ev) > 0 {
		b.WriteString("\n### Business events, by count\n\n")
		for _, s := range ev[:min(len(ev), o.Limit)] {
			line := fmt.Sprintf("- `%s`: %d", cell(s.Name), s.Count)
			if s.Errors > 0 {
				line += fmt.Sprintf(" (%d failures)", s.Errors)
			}
			b.WriteString(line + "\n")
		}
		if len(ev) > o.Limit {
			fmt.Fprintf(&b, "\n%d more not shown.\n", len(ev)-o.Limit)
		}
	}
	return b.String(), nil
}

// versions are the named versions reported in o's environment and period,
// the most recently seen first.
func (d *DB) versions(ctx context.Context, projectID int64, o BriefOptions) ([]string, error) {
	q := `SELECT version FROM rollups WHERE project_id = ? AND minute >= ? AND version != ''`
	args := []any{projectID, o.Since.Unix() / 60}
	if o.Env != "" {
		q, args = q+` AND env = ?`, append(args, o.Env)
	}
	rows, err := d.db.QueryContext(ctx, q+` GROUP BY version ORDER BY MAX(minute) DESC, version DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// regressions compares the latest version's p95 with the one before, for
// routes and queries with enough calls in both: 20% and 5 ms slower or
// more.
func (d *DB) regressions(ctx context.Context, projectID int64, o BriefOptions, versions []string) ([]string, error) {
	if len(versions) < 2 {
		return nil, nil
	}
	latest, prev := versions[0], versions[1]
	var lines []string
	for _, kind := range []string{KindHTTP, KindDB} {
		f := Filter{ProjectID: projectID, Since: o.Since, Env: o.Env, Kind: kind}
		f.Version = latest
		now, err := d.Stats(ctx, f)
		if err != nil {
			return nil, err
		}
		f.Version = prev
		before, err := d.Stats(ctx, f)
		if err != nil {
			return nil, err
		}
		base := map[string]Stat{}
		for _, s := range before {
			base[s.Name] = s
		}
		for _, s := range now {
			old, ok := base[s.Name]
			if !ok || s.Count < 10 || old.Count < 10 || old.P95MS() == 0 {
				continue
			}
			if p, q := s.P95MS(), old.P95MS(); p >= q*1.2 && p-q >= 5 {
				lines = append(lines, fmt.Sprintf("- `%s`: p95 %s in %s, %s in %s (+%s)", cell(s.Name), ms(p), latest, ms(q), prev, pct(p/q-1)))
			}
		}
	}
	return lines, nil
}

// cell keeps a name on one table row.
func cell(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.ReplaceAll(strings.ReplaceAll(truncate(s, briefNameLen), "|", "\\|"), "`", "'")
}

func errorCell(s Stat) string {
	if s.Errors == 0 {
		return "0"
	}
	return fmt.Sprintf("%d (%s)", s.Errors, pct(s.ErrorRate()))
}

func ms(v float64) string {
	switch {
	case v < 10:
		return fmt.Sprintf("%.1f ms", v)
	case v < 1000:
		return fmt.Sprintf("%.0f ms", v)
	}
	return fmt.Sprintf("%.2f s", v/1000)
}

func pct(f float64) string {
	if f < 0.1 {
		return fmt.Sprintf("%.1f%%", f*100)
	}
	return fmt.Sprintf("%.0f%%", f*100)
}
