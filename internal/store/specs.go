package store

import "context"

// Spec statuses. New specs wait for a human to approve or reject them.
const (
	SpecWaiting  = "waiting_approval"
	SpecApproved = "approved"
	SpecRejected = "rejected"
)

// SpecStatuses in display order.
var SpecStatuses = []string{SpecWaiting, SpecApproved, SpecRejected}

// Spec is an implementation plan for (part of) a module.
type Spec struct {
	ID           int64
	ProjectID    int64
	ModuleID     int64 // 0 if the module was removed by re-planning
	ModuleKey    string
	ModuleTitle  string
	RunID        int64
	Title        string
	Summary      string
	BodyMD       string
	Status       string
	DecisionNote string
	DecidedBy    string
	DecidedAt    string
	CreatedBy    string
	CreatedAt    string
}

// ApplySpecs stores the specs an agent wrote for a module and the questions it
// asked about it, and marks the run done, in one transaction. Checkpoints
// decide the rest: "spec_approval" set to automatic approves the specs at
// once; "module_in_progress" set to automatic moves a planned module to in
// progress (never backwards, and only if there are specs). Only Title, Summary
// and BodyMD of specs, and Question and Reason of questions, are used.
func (s *Store) ApplySpecs(ctx context.Context, projectID, runID, actorID int64, m Module, specs []Spec, questions []Question, response string, in, out int) error {
	// Read checkpoints before the transaction: the pool has one connection.
	approval, err := s.Checkpoint(ctx, "spec_approval")
	if err != nil {
		return err
	}
	progress, err := s.Checkpoint(ctx, "module_in_progress")
	if err != nil {
		return err
	}
	status, note := SpecWaiting, ""
	var decidedBy any
	if approval.IsAuto() {
		status, note, decidedBy = SpecApproved, "Approved automatically: the spec approval checkpoint is set to automatic.", actorID
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, sp := range specs {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO specs (project_id, module_id, module_key, module_title, run_id, position,
			                   title, summary, body_md, status, decision_note, decided_by, decided_at, created_by)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CASE WHEN ? IS NULL THEN NULL ELSE `+isoNow+` END, ?)`,
			projectID, m.ID, m.Key, m.Title, runID, i, sp.Title, sp.Summary, sp.BodyMD,
			status, note, decidedBy, decidedBy, actorID); err != nil {
			return err
		}
	}
	if err := addSourceQuestions(ctx, tx, projectID, runID, actorID, TopicSpecs, SourceModule, m.Key, questions); err != nil {
		return err
	}
	if len(specs) > 0 && progress.IsAuto() {
		if _, err := tx.ExecContext(ctx, `
			UPDATE modules SET status = 'in_progress', updated_by = ?, updated_at = `+isoNow+`
			WHERE id = ? AND project_id = ? AND status = 'planned'`, actorID, m.ID, projectID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE agent_runs SET status = 'done', response = ?, input_tokens = ?, output_tokens = ?,
		       finished_at = `+isoNow+`
		WHERE id = ?`, response, in, out, runID); err != nil {
		return err
	}
	return tx.Commit()
}

const specColumns = `
	s.id, s.project_id, COALESCE(s.module_id, 0), s.module_key, s.module_title, COALESCE(s.run_id, 0),
	s.title, s.summary, s.body_md, s.status, s.decision_note, COALESCE(d.name, ''),
	COALESCE(s.decided_at, ''), c.name, s.created_at
	FROM specs s
	JOIN actors c ON c.id = s.created_by
	LEFT JOIN actors d ON d.id = s.decided_by`

func (s *Store) querySpecs(ctx context.Context, where string, args ...any) ([]Spec, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+specColumns+` `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Spec
	for rows.Next() {
		var sp Spec
		if err := rows.Scan(&sp.ID, &sp.ProjectID, &sp.ModuleID, &sp.ModuleKey, &sp.ModuleTitle, &sp.RunID,
			&sp.Title, &sp.Summary, &sp.BodyMD, &sp.Status, &sp.DecisionNote, &sp.DecidedBy,
			&sp.DecidedAt, &sp.CreatedBy, &sp.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}

// Specs returns a project's specs: waiting ones first, then by creation.
func (s *Store) Specs(ctx context.Context, projectID int64) ([]Spec, error) {
	return s.querySpecs(ctx, `WHERE s.project_id = ?
		ORDER BY CASE s.status WHEN 'waiting_approval' THEN 0 WHEN 'approved' THEN 1 ELSE 2 END,
		         s.run_id, s.position, s.id`, projectID)
}

// ModuleSpecs returns the specs written for one module, in writing order.
func (s *Store) ModuleSpecs(ctx context.Context, projectID int64, moduleKey string) ([]Spec, error) {
	return s.querySpecs(ctx, `WHERE s.project_id = ? AND s.module_key = ? ORDER BY s.run_id, s.position, s.id`,
		projectID, moduleKey)
}

func (s *Store) Spec(ctx context.Context, projectID, id int64) (Spec, error) {
	sps, err := s.querySpecs(ctx, `WHERE s.project_id = ? AND s.id = ?`, projectID, id)
	if err != nil {
		return Spec{}, err
	}
	if len(sps) == 0 {
		return Spec{}, ErrNotFound
	}
	return sps[0], nil
}

// CountSpecs returns how many of a project's specs have the given status.
func (s *Store) CountSpecs(ctx context.Context, projectID int64, status string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM specs WHERE project_id = ? AND status = ?`, projectID, status).Scan(&n)
	return n, err
}

// DecideSpec approves or rejects a spec, recording who decided and why. A
// decision can be changed later; the latest one is kept.
func (s *Store) DecideSpec(ctx context.Context, projectID, id int64, status, note string, actorID int64) error {
	if status != SpecApproved && status != SpecRejected {
		return ValidationError("a spec can only be approved or rejected")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE specs SET status = ?, decision_note = ?, decided_by = ?, decided_at = `+isoNow+`
		WHERE project_id = ? AND id = ?`, status, note, actorID, projectID, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}
