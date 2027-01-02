package store

import (
	"context"
	"database/sql"
	"errors"
)

// JobTest is a test result for one of a job's heads: a person's accept or
// decline, or the QA agent's verdict.
type JobTest struct {
	ID           int64
	JobID        int64
	Head         string
	Passed       bool
	Comment      string
	DeploymentID int64
	RunID        int64
	Actor        string
	ActorKind    string
	CreatedAt    string
	// For lists across jobs.
	SpecID    int64
	SpecTitle string
}

// AddJobTest records a test result.
func (s *Store) AddJobTest(ctx context.Context, t JobTest, actorID int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO job_tests (job_id, head, passed, comment, deployment_id, run_id, actor_id)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, t.JobID, t.Head, t.Passed, t.Comment, nullID(t.DeploymentID), nullID(t.RunID), actorID)
	return err
}

const jobTestColumns = `t.id, t.job_id, t.head, t.passed, t.comment, COALESCE(t.deployment_id, 0), COALESCE(t.run_id, 0),
	a.name, a.kind, t.created_at, j.spec_id, j.spec_title
	FROM job_tests t JOIN actors a ON a.id = t.actor_id JOIN jobs j ON j.id = t.job_id`

func (s *Store) queryJobTests(ctx context.Context, where string, args ...any) ([]JobTest, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobTestColumns+` `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []JobTest
	for rows.Next() {
		var t JobTest
		if err := rows.Scan(&t.ID, &t.JobID, &t.Head, &t.Passed, &t.Comment, &t.DeploymentID, &t.RunID,
			&t.Actor, &t.ActorKind, &t.CreatedAt, &t.SpecID, &t.SpecTitle); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// JobTests returns a job's test results, oldest first.
func (s *Store) JobTests(ctx context.Context, jobID int64) ([]JobTest, error) {
	return s.queryJobTests(ctx, `WHERE t.job_id = ? ORDER BY t.id`, jobID)
}

// RecentJobTests returns a project's latest test results, newest first.
func (s *Store) RecentJobTests(ctx context.Context, projectID int64, limit int) ([]JobTest, error) {
	return s.queryJobTests(ctx, `WHERE j.project_id = ? ORDER BY t.id DESC LIMIT ?`, projectID, limit)
}

// TestingJobs returns the project's active jobs in the qa stage: the specs
// whose change waits to be tested, oldest first.
func (s *Store) TestingJobs(ctx context.Context, projectID int64) ([]Job, error) {
	return s.queryJobs(ctx, `WHERE j.project_id = ? AND j.stage = 'qa' AND j.status IN ('queued', 'running', 'waiting')
		ORDER BY j.id`, projectID)
}

// QAHolder returns the job that holds env's server: the latest deployment
// there was made for that job's current head, which is still in the qa
// stage and not yet tested. A job that waits for a person over a problem
// (the QA agent gave up, say) holds it no more: nobody may come for hours,
// and they deploy again when they do. One that asked a person to test does.
// On a QA Runner a change kept for a person (ForPerson) has a place of its
// own and holds nothing. 0 if none does.
func (s *Store) QAHolder(ctx context.Context, projectID int64, env string) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `
		SELECT j.id FROM deployments d JOIN jobs j ON j.id = d.job_id
		WHERE d.id = (SELECT MAX(id) FROM deployments WHERE project_id = ? AND env = ? AND for_person = 0)
		  AND d.status != 'failed' AND j.stage = 'qa' AND j.status IN ('queued', 'running', 'waiting')
		  AND NOT (j.status = 'waiting' AND j.asks = 0)
		  AND d.ended = '' AND j.head_commit = d.commit_sha AND j.tested_head != j.head_commit`, projectID, env).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// ItemTestedInJobs reports whether every approved spec of a work item that
// has a manual testing section was implemented by a job whose merged head
// passed testing, so the item needs no testing of its own. False when the
// item has no such spec.
func (s *Store) ItemTestedInJobs(ctx context.Context, itemID int64) (bool, error) {
	var total, tested int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*), COUNT(j.id) FROM specs sp
		LEFT JOIN jobs j ON j.id = sp.implemented_job AND j.test_status = 'passed' AND j.tested_head = j.head_commit
		WHERE sp.work_item_id = ? AND sp.status = 'approved' AND TRIM(sp.test_md) != ''`, itemID).Scan(&total, &tested)
	return total > 0 && total == tested, err
}

// QAItemHolder returns the work item that holds env's server: the latest
// deployment there is up or on its way for its QA stage, which still runs
// and isn't left to a person because the QA agent gave up. 0: none.
func (s *Store) QAItemHolder(ctx context.Context, projectID int64, env string) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `
		SELECT r.work_item_id FROM deployments d JOIN work_item_runs r ON r.id = d.work_run_id
		WHERE d.id = (SELECT MAX(id) FROM deployments WHERE project_id = ? AND env = ? AND for_person = 0)
		  AND d.status != 'failed' AND d.ended = '' AND r.status = 'active'
		  AND r.external_ref NOT LIKE 'untested:%'`, projectID, env).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// ReplacedBy returns the latest later deployment that finished on the same
// environment, or 0.
func (s *Store) ReplacedBy(ctx context.Context, d Deployment) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM deployments WHERE project_id = ? AND env = ? AND id > ? AND status = 'done'`,
		d.ProjectID, d.Env, d.ID).Scan(&id)
	return id, err
}

// TestDeployments counts how often what d deployed was deployed for the
// same job or work item run, to be tested.
func (s *Store) TestDeployments(ctx context.Context, d Deployment) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM deployments WHERE project_id = ? AND env = ? AND commit_sha = ? AND for_person = 0
		AND COALESCE(job_id, 0) = ? AND COALESCE(work_run_id, 0) = ?`, d.ProjectID, d.Env, d.Commit, d.JobID, d.WorkRunID).Scan(&n)
	return n, err
}
