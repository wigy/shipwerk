package store

import (
	"context"
	"strconv"
	"strings"

	"github.com/wigy/shipwerk/internal/instrument"
)

// Spec statuses. New specs wait for a human to approve or reject them.
const (
	SpecWaiting  = "waiting_approval"
	SpecApproved = "approved"
	SpecRejected = "rejected"
)

// SpecStatuses in display order.
var SpecStatuses = []string{SpecWaiting, SpecApproved, SpecRejected}

// SpecLabels are the values of Spec.Label in display order: approved specs
// split into those still to implement and implemented ones.
var SpecLabels = []string{SpecWaiting, SpecApproved, "implemented", SpecRejected}

// Spec is an implementation plan for (part of) a module.
type Spec struct {
	ID           int64
	ProjectID    int64
	ModuleID     int64 // 0 if the module was removed by re-planning
	ModuleKey    string
	ModuleTitle  string
	WorkItemID   int64 // 0 unless written for a work item
	RunID        int64
	Title        string
	Summary      string
	BodyMD       string
	TestMD       string // the manual testing section; empty when not tested
	Status       string
	DecisionNote string
	DecidedBy    string
	DecidedAt    string
	CreatedBy    string
	CreatedAt    string
	Version      int    // incremented by every write
	UpdatedBy    string // empty if never edited
	UpdatedAt    string
	// Set once the spec is implemented: by a merged job (ImplementedJob),
	// or by a person (ImplementedJob 0).
	ImplementedBy  string
	ImplementedAt  string
	ImplementedJob int64
	// DependsOn are specs of other modules or work items this one builds
	// on, when it is stored (ApplySpecs); see SpecDependencies.
	DependsOn []int64
}

// Implemented reports whether the spec's code is done.
func (sp Spec) Implemented() bool { return sp.ImplementedAt != "" }

// Label is the status to show: implemented specs are approved specs that
// are done.
func (sp Spec) Label() string {
	if sp.Implemented() {
		return "implemented"
	}
	return sp.Status
}

// Actions lists the actions DecideSpec allows for the spec.
func (sp Spec) Actions() []string {
	switch {
	case sp.Implemented() && sp.ImplementedJob == 0:
		return []string{SpecUnimplement}
	case sp.Implemented():
		return nil
	case sp.Status == SpecApproved:
		return []string{SpecImplemented, SpecReopen}
	}
	return SpecActions(sp.Status)
}

// Errors of spec writes.
var (
	ErrSpecStale = ValidationError("this spec was changed meanwhile; review the current version and try again")
)

// Validate checks the fields every stored spec needs.
func (sp Spec) Validate() error {
	if strings.TrimSpace(sp.Title) == "" {
		return ValidationError("a spec needs a title")
	}
	if strings.TrimSpace(sp.BodyMD) == "" {
		return ValidationError("a spec needs a plan")
	}
	return nil
}

// ApplySpecs stores the specs an agent wrote for a module and the questions it
// asked about it, and marks the run done, in one transaction. Checkpoints
// decide the rest: "spec_approval" set to automatic approves the specs at
// once; "module_in_progress" set to automatic moves a planned module to in
// progress (never backwards, and only if there are specs). Only Title, Summary
// BodyMD and TestMD of specs, and Question, Reason and Suggestion of
// questions, are used.
func (s *Store) ApplySpecs(ctx context.Context, projectID, runID, actorID int64, m Module, specs []Spec, questions []Question, response string, in, out int) error {
	approval, err := s.ProjectCheckpoint(ctx, projectID, "spec_approval")
	if err != nil {
		return err
	}
	b := specBatch{projectID: projectID, runID: runID, actorID: actorID, module: m, specs: specs,
		questions: questions, sourceKind: SourceModule, sourceRef: m.Key}
	if approval.IsAuto() {
		b.approveNote = "Approved automatically: the spec approval checkpoint is set to automatic."
	}
	return s.applySpecs(ctx, b, response, in, out)
}

// ApplyWorkItemSpecs is ApplySpecs for specs written for a work item: they
// are filed under the item's module (or its own key), and its questions
// under the item. approveNote, if set, approves the specs with that note;
// the item's workflow decides that, not the spec approval checkpoint.
func (s *Store) ApplyWorkItemSpecs(ctx context.Context, w WorkItem, runID, actorID int64, specs []Spec, questions []Question, approveNote, response string, in, out int) error {
	m := Module{ID: w.ModuleID, Key: w.SpecModuleKey(), Title: workSpecTitle(w)}
	return s.applySpecs(ctx, specBatch{projectID: w.ProjectID, runID: runID, actorID: actorID, module: m, workItemID: w.ID,
		specs: specs, questions: questions, sourceKind: SourceWorkItem, sourceRef: strconv.FormatInt(w.ID, 10),
		approveNote: approveNote}, response, in, out)
}

type specBatch struct {
	projectID, runID, actorID int64
	module                    Module
	workItemID                int64
	specs                     []Spec
	questions                 []Question
	sourceKind, sourceRef     string
	approveNote               string // approves the specs when set
}

func (s *Store) applySpecs(ctx context.Context, b specBatch, response string, in, out int) error {
	// Read checkpoints before the transaction: the pool has one connection.
	progress, err := s.ProjectCheckpoint(ctx, b.projectID, "module_in_progress")
	if err != nil {
		return err
	}
	answers, err := s.ProjectCheckpoint(ctx, b.projectID, "answer_questions")
	if err != nil {
		return err
	}
	for _, sp := range b.specs {
		if err := sp.Validate(); err != nil {
			return err
		}
	}
	status, note := SpecWaiting, ""
	var decidedBy any
	if b.approveNote != "" {
		status, note, decidedBy = SpecApproved, b.approveNote, b.actorID
	}
	m := b.module

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := finishRun(ctx, tx, b.runID, response, in, out); err != nil {
		return err
	}
	for i, sp := range b.specs {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO specs (project_id, module_id, module_key, module_title, work_item_id, run_id, position,
			                   title, summary, body_md, test_md, status, decision_note, decided_by, decided_at, created_by)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CASE WHEN ? IS NULL THEN NULL ELSE `+isoNow+` END, ?)`,
			b.projectID, nullID(m.ID), m.Key, m.Title, nullID(b.workItemID), b.runID, i, sp.Title, sp.Summary, sp.BodyMD, sp.TestMD,
			status, note, decidedBy, decidedBy, b.actorID)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		for _, d := range sp.DependsOn {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO spec_dependencies (spec_id, depends_on)
				SELECT ?, id FROM specs WHERE id = ? AND project_id = ? AND id != ?`, id, d, b.projectID, id); err != nil {
				return err
			}
		}
	}
	if err := addSourceQuestions(ctx, tx, b.projectID, b.runID, b.actorID, TopicSpecs, b.sourceKind, b.sourceRef, b.questions, answers.IsAuto()); err != nil {
		return err
	}
	if len(b.specs) > 0 && progress.IsAuto() && m.ID != 0 {
		if _, err := tx.ExecContext(ctx, `
			UPDATE modules SET status = 'in_progress', updated_by = ?, updated_at = `+isoNow+`
			WHERE id = ? AND project_id = ? AND status = 'planned'`, b.actorID, m.ID, b.projectID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RunSpecCount returns how many specs an agent run stored.
func (s *Store) RunSpecCount(ctx context.Context, runID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM specs WHERE run_id = ?`, runID).Scan(&n)
	return n, err
}

const specColumns = `
	s.id, s.project_id, COALESCE(s.module_id, 0), s.module_key, s.module_title, COALESCE(s.work_item_id, 0), COALESCE(s.run_id, 0),
	s.title, s.summary, s.body_md, s.test_md, s.status, s.decision_note, COALESCE(d.name, ''),
	COALESCE(s.decided_at, ''), c.name, s.created_at, s.version, COALESCE(u.name, ''), COALESCE(s.updated_at, ''),
	COALESCE(i.name, ''), COALESCE(s.implemented_at, ''), COALESCE(s.implemented_job, 0)
	FROM specs s
	JOIN actors c ON c.id = s.created_by
	LEFT JOIN actors d ON d.id = s.decided_by
	LEFT JOIN actors u ON u.id = s.updated_by
	LEFT JOIN actors i ON i.id = s.implemented_by`

func (s *Store) querySpecs(ctx context.Context, where string, args ...any) ([]Spec, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+specColumns+` `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Spec
	for rows.Next() {
		var sp Spec
		if err := rows.Scan(&sp.ID, &sp.ProjectID, &sp.ModuleID, &sp.ModuleKey, &sp.ModuleTitle, &sp.WorkItemID, &sp.RunID,
			&sp.Title, &sp.Summary, &sp.BodyMD, &sp.TestMD, &sp.Status, &sp.DecisionNote, &sp.DecidedBy,
			&sp.DecidedAt, &sp.CreatedBy, &sp.CreatedAt, &sp.Version, &sp.UpdatedBy, &sp.UpdatedAt,
			&sp.ImplementedBy, &sp.ImplementedAt, &sp.ImplementedJob); err != nil {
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

// ApprovedSpecs returns a project's approved specs that aren't implemented
// yet, by module and then in writing order. This is what coding may
// implement.
func (s *Store) ApprovedSpecs(ctx context.Context, projectID int64) ([]Spec, error) {
	return s.querySpecs(ctx, `WHERE s.project_id = ? AND s.status = 'approved' AND s.implemented_at IS NULL
		ORDER BY s.module_key, s.run_id, s.position, s.id`, projectID)
}

// Spec actions for DecideSpec.
const (
	SpecApprove = "approve"
	SpecReject  = "reject"
	SpecReopen  = "reopen"
	// SpecImplemented marks an approved spec as implemented by hand, e.g.
	// when its code was written outside Shipwerk; SpecUnimplement undoes
	// such a mark. A merged job marks its spec by itself.
	SpecImplemented = "implemented"
	SpecUnimplement = "not_implemented"
)

// SpecActions lists the actions allowed for a spec in the given status.
func SpecActions(status string) []string {
	switch status {
	case SpecWaiting:
		return []string{SpecApprove, SpecReject}
	case SpecApproved, SpecRejected:
		return []string{SpecReopen}
	}
	return nil
}

// DecideSpec applies a review action to a spec seen at version (0 skips the
// check, for automatic decisions):
//   - approve: waiting → approved
//   - reject: waiting → rejected; note is required
//   - reopen: approved or rejected → waiting
//   - implemented: approved → implemented by a person
//   - not_implemented: undoes a person's implemented mark
//
// Implemented specs can't be reopened. Implementing or rejecting a module's
// last open spec may complete the module (completeModule).
//
// Approve and reject record who decided and when; reopen clears that but
// keeps the note visible until the next decision. Other actions are refused.
func (s *Store) DecideSpec(ctx context.Context, projectID, id int64, action, note string, version int, actorID int64) error {
	note = strings.TrimSpace(note)
	// Read before the transaction: the pool has one connection.
	complete, err := s.ProjectCheckpoint(ctx, projectID, "module_complete")
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var cur Spec
	if err := tx.QueryRowContext(ctx, `SELECT status, version, COALESCE(implemented_at, ''), COALESCE(implemented_job, 0)
		FROM specs WHERE project_id = ? AND id = ?`,
		projectID, id).Scan(&cur.Status, &cur.Version, &cur.ImplementedAt, &cur.ImplementedJob); err != nil {
		return notFound(err)
	}
	if version != 0 && version != cur.Version {
		return ErrSpecStale
	}
	allowed := false
	for _, a := range cur.Actions() {
		allowed = allowed || a == action
	}
	if !allowed {
		return ValidationError("a spec that is " + strings.ReplaceAll(cur.Label(), "_", " ") + " can't be given the action " + strings.ReplaceAll(action, "_", " "))
	}
	var q string
	var args []any
	switch action {
	case SpecApprove:
		q, args = `status = 'approved', decision_note = ?, decided_by = ?, decided_at = `+isoNow, []any{note, actorID}
	case SpecReject:
		if note == "" {
			return ValidationError("say why the spec is rejected: the spec writer reads the note")
		}
		q, args = `status = 'rejected', decision_note = ?, decided_by = ?, decided_at = `+isoNow, []any{note, actorID}
	case SpecReopen:
		q = `status = 'waiting_approval', decided_by = NULL, decided_at = NULL`
	case SpecImplemented:
		q, args = `implemented_by = ?, implemented_at = `+isoNow, []any{actorID}
	case SpecUnimplement:
		q = `implemented_by = NULL, implemented_at = NULL`
	}
	args = append(args, actorID, projectID, id)
	if _, err := tx.ExecContext(ctx, `UPDATE specs SET `+q+`, version = version + 1, updated_by = ?, updated_at = `+isoNow+`
		WHERE project_id = ? AND id = ?`, args...); err != nil {
		return err
	}
	if complete.IsAuto() && (action == SpecImplemented || action == SpecReject) {
		if err := completeModule(ctx, tx, projectID, id, actorID); err != nil {
			return err
		}
	}
	return committed(ctx, tx, "spec.decided", projectID, instrument.KV{Key: "spec.id", Value: id}, instrument.KV{Key: "action", Value: action})
}

// EditSpec changes a spec's title, summary, plan and manual testing section, if the spec is still at
// version. Rejected specs must be reopened first. A real change to an approved
// spec sends it back for approval, so coding never gets text nobody approved.
// It reports whether anything changed.
func (s *Store) EditSpec(ctx context.Context, projectID, id int64, title, summary, body, test string, version int, actorID int64) (bool, error) {
	norm := func(v string) string { return strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n")) }
	title, summary, body, test = norm(title), norm(summary), norm(body), norm(test)
	if err := (Spec{Title: title, BodyMD: body}).Validate(); err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var cur Spec
	if err := tx.QueryRowContext(ctx, `SELECT status, version, title, summary, body_md, test_md, COALESCE(implemented_at, '') FROM specs
		WHERE project_id = ? AND id = ?`, projectID, id).Scan(&cur.Status, &cur.Version, &cur.Title, &cur.Summary, &cur.BodyMD, &cur.TestMD, &cur.ImplementedAt); err != nil {
		return false, notFound(err)
	}
	if cur.Version != version {
		return false, ErrSpecStale
	}
	if cur.Implemented() {
		return false, ValidationError("this spec is implemented; write a new spec for further changes")
	}
	if cur.Status == SpecRejected {
		return false, ValidationError("reopen the spec before editing it")
	}
	if cur.Title == title && cur.Summary == summary && strings.TrimSpace(cur.BodyMD) == body && strings.TrimSpace(cur.TestMD) == test {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE specs SET title = ?, summary = ?, body_md = ?, test_md = ?,
		status = 'waiting_approval',
		decided_by = CASE WHEN status = 'approved' THEN NULL ELSE decided_by END,
		decided_at = CASE WHEN status = 'approved' THEN NULL ELSE decided_at END,
		version = version + 1, updated_by = ?, updated_at = `+isoNow+`
		WHERE project_id = ? AND id = ?`, title, summary, body, test, actorID, projectID, id); err != nil {
		return false, err
	}
	return true, tx.Commit()
}
