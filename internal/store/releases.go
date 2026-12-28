package store

import (
	"context"
	"strings"

	"github.com/wigy/shipwerk/internal/instrument"
)

// Release statuses, derived from the release's tag and deployment.
const (
	ReleaseDeploying = "deploying"
	ReleaseDone      = "done"
	ReleaseFailed    = "failed"
)

// Release is a version tag on a commit, deployed to production when the
// project has a production target.
type Release struct {
	ID                  int64
	ProjectID           int64
	Version             string
	Major, Minor, Patch int
	Repository          string
	Commit              string
	Reason              string
	Notes               string // Markdown, as its changelog entry
	Error               string // tagging failed
	DeploymentID        int64  // 0: not deployed (no production target, or tagging failed)
	DeployError         string
	Status              string // ReleaseDeploying, ReleaseDone or ReleaseFailed
	CreatedBy           string
	CreatedAt           string
}

// ReleaseSpec is a spec built without a work item, as a release ships it:
// by the job that merged it.
type ReleaseSpec struct {
	JobID, SpecID int64
	Title, Module string
	Commit        string // the merge
	Tested        bool   // passed testing before it merged
	Upkeep        bool   // a cron job's: a fix, not a feature
}

const releaseSpecs = `SELECT j.id, j.spec_id, j.spec_title, s.module_title, j.merge_commit, j.test_status = 'passed', s.module_key LIKE 'cron:%'
	FROM jobs j JOIN specs s ON s.id = j.spec_id `

// unreleasedJobs are merged jobs (j) of specs (s) without a work item that
// no release has shipped.
const unreleasedJobs = `j.status = 'done' AND j.merge_commit != '' AND s.work_item_id IS NULL
	AND NOT EXISTS (SELECT 1 FROM release_jobs rj WHERE rj.job_id = j.id)`

func (s *Store) queryReleaseSpecs(ctx context.Context, where string, args ...any) ([]ReleaseSpec, error) {
	rows, err := s.db.QueryContext(ctx, releaseSpecs+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReleaseSpec
	for rows.Next() {
		var r ReleaseSpec
		if err := rows.Scan(&r.JobID, &r.SpecID, &r.Title, &r.Module, &r.Commit, &r.Tested, &r.Upkeep); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UnreleasedSpecs returns the specs merged into a repository without a work
// item and not released yet, in the order they merged.
func (s *Store) UnreleasedSpecs(ctx context.Context, projectID, repositoryID int64) ([]ReleaseSpec, error) {
	return s.queryReleaseSpecs(ctx, `WHERE j.project_id = ? AND j.repository_id = ? AND `+unreleasedJobs+` ORDER BY j.finished_at, j.id`,
		projectID, repositoryID)
}

// ReleaseSpecs returns the specs without a work item that a release ships.
func (s *Store) ReleaseSpecs(ctx context.Context, releaseID int64) ([]ReleaseSpec, error) {
	return s.queryReleaseSpecs(ctx, `WHERE j.id IN (SELECT job_id FROM release_jobs WHERE release_id = ?) ORDER BY j.finished_at, j.id`, releaseID)
}

// CreateRelease stores a release with the work items it ships and the jobs
// whose specs, built without a work item, it ships.
func (s *Store) CreateRelease(ctx context.Context, r Release, itemIDs, jobIDs []int64, actorID int64) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `
		INSERT INTO releases (project_id, version, major, minor, patch, repository, commit_sha, reason, notes, created_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ProjectID, r.Version, r.Major, r.Minor, r.Patch, r.Repository, r.Commit, r.Reason, r.Notes, actorID)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return 0, ValidationError("version " + r.Version + " is already released")
		}
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, item := range itemIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO release_items (release_id, work_item_id) VALUES (?, ?)`, id, item); err != nil {
			return 0, err
		}
	}
	for _, job := range jobIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO release_jobs (release_id, job_id) VALUES (?, ?)`, id, job); err != nil {
			return 0, err
		}
	}
	return id, committed(ctx, tx, "release.created", r.ProjectID, instrument.KV{Key: "version", Value: r.Version},
		instrument.KV{Key: "items", Value: len(itemIDs)}, instrument.KV{Key: "specs", Value: len(jobIDs)})
}

// SetReleaseError records why tagging failed; "" clears it for a retry.
func (s *Store) SetReleaseError(ctx context.Context, id int64, msg string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE releases SET error = ? WHERE id = ?`, msg, id)
	return err
}

// SetReleaseCommit moves a release to commit: its changelog entry,
// committed on the commit it was planned on.
func (s *Store) SetReleaseCommit(ctx context.Context, id int64, commit string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE releases SET commit_sha = ? WHERE id = ?`, commit, id)
	return err
}

// SetReleaseDeployment links the release's production deployment.
func (s *Store) SetReleaseDeployment(ctx context.Context, id, deploymentID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE releases SET deployment_id = ? WHERE id = ?`, deploymentID, id)
	return err
}

const releaseColumns = `r.id, r.project_id, r.version, r.major, r.minor, r.patch, r.repository, r.commit_sha, r.reason, r.notes,
	r.error, COALESCE(r.deployment_id, 0), COALESCE(d.error, ''),
	CASE WHEN r.error != '' THEN 'failed' WHEN d.id IS NULL THEN 'done' WHEN d.status = 'running' THEN 'deploying'
	     ELSE d.status END,
	a.name, r.created_at
	FROM releases r
	JOIN actors a ON a.id = r.created_by
	LEFT JOIN deployments d ON d.id = r.deployment_id`

func (s *Store) queryReleases(ctx context.Context, where string, args ...any) ([]Release, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+releaseColumns+` `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Release
	for rows.Next() {
		var r Release
		if err := rows.Scan(&r.ID, &r.ProjectID, &r.Version, &r.Major, &r.Minor, &r.Patch, &r.Repository, &r.Commit,
			&r.Reason, &r.Notes, &r.Error, &r.DeploymentID, &r.DeployError, &r.Status, &r.CreatedBy, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func first(rs []Release, err error) (Release, error) {
	if err != nil {
		return Release{}, err
	}
	if len(rs) == 0 {
		return Release{}, ErrNotFound
	}
	return rs[0], nil
}

// Releases returns a project's releases, newest first.
func (s *Store) Releases(ctx context.Context, projectID int64) ([]Release, error) {
	return s.queryReleases(ctx, `WHERE r.project_id = ? ORDER BY r.id DESC`, projectID)
}

// Release returns one of a project's releases.
func (s *Store) Release(ctx context.Context, projectID, id int64) (Release, error) {
	return first(s.queryReleases(ctx, `WHERE r.project_id = ? AND r.id = ?`, projectID, id))
}

// LatestRelease returns the project's latest tagged release (a failed
// deployment still counts: the version exists), or ErrNotFound.
func (s *Store) LatestRelease(ctx context.Context, projectID int64) (Release, error) {
	return first(s.queryReleases(ctx, `WHERE r.project_id = ? AND r.error = '' ORDER BY r.id DESC LIMIT 1`, projectID))
}

// CommitRelease returns the tagged release of a commit, or ErrNotFound.
func (s *Store) CommitRelease(ctx context.Context, projectID int64, commit string) (Release, error) {
	return first(s.queryReleases(ctx, `WHERE r.project_id = ? AND r.commit_sha = ? AND r.error = '' ORDER BY r.id DESC LIMIT 1`, projectID, commit))
}

// ItemRelease returns the latest release made since (an ISO time; "" for
// any) that ships a work item, or ErrNotFound.
func (s *Store) ItemRelease(ctx context.Context, workItemID int64, since string) (Release, error) {
	return first(s.queryReleases(ctx, `JOIN release_items ri ON ri.release_id = r.id
		WHERE ri.work_item_id = ? AND r.created_at >= ? ORDER BY r.id DESC LIMIT 1`, workItemID, since))
}

// ReleaseItems returns the work items a release ships.
func (s *Store) ReleaseItems(ctx context.Context, releaseID int64) ([]WorkItem, error) {
	return s.queryWorkItems(ctx, `WHERE w.id IN (SELECT work_item_id FROM release_items WHERE release_id = ?) ORDER BY w.id`, releaseID)
}

// ItemTestedCommit returns the commit an item passed QA on: the latest
// finished deployment of its QA runs. Empty if it has none.
func (s *Store) ItemTestedCommit(ctx context.Context, workItemID int64) (string, error) {
	var sha string
	err := s.db.QueryRowContext(ctx, `
		SELECT d.commit_sha FROM deployments d JOIN work_item_runs r ON r.id = d.work_run_id
		WHERE r.work_item_id = ? AND r.stage = 'qa' AND d.status = 'done'
		ORDER BY d.id DESC LIMIT 1`, workItemID).Scan(&sha)
	if err := notFound(err); err != nil && err != ErrNotFound {
		return "", err
	}
	return sha, nil
}

// ItemMergeCommits returns the merge commits of the jobs that implemented
// an item's specs, newest first.
func (s *Store) ItemMergeCommits(ctx context.Context, workItemID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT j.merge_commit FROM jobs j JOIN specs s ON s.id = j.spec_id
		WHERE s.work_item_id = ? AND j.merge_commit != '' ORDER BY j.id DESC`, workItemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			return nil, err
		}
		out = append(out, sha)
	}
	return out, rows.Err()
}

// CountDeploymentsSince counts a project's deployments to env started
// after since (an ISO time; "" counts all).
func (s *Store) CountDeploymentsSince(ctx context.Context, projectID int64, env, since string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM deployments
		WHERE project_id = ? AND env = ? AND started_at > ?`, projectID, env, since).Scan(&n)
	return n, err
}

// MergeCommits are the commits the project's jobs merged with.
func (s *Store) MergeCommits(ctx context.Context, projectID int64) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT merge_commit FROM jobs WHERE project_id = ? AND merge_commit != ''`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]bool{}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		m[c] = true
	}
	return m, rows.Err()
}
