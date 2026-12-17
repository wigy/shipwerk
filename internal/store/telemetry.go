package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
)

// TelemetryToken is the token a project's apps send telemetry with.
type TelemetryToken struct {
	ProjectID int64
	Token     string
	CreatedBy string
	CreatedAt string
}

// TelemetryToken returns the project's token; ErrNotFound if it has none.
func (s *Store) TelemetryToken(ctx context.Context, projectID int64) (TelemetryToken, error) {
	t := TelemetryToken{ProjectID: projectID}
	err := s.db.QueryRowContext(ctx, `SELECT t.token, a.name, t.created_at FROM telemetry_tokens t
		JOIN actors a ON a.id = t.created_by WHERE t.project_id = ?`, projectID).Scan(&t.Token, &t.CreatedBy, &t.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

// EnsureTelemetryToken returns the project's token, making one if it has
// none.
func (s *Store) EnsureTelemetryToken(ctx context.Context, projectID, actorID int64) (string, error) {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO telemetry_tokens (project_id, token, created_by)
		VALUES (?, ?, ?) ON CONFLICT (project_id) DO NOTHING`, projectID, newTelemetryToken(), actorID); err != nil {
		return "", err
	}
	t, err := s.TelemetryToken(ctx, projectID)
	return t.Token, err
}

// ReplaceTelemetryToken gives the project a new token; the old one stops
// working. Apps get the new one when they are deployed again.
func (s *Store) ReplaceTelemetryToken(ctx context.Context, projectID, actorID int64) (string, error) {
	tok := newTelemetryToken()
	_, err := s.db.ExecContext(ctx, `INSERT INTO telemetry_tokens (project_id, token, created_by) VALUES (?, ?, ?)
		ON CONFLICT (project_id) DO UPDATE SET token = excluded.token, created_by = excluded.created_by,
		created_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`, projectID, tok, actorID)
	return tok, err
}

// TelemetryKinds are the kinds of telemetry a project keeps.
type TelemetryKinds struct {
	HTTP    bool // HTTP requests the app serves
	DB      bool // database queries
	Events  bool // business events
	Crashes bool // exceptions the app reports
}

// Any tells whether the project keeps any telemetry.
func (k TelemetryKinds) Any() bool { return k.HTTP || k.DB || k.Events || k.Crashes }

// Logs tells whether the app should export logs: for business events and
// crashes.
func (k TelemetryKinds) Logs() bool { return k.Events || k.Crashes }

// AllTelemetry is what a project keeps until someone chooses.
var AllTelemetry = TelemetryKinds{HTTP: true, DB: true, Events: true, Crashes: true}

// TelemetryProject is the project a token belongs to and what it keeps;
// ErrNotFound for an unknown token.
func (s *Store) TelemetryProject(ctx context.Context, token string) (int64, TelemetryKinds, error) {
	var id int64
	k := AllTelemetry
	err := s.db.QueryRowContext(ctx, `SELECT t.project_id, COALESCE(k.http, 1), COALESCE(k.db, 1), COALESCE(k.events, 1), COALESCE(k.crashes, 1)
		FROM telemetry_tokens t LEFT JOIN telemetry_settings k ON k.project_id = t.project_id
		WHERE t.token = ?`, token).Scan(&id, &k.HTTP, &k.DB, &k.Events, &k.Crashes)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, k, ErrNotFound
	}
	return id, k, err
}

// TelemetryKinds returns what the project keeps.
func (s *Store) TelemetryKinds(ctx context.Context, projectID int64) (TelemetryKinds, error) {
	k := AllTelemetry
	err := s.db.QueryRowContext(ctx, `SELECT http, db, events, crashes FROM telemetry_settings WHERE project_id = ?`, projectID).
		Scan(&k.HTTP, &k.DB, &k.Events, &k.Crashes)
	if errors.Is(err, sql.ErrNoRows) {
		return AllTelemetry, nil
	}
	return k, err
}

// SetTelemetryKinds chooses what the project keeps.
func (s *Store) SetTelemetryKinds(ctx context.Context, projectID int64, k TelemetryKinds, actorID int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO telemetry_settings (project_id, http, db, events, crashes, updated_by) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (project_id) DO UPDATE SET http = excluded.http, db = excluded.db, events = excluded.events, crashes = excluded.crashes,
		updated_by = excluded.updated_by, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`,
		projectID, k.HTTP, k.DB, k.Events, k.Crashes, actorID)
	return err
}

func newTelemetryToken() string {
	b := make([]byte, 24)
	rand.Read(b)
	return "swt_" + base64.RawURLEncoding.EncodeToString(b)
}
