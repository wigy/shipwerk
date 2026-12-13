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

// TelemetryProject is the project a token belongs to; ErrNotFound for an
// unknown token.
func (s *Store) TelemetryProject(ctx context.Context, token string) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT project_id FROM telemetry_tokens WHERE token = ?`, token).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

func newTelemetryToken() string {
	b := make([]byte, 24)
	rand.Read(b)
	return "swt_" + base64.RawURLEncoding.EncodeToString(b)
}
