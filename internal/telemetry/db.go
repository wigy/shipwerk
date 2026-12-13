// Package telemetry receives what projects' apps report over OpenTelemetry
// (OTLP over HTTP) and keeps it in its own SQLite file, apart from
// Shipwerk's database: telemetry writes don't compete with Shipwerk's
// own, it has its own retention, and losing it loses nothing that matters.
//
// Nothing is stored per request. HTTP server spans, database spans and
// business events are rolled up per minute by environment, version, kind
// and name (count, errors, total and max duration, a latency histogram),
// and a few samples are kept: the slowest record and the first error of
// each rollup, and business events up to a limit.
package telemetry

import (
	"context"
	"database/sql"
	"fmt"

	_ "modernc.org/sqlite"
)

// DB is the telemetry database.
type DB struct {
	db *sql.DB
}

// schema is applied in order; PRAGMA user_version counts the applied steps.
// Add new steps at the end, never change one.
var schema = []string{
	`CREATE TABLE rollups (
		project_id INTEGER NOT NULL,
		minute     INTEGER NOT NULL, -- Unix time / 60
		env        TEXT    NOT NULL,
		version    TEXT    NOT NULL,
		kind       TEXT    NOT NULL,
		name       TEXT    NOT NULL,
		count      INTEGER NOT NULL,
		errors     INTEGER NOT NULL,
		total_ms   REAL    NOT NULL,
		max_ms     REAL    NOT NULL,
		buckets    TEXT    NOT NULL, -- counts per Bounds bucket, comma separated
		PRIMARY KEY (project_id, minute, env, version, kind, name)
	) WITHOUT ROWID;
	CREATE INDEX rollups_kind ON rollups(project_id, kind, minute);
	CREATE TABLE samples (
		id          INTEGER PRIMARY KEY,
		project_id  INTEGER NOT NULL,
		at          INTEGER NOT NULL, -- Unix milliseconds
		env         TEXT    NOT NULL,
		version     TEXT    NOT NULL,
		kind        TEXT    NOT NULL,
		name        TEXT    NOT NULL,
		duration_ms REAL    NOT NULL,
		error       INTEGER NOT NULL,
		detail      TEXT    NOT NULL,
		attrs       TEXT    NOT NULL, -- JSON object
		trace_id    TEXT    NOT NULL
	);
	CREATE INDEX samples_name ON samples(project_id, kind, name, at);
	CREATE INDEX samples_at ON samples(at);`,
}

// Open opens (creating if needed) the telemetry database at path.
func Open(ctx context.Context, path string) (*DB, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		db.Close()
		return nil, err
	}
	for i := version; i < len(schema); i++ {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			db.Close()
			return nil, err
		}
		_, err = tx.ExecContext(ctx, schema[i])
		if err == nil {
			_, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1))
		}
		if err == nil {
			err = tx.Commit()
		}
		if err != nil {
			tx.Rollback()
			db.Close()
			return nil, fmt.Errorf("telemetry schema %d: %w", i+1, err)
		}
	}
	return &DB{db: db}, nil
}

func (d *DB) Close() error { return d.db.Close() }
