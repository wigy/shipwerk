package store

import (
	"context"
	"database/sql"

	"github.com/wigy/shipwerk/internal/instrument"
)

// driverName is modernc's SQLite driver wrapped so that Shipwerk reports
// its queries when telemetry is on (internal/instrument).
const driverName = "sqlite+instrument"

func init() {
	db, err := sql.Open("sqlite", "")
	if err != nil {
		panic(err)
	}
	sql.Register(driverName, instrument.WrapDriver(db.Driver(), "sqlite"))
	db.Close()
}

// event reports a business event about a project once its change is
// stored; failed marks a failure. Nothing happens when telemetry is off.
func event(ctx context.Context, failed bool, name string, projectID int64, attrs ...instrument.KV) {
	if !instrument.Enabled() {
		return
	}
	attrs = append([]instrument.KV{{Key: "shipwerk.project_id", Value: projectID}}, attrs...)
	if failed {
		instrument.FailEvent(ctx, name, attrs...)
	} else {
		instrument.Event(ctx, name, attrs...)
	}
}

// committed reports an event after tx commits.
func committed(ctx context.Context, tx *sql.Tx, name string, projectID int64, attrs ...instrument.KV) error {
	if err := tx.Commit(); err != nil {
		return err
	}
	event(ctx, false, name, projectID, attrs...)
	return nil
}
