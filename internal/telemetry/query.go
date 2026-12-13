package telemetry

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

// Filter selects rollups and samples. Empty Env or Version means all.
type Filter struct {
	ProjectID int64
	Since     time.Time
	Env       string
	Version   string
	Kind      string
	Name      string // empty: every name
}

func (f Filter) where() (string, []any) {
	w := []string{"project_id = ?", "kind = ?", "minute >= ?"}
	args := []any{f.ProjectID, f.Kind, f.Since.Unix() / 60}
	if f.Env != "" {
		w, args = append(w, "env = ?"), append(args, f.Env)
	}
	if f.Version != "" {
		w, args = append(w, "version = ?"), append(args, f.Version)
	}
	if f.Name != "" {
		w, args = append(w, "name = ?"), append(args, f.Name)
	}
	return strings.Join(w, " AND "), args
}

// Stat is how one name (route, query, event) did.
type Stat struct {
	Kind    string
	Name    string
	Version string // set by VersionStats
	Count   int64
	Errors  int64
	TotalMS float64
	MaxMS   float64
	Buckets []int64
	First   time.Time // first and last minute seen
	Last    time.Time
}

// AvgMS is the mean duration.
func (s Stat) AvgMS() float64 {
	if s.Count == 0 {
		return 0
	}
	return s.TotalMS / float64(s.Count)
}

// P95MS estimates the 95th percentile from the histogram.
func (s Stat) P95MS() float64 { return s.Percentile(0.95) }

// Percentile estimates the q-th quantile (0 < q < 1) from the histogram,
// interpolating within the bucket it falls in; never more than MaxMS.
func (s Stat) Percentile(q float64) float64 {
	var total int64
	for _, n := range s.Buckets {
		total += n
	}
	if total == 0 {
		return 0
	}
	target := q * float64(total)
	var seen float64
	for i, n := range s.Buckets {
		if n == 0 {
			continue
		}
		if seen+float64(n) >= target {
			lo, hi := 0.0, s.MaxMS
			if i > 0 {
				lo = Bounds[i-1]
			}
			if i < len(Bounds) {
				hi = min(Bounds[i], s.MaxMS)
			}
			if hi < lo {
				return s.MaxMS
			}
			return lo + (hi-lo)*(target-seen)/float64(n)
		}
		seen += float64(n)
	}
	return s.MaxMS
}

// ErrorRate is the share of failed records, 0–1.
func (s Stat) ErrorRate() float64 {
	if s.Count == 0 {
		return 0
	}
	return float64(s.Errors) / float64(s.Count)
}

// Stats sums the filter's rollups by name, the most total time first (by
// count for events).
func (d *DB) Stats(ctx context.Context, f Filter) ([]Stat, error) {
	return d.stats(ctx, f, "name")
}

// VersionStats sums one name's rollups by version, the newest first.
func (d *DB) VersionStats(ctx context.Context, f Filter) ([]Stat, error) {
	return d.stats(ctx, f, "version")
}

func (d *DB) stats(ctx context.Context, f Filter, by string) ([]Stat, error) {
	where, args := f.where()
	rows, err := d.db.QueryContext(ctx, `SELECT name, version, count, errors, total_ms, max_ms, buckets, minute FROM rollups WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]*Stat{}
	var keys []string
	for rows.Next() {
		var name, version, buckets string
		var count, errs, minute int64
		var total, maxMS float64
		if err := rows.Scan(&name, &version, &count, &errs, &total, &maxMS, &buckets, &minute); err != nil {
			return nil, err
		}
		k := name
		if by == "version" {
			k = version
		}
		st := m[k]
		at := time.Unix(minute*60, 0).UTC()
		if st == nil {
			st = &Stat{Kind: f.Kind, Name: name, Buckets: make([]int64, len(Bounds)+1), First: at, Last: at}
			if by == "version" {
				st.Version = version
			}
			m[k] = st
			keys = append(keys, k)
		}
		st.Count += count
		st.Errors += errs
		st.TotalMS += total
		st.MaxMS = max(st.MaxMS, maxMS)
		addBuckets(st.Buckets, parseBuckets(buckets))
		if at.Before(st.First) {
			st.First = at
		}
		if at.After(st.Last) {
			st.Last = at
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Stat, 0, len(keys))
	for _, k := range keys {
		out = append(out, *m[k])
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		switch {
		case by == "version":
			if !a.Last.Equal(b.Last) {
				return a.Last.After(b.Last)
			}
			return a.Version > b.Version
		case f.Kind == KindEvent && a.Count != b.Count:
			return a.Count > b.Count
		case a.TotalMS != b.TotalMS:
			return a.TotalMS > b.TotalMS
		}
		return a.Name < b.Name
	})
	return out, nil
}

// Sample is a kept record: a slow one, an error or a business event.
type Sample struct {
	At         time.Time
	Env        string
	Version    string
	Kind       string
	Name       string
	DurationMS float64
	Error      bool
	Detail     string
	Attrs      map[string]string
	TraceID    string
}

// Samples returns the filter's samples, the newest first (or the slowest
// first with slowest), at most limit.
func (d *DB) Samples(ctx context.Context, f Filter, slowest bool, limit int) ([]Sample, error) {
	where, args := f.where()
	where = strings.Replace(where, "minute >= ?", "at >= ?", 1)
	args[2] = f.Since.UnixMilli()
	order := "at DESC"
	if slowest {
		order = "duration_ms DESC, at DESC"
	}
	rows, err := d.db.QueryContext(ctx, `SELECT at, env, version, kind, name, duration_ms, error, detail, attrs, trace_id
		FROM samples WHERE `+where+` ORDER BY `+order+` LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Sample
	for rows.Next() {
		var s Sample
		var at int64
		var attrs string
		if err := rows.Scan(&at, &s.Env, &s.Version, &s.Kind, &s.Name, &s.DurationMS, &s.Error, &s.Detail, &attrs, &s.TraceID); err != nil {
			return nil, err
		}
		s.At = time.UnixMilli(at).UTC()
		json.Unmarshal([]byte(attrs), &s.Attrs)
		out = append(out, s)
	}
	return out, rows.Err()
}

// Seen is what a project has reported: environments and versions (the
// most recent first), and when data last arrived.
type Seen struct {
	Envs     []string
	Versions []string
	Last     time.Time
}

// Seen lists the project's environments and versions since since.
func (d *DB) Seen(ctx context.Context, projectID int64, since time.Time) (Seen, error) {
	var s Seen
	rows, err := d.db.QueryContext(ctx, `SELECT env, version, MAX(minute) FROM rollups WHERE project_id = ? AND minute >= ?
		GROUP BY env, version ORDER BY MAX(minute) DESC, version DESC`, projectID, since.Unix()/60)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	envs, versions := map[string]bool{}, map[string]bool{}
	for rows.Next() {
		var env, version string
		var minute int64
		if err := rows.Scan(&env, &version, &minute); err != nil {
			return s, err
		}
		if at := time.Unix(minute*60, 0).UTC(); at.After(s.Last) {
			s.Last = at
		}
		if !envs[env] {
			envs[env] = true
			s.Envs = append(s.Envs, env)
		}
		if !versions[version] {
			versions[version] = true
			s.Versions = append(s.Versions, version)
		}
	}
	return s, rows.Err()
}
