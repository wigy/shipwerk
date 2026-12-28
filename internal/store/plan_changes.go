package store

import "context"

// PlanOutdated tells whether people have changed what planning starts from
// (the vision, answers, decisions or milestones) since the project's plan was
// made: since its latest successful run of one of the agents (planner or
// import agent) started, so a change made during that run counts. A project
// without such a run is outdated. Deleted items don't count.
func (s *Store) PlanOutdated(ctx context.Context, projectID int64, plannerKey, importKey string) (bool, error) {
	var out bool
	err := s.db.QueryRowContext(ctx, `
		WITH made(at) AS (
			SELECT COALESCE(MAX(r.started_at), '') FROM agent_runs r JOIN agents a ON a.id = r.agent_id
			WHERE r.project_id = ?1 AND r.status = 'done' AND a.key IN (?2, ?3)),
		changes(at, by) AS (
			SELECT updated_at, updated_by FROM documents WHERE project_id = ?1
			UNION ALL SELECT updated_at, updated_by FROM decisions WHERE project_id = ?1
			UNION ALL SELECT updated_at, updated_by FROM milestones WHERE project_id = ?1
			UNION ALL SELECT answered_at, answered_by FROM questions WHERE project_id = ?1 AND TRIM(answer) != '')
		SELECT made.at = '' OR EXISTS (
			SELECT 1 FROM changes c JOIN actors b ON b.id = c.by WHERE b.kind = 'human' AND c.at > made.at)
		FROM made`, projectID, plannerKey, importKey).Scan(&out)
	return out, err
}
