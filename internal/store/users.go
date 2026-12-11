package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

// ActorByEmail returns the human actor that signs in with email.
func (s *Store) ActorByEmail(ctx context.Context, email string) (Actor, error) {
	var a Actor
	err := s.db.QueryRowContext(ctx, `SELECT id, name, kind, COALESCE(email, '') FROM actors WHERE email = ?`,
		strings.ToLower(email)).Scan(&a.ID, &a.Name, &a.Kind, &a.Email)
	return a, notFound(err)
}

// SignInActor returns the actor for a signed-in email, creating a human
// actor named by the email the first time. claim, if set, is the name of a
// human actor without an email that this email takes over instead (the
// server's default actor, so earlier work stays attributed to its owner).
func (s *Store) SignInActor(ctx context.Context, email, claim string) (Actor, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return Actor{}, ValidationError("no email")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Actor{}, err
	}
	defer tx.Rollback()
	var a Actor
	err = tx.QueryRowContext(ctx, `SELECT id, name, kind, email FROM actors WHERE email = ?`, email).
		Scan(&a.ID, &a.Name, &a.Kind, &a.Email)
	if err == nil {
		return a, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Actor{}, err
	}
	if claim != "" {
		res, err := tx.ExecContext(ctx, `UPDATE actors SET email = ? WHERE name = ? AND kind = 'human' AND email IS NULL`, email, claim)
		if err != nil {
			return Actor{}, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			a = Actor{Name: claim, Kind: "human", Email: email}
			if err := tx.QueryRowContext(ctx, `SELECT id FROM actors WHERE name = ?`, claim).Scan(&a.ID); err != nil {
				return Actor{}, err
			}
			return a, tx.Commit()
		}
	}
	// The email is the name, unless a name like it is taken already.
	name := email
	for i := 2; ; i++ {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM actors WHERE name = ?`, name).Scan(&n); err != nil {
			return Actor{}, err
		}
		if n == 0 {
			break
		}
		name = email + " (" + strconv.Itoa(i) + ")"
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO actors (name, kind, email) VALUES (?, 'human', ?)`, name, email)
	if err != nil {
		return Actor{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Actor{}, err
	}
	return Actor{ID: id, Name: name, Kind: "human", Email: email}, tx.Commit()
}

func tokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// CreateSession records a signed-in browser's token until expires.
func (s *Store) CreateSession(ctx context.Context, token string, actorID int64, expires time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (token_hash, actor_id, expires_at) VALUES (?, ?, ?)`,
		tokenHash(token), actorID, isoTime(expires))
	return err
}

// SessionActor returns the actor of an unexpired session, or ErrNotFound.
func (s *Store) SessionActor(ctx context.Context, token string, now time.Time) (Actor, error) {
	var a Actor
	err := s.db.QueryRowContext(ctx, `SELECT a.id, a.name, a.kind, COALESCE(a.email, '') FROM sessions se
		JOIN actors a ON a.id = se.actor_id WHERE se.token_hash = ? AND se.expires_at > ?`,
		tokenHash(token), isoTime(now)).Scan(&a.ID, &a.Name, &a.Kind, &a.Email)
	return a, notFound(err)
}

// DeleteSession signs a browser out; expired sessions go too.
func (s *Store) DeleteSession(ctx context.Context, token string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ? OR expires_at <= ?`, tokenHash(token), isoTime(now))
	return err
}
