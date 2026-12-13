package telemetry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Bounds are the upper ends (milliseconds) of the latency histogram's
// buckets; a last bucket holds everything slower.
var Bounds = []float64{1, 2, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000}

const (
	// maxNames bounds the distinct names per project, kind and minute; the
	// rest are counted as OtherName (an app that puts ids in its routes).
	maxNames = 300
	// OtherName collects names over maxNames.
	OtherName = "(other)"
	// maxEvents bounds the business events kept per rollup; the rest are
	// only counted.
	maxEvents = 20
)

// Collector aggregates records in memory and writes them to the database
// every FlushEvery, from one goroutine (Run). Submit never blocks: when the
// queue is full it refuses, and the receiver answers 503 so the app's
// exporter retries later or drops the data.
type Collector struct {
	DB         *DB
	FlushEvery time.Duration // default 10s
	// KeepRollups and KeepSamples are how long rollups and samples (and
	// events) are kept; defaults 90 and 14 days.
	KeepRollups, KeepSamples time.Duration
	Now                      func() time.Time

	in      chan []Record
	sync    chan chan error
	dropped atomic.Int64
	pending map[rollupKey]*rollup
	names   map[nameKey]int
	pruned  time.Time
}

type rollupKey struct {
	project            int64
	minute             int64
	env, version, kind string
	name               string
}

type nameKey struct {
	project int64
	minute  int64
	kind    string
}

type rollup struct {
	count, errors int64
	totalMS       float64
	maxMS         float64
	buckets       []int64
	slowest       *Record
	firstError    *Record
	events        []Record
}

// NewCollector makes a collector with a queue of queue batches.
func NewCollector(db *DB, queue int) *Collector {
	return &Collector{DB: db, in: make(chan []Record, queue), sync: make(chan chan error),
		pending: map[rollupKey]*rollup{}, names: map[nameKey]int{}}
}

// Submit queues records; false when the queue is full.
func (c *Collector) Submit(recs []Record) bool {
	if len(recs) == 0 {
		return true
	}
	select {
	case c.in <- recs:
		return true
	default:
		c.dropped.Add(int64(len(recs)))
		return false
	}
}

// Dropped counts records refused because the queue was full.
func (c *Collector) Dropped() int64 { return c.dropped.Load() }

// Sync waits until everything submitted before it is written (for tests).
func (c *Collector) Sync(ctx context.Context) error {
	done := make(chan error, 1)
	select {
	case c.sync <- done:
	case <-ctx.Done():
		return ctx.Err()
	}
	return <-done
}

func (c *Collector) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Run collects until ctx ends, then writes what is pending and returns.
func (c *Collector) Run(ctx context.Context) {
	every := c.FlushEvery
	if every == 0 {
		every = 10 * time.Second
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case recs := <-c.in:
			c.add(recs)
		case <-tick.C:
			c.flushLogged()
		case done := <-c.sync:
			c.drain()
			done <- c.flush(context.Background())
		case <-ctx.Done():
			c.drain()
			c.flushLogged()
			return
		}
	}
}

// drain takes what is queued now.
func (c *Collector) drain() {
	for {
		select {
		case recs := <-c.in:
			c.add(recs)
		default:
			return
		}
	}
}

func (c *Collector) flushLogged() {
	if err := c.flush(context.Background()); err != nil {
		log.Printf("telemetry: %v", err)
	}
}

func (c *Collector) keepRollups() time.Duration {
	if c.KeepRollups == 0 {
		return 90 * 24 * time.Hour
	}
	return c.KeepRollups
}

func (c *Collector) keepSamples() time.Duration {
	if c.KeepSamples == 0 {
		return 14 * 24 * time.Hour
	}
	return c.KeepSamples
}

func (c *Collector) add(recs []Record) {
	now := c.now()
	for i := range recs {
		r := recs[i]
		// A clock far off on the app's side files the record under now.
		if r.At.IsZero() || r.At.After(now.Add(5*time.Minute)) || r.At.Before(now.Add(-c.keepSamples())) {
			r.At = now
		}
		minute := r.At.Unix() / 60
		k := rollupKey{project: r.ProjectID, minute: minute, env: r.Env, version: r.Version, kind: r.Kind, name: r.Name}
		ru := c.pending[k]
		if ru == nil {
			nk := nameKey{r.ProjectID, minute, r.Kind}
			if c.names[nk] >= maxNames {
				k.name, r.Name = OtherName, OtherName
				ru = c.pending[k]
			}
			if ru == nil {
				c.names[nk]++
				ru = &rollup{buckets: make([]int64, len(Bounds)+1)}
				c.pending[k] = ru
			}
		}
		ms := float64(r.Duration) / float64(time.Millisecond)
		ru.count++
		ru.totalMS += ms
		ru.maxMS = max(ru.maxMS, ms)
		ru.buckets[bucket(ms)]++
		if r.Error {
			ru.errors++
		}
		if r.Kind == KindEvent {
			if len(ru.events) < maxEvents {
				ru.events = append(ru.events, r)
			}
			continue
		}
		if ru.slowest == nil || r.Duration > ru.slowest.Duration {
			ru.slowest = &r
		}
		if r.Error && ru.firstError == nil {
			ru.firstError = &r
		}
	}
}

func bucket(ms float64) int {
	for i, b := range Bounds {
		if ms <= b {
			return i
		}
	}
	return len(Bounds)
}

// flush writes the pending rollups and samples in one transaction, and
// removes expired data about once an hour.
func (c *Collector) flush(ctx context.Context) error {
	now := c.now()
	if len(c.pending) > 0 {
		if err := c.write(ctx); err != nil {
			if len(c.pending) > 50000 { // the database keeps failing: don't grow without bound
				c.pending, c.names = map[rollupKey]*rollup{}, map[nameKey]int{}
			}
			return err // kept pending; tried again next time
		}
	}
	c.pending, c.names = map[rollupKey]*rollup{}, map[nameKey]int{}
	if now.Sub(c.pruned) > time.Hour {
		c.pruned = now
		if err := c.DB.prune(ctx, now.Add(-c.keepRollups()), now.Add(-c.keepSamples())); err != nil {
			return err
		}
	}
	return nil
}

func (c *Collector) write(ctx context.Context) error {
	tx, err := c.DB.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, ru := range c.pending {
		var old string
		err := tx.QueryRowContext(ctx, `SELECT buckets FROM rollups WHERE project_id = ? AND minute = ? AND env = ? AND version = ?
			AND kind = ? AND name = ?`, k.project, k.minute, k.env, k.version, k.kind, k.name).Scan(&old)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		buckets := addBuckets(parseBuckets(old), ru.buckets)
		if _, err := tx.ExecContext(ctx, `INSERT INTO rollups (project_id, minute, env, version, kind, name, count, errors, total_ms, max_ms, buckets)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (project_id, minute, env, version, kind, name) DO UPDATE SET count = count + excluded.count,
			errors = errors + excluded.errors, total_ms = total_ms + excluded.total_ms, max_ms = MAX(max_ms, excluded.max_ms),
			buckets = excluded.buckets`,
			k.project, k.minute, k.env, k.version, k.kind, k.name, ru.count, ru.errors, ru.totalMS, ru.maxMS, formatBuckets(buckets)); err != nil {
			return err
		}
		samples := ru.events
		if ru.slowest != nil {
			samples = append(samples, *ru.slowest)
		}
		if ru.firstError != nil && ru.firstError != ru.slowest {
			samples = append(samples, *ru.firstError)
		}
		for _, r := range samples {
			a, _ := json.Marshal(r.Attrs)
			if r.Attrs == nil {
				a = []byte("{}")
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO samples (project_id, at, env, version, kind, name, duration_ms, error, detail, attrs, trace_id)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, r.ProjectID, r.At.UnixMilli(), r.Env, r.Version, r.Kind, r.Name,
				float64(r.Duration)/float64(time.Millisecond), r.Error, r.Detail, string(a), r.TraceID); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (d *DB) prune(ctx context.Context, rollupsBefore, samplesBefore time.Time) error {
	if _, err := d.db.ExecContext(ctx, `DELETE FROM rollups WHERE minute < ?`, rollupsBefore.Unix()/60); err != nil {
		return err
	}
	_, err := d.db.ExecContext(ctx, `DELETE FROM samples WHERE at < ?`, samplesBefore.UnixMilli())
	return err
}

func parseBuckets(s string) []int64 {
	out := make([]int64, len(Bounds)+1)
	if s == "" {
		return out
	}
	for i, f := range strings.Split(s, ",") {
		if i < len(out) {
			out[i], _ = strconv.ParseInt(f, 10, 64)
		}
	}
	return out
}

func addBuckets(a, b []int64) []int64 {
	for i := range a {
		if i < len(b) {
			a[i] += b[i]
		}
	}
	return a
}

func formatBuckets(b []int64) string {
	parts := make([]string, len(b))
	for i, n := range b {
		parts[i] = strconv.FormatInt(n, 10)
	}
	return strings.Join(parts, ",")
}
