package store

import (
	"context"
	"database/sql"
	"errors"
)

// holdsModule is true for the job j when it keeps the other specs of its
// module from starting: it is active, or it is the module's latest job and
// failed or was cancelled while its spec is still to be done. Later specs
// may build on that one, so they don't skip ahead.
const holdsModule = `(j.status IN ('queued', 'running', 'waiting') OR (j.status IN ('failed', 'cancelled')
	AND j.id = (SELECT MAX(l.id) FROM jobs l WHERE l.project_id = j.project_id AND l.module_key = j.module_key)
	AND EXISTS (SELECT 1 FROM specs js WHERE js.id = j.spec_id AND js.status = 'approved' AND js.implemented_at IS NULL)))`

const nextSpecs = `WHERE s.status = 'approved' AND s.implemented_at IS NULL
	AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.spec_id = s.id)
	AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.project_id = s.project_id AND j.module_key = s.module_key AND ` + holdsModule + `)`

// NextSpecs returns, for every module of every project that nothing holds,
// the approved spec to implement next. Specs of work items are left out
// (their coding stage starts them), and so are those of modules that are
// complete or no longer in the plan. A cron job's specs stand like a
// module's.
func (s *Store) NextSpecs(ctx context.Context) ([]Spec, error) {
	sps, err := s.querySpecs(ctx, nextSpecs+` AND s.work_item_id IS NULL
		AND (s.module_key LIKE 'cron:%' OR EXISTS (SELECT 1 FROM modules nm WHERE nm.id = s.module_id AND nm.status != 'complete'))
		ORDER BY s.project_id, s.module_key, s.run_id, s.position, s.id`)
	if err != nil {
		return nil, err
	}
	var out []Spec
	var last Spec // the module last looked at: only its first spec may start
	for _, sp := range sps {
		if last.ID != 0 && last.ProjectID == sp.ProjectID && last.ModuleKey == sp.ModuleKey {
			continue
		}
		last = sp
		if why, err := s.WaitsFor(ctx, sp); err != nil {
			return nil, err
		} else if why != "" {
			continue
		}
		out = append(out, sp)
	}
	return out, nil
}

// NextSpec returns the approved spec to implement next under a module key,
// a work item's included. ErrNotFound when there is none, or a job holds
// the module.
func (s *Store) NextSpec(ctx context.Context, projectID int64, moduleKey string) (Spec, error) {
	sps, err := s.querySpecs(ctx, nextSpecs+` AND s.project_id = ? AND s.module_key = ?
		ORDER BY s.run_id, s.position, s.id LIMIT 1`, projectID, moduleKey)
	if err != nil {
		return Spec{}, err
	}
	if len(sps) == 0 {
		return Spec{}, ErrNotFound
	}
	if why, err := s.WaitsFor(ctx, sps[0]); err != nil {
		return Spec{}, err
	} else if why != "" {
		return Spec{}, ErrNotFound
	}
	return sps[0], nil
}

// HoldingJob returns the job that keeps a module's other specs from
// starting, or ErrNotFound.
func (s *Store) HoldingJob(ctx context.Context, projectID int64, moduleKey string) (Job, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT j.id FROM jobs j WHERE j.project_id = ? AND j.module_key = ? AND `+holdsModule+`
		ORDER BY j.status IN ('failed', 'cancelled'), j.id LIMIT 1`, projectID, moduleKey).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	return s.JobByID(ctx, id)
}
