package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ScreenshotDays is how long screenshots are kept.
const ScreenshotDays = 90

// Screenshot is a picture the QA agent took during a run. Lists leave Data
// empty.
type Screenshot struct {
	ID        int64
	RunID     int64
	Name      string
	MediaType string
	Data      []byte
}

// AddScreenshots stores a run's screenshots and drops expired ones.
func (s *Store) AddScreenshots(ctx context.Context, runID int64, shots []Screenshot) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM run_screenshots WHERE created_at < strftime('%Y-%m-%dT%H:%M:%fZ', 'now', ?)`,
		fmt.Sprintf("-%d days", ScreenshotDays)); err != nil {
		return err
	}
	for _, p := range shots {
		if _, err := tx.ExecContext(ctx, `INSERT INTO run_screenshots (run_id, name, media_type, data) VALUES (?, ?, ?, ?)`,
			runID, p.Name, p.MediaType, p.Data); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) queryScreenshots(ctx context.Context, query string, args ...any) ([]Screenshot, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Screenshot
	for rows.Next() {
		var p Screenshot
		if err := rows.Scan(&p.ID, &p.RunID, &p.Name, &p.MediaType); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// JobScreenshots lists the screenshots behind a job's test results, in the
// order they were taken.
func (s *Store) JobScreenshots(ctx context.Context, jobID int64) ([]Screenshot, error) {
	return s.queryScreenshots(ctx, `SELECT id, run_id, name, media_type FROM run_screenshots
		WHERE run_id IN (SELECT run_id FROM job_tests WHERE job_id = ?) ORDER BY id`, jobID)
}

// ItemScreenshots lists the screenshots of the QA agent's latest run on a
// work item that took any, in the order they were taken.
func (s *Store) ItemScreenshots(ctx context.Context, itemID int64) ([]Screenshot, error) {
	return s.queryScreenshots(ctx, `SELECT id, run_id, name, media_type FROM run_screenshots
		WHERE run_id = (SELECT MAX(p.run_id) FROM run_screenshots p
			JOIN work_item_runs r ON r.external_ref = 'test:' || p.run_id WHERE r.work_item_id = ?) ORDER BY id`, itemID)
}

// Screenshot returns one of a project's screenshots with its data.
func (s *Store) Screenshot(ctx context.Context, projectID, id int64) (Screenshot, error) {
	var p Screenshot
	err := s.db.QueryRowContext(ctx, `SELECT p.id, p.run_id, p.name, p.media_type, p.data FROM run_screenshots p
		JOIN agent_runs r ON r.id = p.run_id WHERE r.project_id = ? AND p.id = ?`, projectID, id).
		Scan(&p.ID, &p.RunID, &p.Name, &p.MediaType, &p.Data)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}
