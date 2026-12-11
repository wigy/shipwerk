package store

import "context"

// WorkflowApproval is a person's choice of whether items of a type wait for
// approval after a stage, in one project.
type WorkflowApproval struct {
	ItemType  string
	Stage     string
	Approval  bool
	UpdatedBy string
	UpdatedAt string
}

// WorkflowApprovals returns a project's stored approval choices.
func (s *Store) WorkflowApprovals(ctx context.Context, projectID int64) ([]WorkflowApproval, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT w.item_type, w.stage, w.approval, a.name, w.updated_at
		FROM workflow_approvals w JOIN actors a ON a.id = w.updated_by
		WHERE w.project_id = ? ORDER BY w.item_type, w.stage`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkflowApproval
	for rows.Next() {
		var a WorkflowApproval
		if err := rows.Scan(&a.ItemType, &a.Stage, &a.Approval, &a.UpdatedBy, &a.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// SetWorkflowApprovals stores approval choices for one item type of a
// project in one transaction. Callers validate types and stages.
func (s *Store) SetWorkflowApprovals(ctx context.Context, projectID int64, itemType string, approvals map[string]bool, actorID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for stage, on := range approvals {
		if _, err := tx.ExecContext(ctx, `INSERT INTO workflow_approvals (project_id, item_type, stage, approval, updated_by)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (project_id, item_type, stage) DO UPDATE SET approval = excluded.approval,
				updated_by = excluded.updated_by, updated_at = `+isoNow, projectID, itemType, stage, on, actorID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ResetWorkflowApprovals forgets a project's choices for one item type, so
// the workflow's defaults apply again.
func (s *Store) ResetWorkflowApprovals(ctx context.Context, projectID int64, itemType string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM workflow_approvals WHERE project_id = ? AND item_type = ?`, projectID, itemType)
	return err
}
