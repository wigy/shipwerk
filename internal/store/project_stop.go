package store

import (
	"context"
	"database/sql"
)

// ErrProjectStopped means something new was refused because its project is
// stopped (StopProject).
var ErrProjectStopped = ValidationError("this project is stopped, so nothing new starts; press Start on its front page first")

// startsWork are the agents whose runs begin new work, which a stopped
// project refuses. The others carry on jobs and stages already started.
var startsWork = map[string]bool{"vision_to_plan": true, "module_to_specs": true, "code_to_project": true, ServiceAgent: true}

// StopProject is the project's master switch: until StartProject no job,
// planning, spec writing, import or work item stage starts. Jobs and runs
// already started finish. changed is false when it was stopped already.
func (s *Store) StopProject(ctx context.Context, projectID, actorID int64) (changed bool, err error) {
	return s.switchProject(ctx, `UPDATE projects SET stopped_at = `+isoNow+`, stopped_by = ?
		WHERE id = ? AND stopped_at IS NULL`, actorID, projectID)
}

// StartProject lets a stopped project's work start again.
func (s *Store) StartProject(ctx context.Context, projectID int64) (changed bool, err error) {
	return s.switchProject(ctx, `UPDATE projects SET stopped_at = NULL, stopped_by = NULL
		WHERE id = ? AND stopped_at IS NOT NULL`, projectID)
}

func (s *Store) switchProject(ctx context.Context, q string, args ...any) (bool, error) {
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// projectRuns fails with ErrProjectStopped if the project is stopped.
func projectRuns(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, projectID int64) error {
	var stopped bool
	if err := q.QueryRowContext(ctx, `SELECT stopped_at IS NOT NULL FROM projects WHERE id = ?`, projectID).Scan(&stopped); err != nil {
		return notFound(err)
	}
	if stopped {
		return ErrProjectStopped
	}
	return nil
}
