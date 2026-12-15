package store

import "context"

// PRComment is a comment on a job's pull request that was handled.
type PRComment struct {
	Kind     string // github.Comment's kind
	ID       int64
	Author   string
	Accepted bool // given to the coding agent; false: ignored
}

// PRCommentsSeen returns the pull request comments already handled for a
// job, with Author and Accepted left empty in the keys.
func (s *Store) PRCommentsSeen(ctx context.Context, jobID int64) (map[PRComment]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, comment_id FROM job_pr_comments WHERE job_id = ?`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[PRComment]bool{}
	for rows.Next() {
		var c PRComment
		if err := rows.Scan(&c.Kind, &c.ID); err != nil {
			return nil, err
		}
		seen[c] = true
	}
	return seen, rows.Err()
}

// AddPRComments records comments as handled and, in the same transaction,
// stores feedback for the coding agent (empty: none), so a comment is
// neither lost nor given twice.
func (s *Store) AddPRComments(ctx context.Context, jobID int64, comments []PRComment, feedback string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, c := range comments {
		if _, err := tx.ExecContext(ctx, `INSERT INTO job_pr_comments (job_id, kind, comment_id, author, accepted) VALUES (?, ?, ?, ?, ?)`,
			jobID, c.Kind, c.ID, c.Author, c.Accepted); err != nil {
			return err
		}
	}
	if feedback != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO job_feedback (job_id, source, body) VALUES (?, 'pr', ?)`, jobID, feedback); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PRJobs returns the jobs whose open pull request waits for CI, testing or
// the merge, and that no step runs for now.
func (s *Store) PRJobs(ctx context.Context) ([]Job, error) {
	return s.queryJobs(ctx, `WHERE j.pr_number > 0 AND j.pr_state NOT IN ('closed', 'merged')
		AND j.status IN ('queued', 'waiting') AND j.stage IN ('ci', 'qa', 'merge') ORDER BY j.id`)
}
