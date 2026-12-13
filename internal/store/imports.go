package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Import is what the import agent learned from a project's code.
type Import struct {
	// Vision is the vision found in the repository or sketched from the
	// code. It is saved only while the project's vision is empty, so it
	// never replaces what a person wrote.
	Vision string
	// Plan is the module structure of the code; modules carry a status.
	Plan Plan
	// TestCmds are test commands by repository id, each set only on a
	// repository that has none.
	TestCmds map[int64]string
}

// ApplyImport stores an import run's result and marks the run done, in one
// transaction, attributed to actorID (the agent). It replaces the plan like
// ApplyPlan.
func (s *Store) ApplyImport(ctx context.Context, projectID, runID, actorID int64, im Import, response string, in, out int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := finishRun(ctx, tx, runID, response, in, out); err != nil {
		return err
	}
	if err := applyPlan(ctx, tx, projectID, runID, actorID, im.Plan); err != nil {
		return err
	}
	if vision := strings.TrimSpace(strings.ReplaceAll(im.Vision, "\r\n", "\n")); vision != "" {
		if err := importVision(ctx, tx, projectID, actorID, vision+"\n"); err != nil {
			return err
		}
	}
	for repoID, cmd := range im.TestCmds {
		if cmd = strings.TrimSpace(cmd); cmd == "" || strings.ContainsAny(cmd, "\n\r\x00") {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE repositories SET test_cmd = ?, updated_by = ?, updated_at = `+isoNow+`
			WHERE id = ? AND project_id = ? AND test_cmd = ''`, cmd, actorID, repoID, projectID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// importVision writes body as the project's vision if that is empty.
func importVision(ctx context.Context, tx *sql.Tx, projectID, actorID int64, body string) error {
	var docID int64
	var current string
	err := tx.QueryRowContext(ctx, `
		SELECT d.id, d.body_md FROM documents d JOIN document_contexts c ON c.id = d.context_id
		WHERE d.project_id = ? AND c.name = 'vision'`, projectID).Scan(&docID, &current)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO documents (project_id, context_id, body_md, created_by, updated_by)
			SELECT ?, id, ?, ?, ? FROM document_contexts WHERE name = 'vision'
			RETURNING id`, projectID, body, actorID, actorID).Scan(&docID); err != nil {
			return err
		}
	case err != nil:
		return err
	case strings.TrimSpace(current) != "":
		return nil
	default:
		if _, err := tx.ExecContext(ctx, `UPDATE documents SET body_md = ?, updated_by = ?, updated_at = `+isoNow+`
			WHERE id = ?`, body, actorID, docID); err != nil {
			return err
		}
	}
	return recordRevision(ctx, tx, docID, actorID, body)
}
