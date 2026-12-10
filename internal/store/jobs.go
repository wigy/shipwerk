package store

import (
	"context"
	"errors"
)

// Job statuses.
const (
	JobQueued    = "queued"
	JobRunning   = "running"
	JobDone      = "done"
	JobFailed    = "failed"
	JobCancelled = "cancelled"
)

// ErrModuleBusy means the spec's module already has a queued or running job.
var ErrModuleBusy = ValidationError("this module already has a job queued or running; one job per module at a time")

// Job is a coding agent implementing one spec in its own worktree.
type Job struct {
	ID           int64
	ProjectID    int64
	SpecID       int64
	SpecTitle    string
	ModuleKey    string
	RepositoryID int64
	RepoName     string
	RunID        int64
	Status       string
	Branch       string
	Worktree     string
	BaseCommit   string
	HeadCommit   string
	Commits      int
	Diffstat     string
	Summary      string
	Log          string
	Error        string
	CostUSD      float64
	CreatedByID  int64
	CreatedBy    string
	CreatedAt    string
	StartedAt    string
	FinishedAt   string
}

// Active reports whether the job is queued or running.
func (j Job) Active() bool { return j.Status == JobQueued || j.Status == JobRunning }

const jobColumns = `j.id, j.project_id, j.spec_id, s.title, j.module_key, COALESCE(j.repository_id, 0),
	COALESCE(r.name, ''), COALESCE(j.run_id, 0), j.status, j.branch, j.worktree, j.base_commit,
	j.head_commit, j.commits, j.diffstat, j.summary, j.log, j.error, j.cost_usd, j.created_by, a.name, j.created_at,
	COALESCE(j.started_at, ''), COALESCE(j.finished_at, '')
	FROM jobs j JOIN specs s ON s.id = j.spec_id JOIN actors a ON a.id = j.created_by
	LEFT JOIN repositories r ON r.id = j.repository_id`

func (s *Store) queryJobs(ctx context.Context, where string, args ...any) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+` `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		var j Job
		if err := rows.Scan(&j.ID, &j.ProjectID, &j.SpecID, &j.SpecTitle, &j.ModuleKey, &j.RepositoryID,
			&j.RepoName, &j.RunID, &j.Status, &j.Branch, &j.Worktree, &j.BaseCommit, &j.HeadCommit,
			&j.Commits, &j.Diffstat, &j.Summary, &j.Log, &j.Error, &j.CostUSD, &j.CreatedByID, &j.CreatedBy, &j.CreatedAt,
			&j.StartedAt, &j.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// CreateJob queues a job for an approved spec in one of the project's
// repositories. It fails with ErrModuleBusy if the module has an active job.
func (s *Store) CreateJob(ctx context.Context, projectID, specID, repoID, actorID int64) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var status, moduleKey string
	if err := tx.QueryRowContext(ctx, `SELECT status, module_key FROM specs WHERE id = ? AND project_id = ?`,
		specID, projectID).Scan(&status, &moduleKey); err != nil {
		return 0, notFound(err)
	}
	if status != SpecApproved {
		return 0, ValidationError("only approved specs can be implemented")
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM repositories WHERE id = ? AND project_id = ?`,
		repoID, projectID).Scan(&n); err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, ValidationError("choose one of the project's repositories")
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE project_id = ? AND module_key = ?
		AND status IN ('queued', 'running')`, projectID, moduleKey).Scan(&n); err != nil {
		return 0, err
	}
	if n > 0 {
		return 0, ErrModuleBusy
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO jobs (project_id, spec_id, module_key, repository_id, created_by)
		VALUES (?, ?, ?, ?, ?)`, projectID, specID, moduleKey, repoID, actorID)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// Job returns one job of a project.
func (s *Store) Job(ctx context.Context, projectID, id int64) (Job, error) {
	js, err := s.queryJobs(ctx, `WHERE j.project_id = ? AND j.id = ?`, projectID, id)
	if err != nil {
		return Job{}, err
	}
	if len(js) == 0 {
		return Job{}, ErrNotFound
	}
	return js[0], nil
}

// Jobs returns a project's jobs, newest first.
func (s *Store) Jobs(ctx context.Context, projectID int64) ([]Job, error) {
	return s.queryJobs(ctx, `WHERE j.project_id = ? ORDER BY j.id DESC`, projectID)
}

// SpecJobs returns the jobs of one spec, newest first.
func (s *Store) SpecJobs(ctx context.Context, projectID, specID int64) ([]Job, error) {
	return s.queryJobs(ctx, `WHERE j.project_id = ? AND j.spec_id = ? ORDER BY j.id DESC`, projectID, specID)
}

// QueuedJobs returns queued jobs of all projects, oldest first.
func (s *Store) QueuedJobs(ctx context.Context) ([]Job, error) {
	return s.queryJobs(ctx, `WHERE j.status = 'queued' ORDER BY j.id`)
}

// StartJob marks a queued job running under an agent run.
func (s *Store) StartJob(ctx context.Context, id, runID int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = 'running', run_id = ?, started_at = `+isoNow+`
		WHERE id = ? AND status = 'queued'`, runID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("job is no longer queued")
	}
	return nil
}

// SetJobWorkspace records where a running job works.
func (s *Store) SetJobWorkspace(ctx context.Context, id int64, branch, worktree, base string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET branch = ?, worktree = ?, base_commit = ? WHERE id = ?`,
		branch, worktree, base, id)
	return err
}

// AppendJobLog adds lines to a job's progress log.
func (s *Store) AppendJobLog(ctx context.Context, id int64, text string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET log = log || ? WHERE id = ?`, text, id)
	return err
}

// JobResult is what a finished job produced.
type JobResult struct {
	Status     string // JobDone, JobFailed or JobCancelled
	HeadCommit string
	Commits    int
	Diffstat   string
	Summary    string
	Error      string
	CostUSD    float64
}

// FinishJob records a job's outcome. A cancelled job stays cancelled.
func (s *Store) FinishJob(ctx context.Context, id int64, r JobResult) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET
		status = CASE WHEN status = 'cancelled' THEN status ELSE ? END,
		head_commit = ?, commits = ?, diffstat = ?, summary = ?, error = ?, cost_usd = ?,
		finished_at = COALESCE(finished_at, `+isoNow+`)
		WHERE id = ?`, r.Status, r.HeadCommit, r.Commits, r.Diffstat, r.Summary, r.Error, r.CostUSD, id)
	return err
}

// CancelJob marks a queued or running job cancelled. It reports whether the
// job was active.
func (s *Store) CancelJob(ctx context.Context, projectID, id int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = 'cancelled', finished_at = `+isoNow+`
		WHERE project_id = ? AND id = ? AND status IN ('queued', 'running')`, projectID, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// FailStaleJobs fails jobs left running by a previous server process. Queued
// jobs stay queued. Call once at startup.
func (s *Store) FailStaleJobs(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = 'failed', error = 'server stopped during the job',
		finished_at = `+isoNow+` WHERE status = 'running'`)
	return err
}

// CompleteRun marks a running agent run done. It returns ErrRunEnded if the
// run was stopped meanwhile.
func (s *Store) CompleteRun(ctx context.Context, runID int64, response string, in, out int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := finishRun(ctx, tx, runID, response, in, out); err != nil {
		return err
	}
	return tx.Commit()
}
