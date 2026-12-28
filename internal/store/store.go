// Package store owns the SQLite database: schema migrations and queries.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"sync/atomic"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

var ErrNotFound = errors.New("not found")

type Store struct {
	changes *atomic.Int64 // see Changes
	db      *sql.DB
}

// Open opens (creating if needed) the SQLite database at path and applies
// any pending migrations.
func Open(ctx context.Context, path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	n := countChanges(dsn)
	db, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite: serialize writers.
	s := &Store{db: db, changes: n}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// migrate applies migrations/NNNN_*.sql in order, tracking progress in
// PRAGMA user_version (= number of applied migrations).
func (s *Store) migrate(ctx context.Context) error {
	names, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)

	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	for i := version; i < len(names); i++ {
		body, err := migrationsFS.ReadFile(names[i])
		if err != nil {
			return err
		}
		if err := s.apply(ctx, names[i], string(body), i+1); err != nil {
			return err
		}
	}
	return nil
}

// fkOffMarker marks a migration that rebuilds a table other tables
// reference. SQLite's procedure for that: foreign keys off (it can't change
// inside a transaction), rebuild, foreign_key_check, commit, foreign keys on.
// Without it, dropping the old table would cascade to the rows that
// reference it.
const fkOffMarker = "-- shipwerk:foreign-keys-off"

func (s *Store) apply(ctx context.Context, name, body string, version int) (err error) {
	fkOff := strings.Contains(body, fkOffMarker)
	if fkOff {
		if _, err := s.db.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
			return err
		}
		defer func() {
			if _, e := s.db.ExecContext(ctx, "PRAGMA foreign_keys = ON"); e != nil && err == nil {
				err = e
			}
		}()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, body); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if fkOff {
		rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
		if err != nil {
			return err
		}
		bad := rows.Next()
		rows.Close()
		if bad {
			return fmt.Errorf("%s: leaves foreign key violations", name)
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
		return err
	}
	return tx.Commit()
}

type Actor struct {
	ID    int64
	Name  string
	Kind  string
	Email string // the Google account a person signs in with; empty for agents
}

type Project struct {
	ID          int64
	Name        string
	Description string
	Icon        string // SVG (manifest.CleanIcon), empty until there is one
	StoppedAt   string // set while the project is stopped (StopProject)
	StoppedBy   string
}

// Stopped tells whether nothing new may start in the project.
func (p Project) Stopped() bool { return p.StoppedAt != "" }

const projectColumns = `p.id, p.name, p.description, p.icon, COALESCE(p.stopped_at, ''), COALESCE(a.name, '')
	FROM projects p LEFT JOIN actors a ON a.id = p.stopped_by`

type Context struct {
	ID          int64
	Name        string
	Description string
}

type Document struct {
	ID        int64
	ProjectID int64
	Context   Context
	BodyMD    string
	UpdatedBy string
	UpdatedAt string
}

type Revision struct {
	ID        int64
	BodyMD    string
	Actor     string
	CreatedAt string
}

func (s *Store) ActorByName(ctx context.Context, name string) (Actor, error) {
	var a Actor
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, kind FROM actors WHERE name = ?`, name).
		Scan(&a.ID, &a.Name, &a.Kind)
	return a, notFound(err)
}

func (s *Store) Projects(ctx context.Context) ([]Project, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+projectColumns+` ORDER BY p.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		var p Project
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, &p.Icon, &p.StoppedAt, &p.StoppedBy); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) Project(ctx context.Context, id int64) (Project, error) {
	var p Project
	err := s.db.QueryRowContext(ctx,
		`SELECT `+projectColumns+` WHERE p.id = ?`, id).
		Scan(&p.ID, &p.Name, &p.Description, &p.Icon, &p.StoppedAt, &p.StoppedBy)
	return p, notFound(err)
}

func (s *Store) Contexts(ctx context.Context) ([]Context, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, description FROM document_contexts ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Context
	for rows.Next() {
		var c Context
		if err := rows.Scan(&c.ID, &c.Name, &c.Description); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) ContextByName(ctx context.Context, name string) (Context, error) {
	var c Context
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, description FROM document_contexts WHERE name = ?`, name).
		Scan(&c.ID, &c.Name, &c.Description)
	return c, notFound(err)
}

// Document returns the project's document for the given context, or
// ErrNotFound if none has been written yet.
func (s *Store) Document(ctx context.Context, projectID int64, c Context) (Document, error) {
	d := Document{ProjectID: projectID, Context: c}
	err := s.db.QueryRowContext(ctx, `
		SELECT d.id, d.body_md, a.name, d.updated_at
		FROM documents d JOIN actors a ON a.id = d.updated_by
		WHERE d.project_id = ? AND d.context_id = ?`, projectID, c.ID).
		Scan(&d.ID, &d.BodyMD, &d.UpdatedBy, &d.UpdatedAt)
	return d, notFound(err)
}

// SaveDocument creates or updates the project's document for the context and
// records a revision attributed to actor. Saving unchanged content is a no-op.
func (s *Store) SaveDocument(ctx context.Context, projectID, contextID, actorID int64, body string) error {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var docID int64
	var current string
	err = tx.QueryRowContext(ctx,
		`SELECT id, body_md FROM documents WHERE project_id = ? AND context_id = ?`,
		projectID, contextID).Scan(&docID, &current)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err := tx.ExecContext(ctx, `
			INSERT INTO documents (project_id, context_id, body_md, created_by, updated_by)
			VALUES (?, ?, ?, ?, ?)`, projectID, contextID, body, actorID, actorID)
		if err != nil {
			return err
		}
		if docID, err = res.LastInsertId(); err != nil {
			return err
		}
	case err != nil:
		return err
	case current == body:
		return nil
	default:
		if _, err := tx.ExecContext(ctx, `
			UPDATE documents
			SET body_md = ?, updated_by = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
			WHERE id = ?`, body, actorID, docID); err != nil {
			return err
		}
	}
	if err := recordRevision(ctx, tx, docID, actorID, body); err != nil {
		return err
	}
	return tx.Commit()
}

// RevisionWindow is how long successive saves by the same actor keep updating
// one revision, so autosave doesn't create a revision per pause in typing.
const RevisionWindow = "10 minutes"

func recordRevision(ctx context.Context, tx *sql.Tx, docID, actorID int64, body string) error {
	res, err := tx.ExecContext(ctx, `
		UPDATE document_revisions SET body_md = ?
		WHERE id = (SELECT id FROM document_revisions WHERE document_id = ? ORDER BY id DESC LIMIT 1)
		  AND actor_id = ?
		  AND created_at > strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-' || ?)`,
		body, docID, actorID, RevisionWindow)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO document_revisions (document_id, body_md, actor_id) VALUES (?, ?, ?)`,
		docID, body, actorID)
	return err
}

func (s *Store) Revisions(ctx context.Context, documentID int64) ([]Revision, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, r.body_md, a.name, r.created_at
		FROM document_revisions r JOIN actors a ON a.id = r.actor_id
		WHERE r.document_id = ? ORDER BY r.id DESC`, documentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Revision
	for rows.Next() {
		var r Revision
		if err := rows.Scan(&r.ID, &r.BodyMD, &r.Actor, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
