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
	Error               string // tagging failed
	DeploymentID        int64  // 0: not deployed (no production target, or tagging failed)
	DeployError         string
	Status              string // ReleaseDeploying, ReleaseDone or ReleaseFailed
	CreatedBy           string
	CreatedAt           string
}

// CreateRelease stores a release and the work items it ships.
func (s *Store) CreateRelease(ctx context.Context, r Release, itemIDs []int64, actorID int64) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `
		INSERT INTO releases (project_id, version, major, minor, patch, repository, commit_sha, reason, created_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ProjectID, r.Version, r.Major, r.Minor, r.Patch, r.Repository, r.Commit, r.Reason, actorID)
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
	return id, committed(ctx, tx, "release.created", r.ProjectID, instrument.KV{Key: "version", Value: r.Version},
		instrument.KV{Key: "items", Value: len(itemIDs)})
}

// SetReleaseError records why tagging failed; "" clears it for a retry.
func (s *Store) SetReleaseError(ctx context.Context, id int64, msg string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE releases SET error = ? WHERE id = ?`, msg, id)
	return err
}

// SetReleaseDeployment links the release's production deployment.
func (s *Store) SetReleaseDeployment(ctx context.Context, id, deploymentID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE releases SET deployment_id = ? WHERE id = ?`, deploymentID, id)
	return err
}

const releaseColumns = `r.id, r.project_id, r.version, r.major, r.minor, r.patch, r.repository, r.commit_sha, r.reason,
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
			&r.Reason, &r.Error, &r.DeploymentID, &r.DeployError, &r.Status, &r.CreatedBy, &r.CreatedAt); err != nil {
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
