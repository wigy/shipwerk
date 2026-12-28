package store

import (
	"context"
	_ "embed"
	"strings"
	"unicode/utf8"
)

// MaxProjectName bounds a project's name.
const MaxProjectName = 80

// CreateProject adds a project with an empty vision and returns its id.
func (s *Store) CreateProject(ctx context.Context, name, description string, actorID int64) (int64, error) {
	name, description = strings.TrimSpace(name), strings.TrimSpace(description)
	switch {
	case name == "":
		return 0, ValidationError("give the project a name")
	case utf8.RuneCountInString(name) > MaxProjectName || strings.ContainsAny(name, "\r\n"):
		return 0, ValidationError("the name must be one line of at most 80 characters")
	case strings.ContainsAny(description, "\r\n"):
		return 0, ValidationError("the description must be one line")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM projects WHERE name = ? COLLATE NOCASE`, name).Scan(&n); err != nil {
		return 0, err
	}
	if n > 0 {
		return 0, ValidationError("a project with that name exists already")
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO projects (name, description, created_by) VALUES (?, ?, ?)`, name, description, actorID)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO documents (project_id, context_id, body_md, created_by, updated_by)
		SELECT ?, id, '', ?, ? FROM document_contexts WHERE name = 'vision'`, id, actorID, actorID); err != nil {
		return 0, err
	}
	return id, committed(ctx, tx, "project.created", id)
}

// SetProjectIcon replaces a project's icon (an SVG that passed
// manifest.CleanIcon). An unchanged icon writes nothing.
func (s *Store) SetProjectIcon(ctx context.Context, projectID int64, icon string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE projects SET icon = ? WHERE id = ? AND icon != ?`, icon, projectID, icon)
	return err
}

//go:embed example.sql
var exampleSQL string

// SeedExample adds the example project "Shipwerk" (id 1) that migrations
// used to seed: its vision, milestones, decisions and repository. For
// tests, which are written against it.
func (s *Store) SeedExample(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, exampleSQL); err != nil {
		return err
	}
	return tx.Commit()
}
