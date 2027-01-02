package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/wigy/shipwerk/internal/instrument"
)

// Work item types.
const (
	WorkFeature = "feature"
	WorkBug     = "bug"
)

// WorkTypes in display order.
var WorkTypes = []string{WorkFeature, WorkBug}

// Work item states.
const (
	WorkNew       = "new"
	WorkReady     = "ready"
	WorkRunning   = "running"
	WorkApproval  = "waiting_approval"
	WorkFailed    = "failed"
	WorkDone      = "done"
	WorkCancelled = "cancelled"
)

// WorkStates in display order.
var WorkStates = []string{WorkNew, WorkReady, WorkRunning, WorkApproval, WorkFailed, WorkDone, WorkCancelled}

// Work item run statuses.
const (
	RunActive    = "active"
	RunSucceeded = "succeeded"
	RunFailed    = "failed"
	RunReturned  = "returned"
	RunCancelled = "cancelled"
)

// SourceWorkItem is the source kind of questions about a work item; the
// source ref is the item's id.
const SourceWorkItem = "work_item"

// ErrWorkItemStale refuses a write based on an old version of a work item.
var ErrWorkItemStale = ValidationError("this item was changed meanwhile; review its current state and try again")

// WorkItem is a feature or bug carried through a workflow.
type WorkItem struct {
	ID            int64
	ProjectID     int64
	Type          string
	Title         string
	DescriptionMD string
	ModuleID      int64 // 0 if none
	ModuleKey     string
	ModuleTitle   string
	Stage         string
	State         string
	Paused        bool
	Message       string
	Waits         string // what its active run waits for: WaitsTurn, WaitsPerson or empty
	Version       int
	CreatedBy     string
	CreatedAt     string
	UpdatedAt     string
	Requested     bool // the project's app sent it (AppRequest)
}

// What an active stage run waits for.
const (
	WaitsTurn   = "turn"   // other work comes first
	WaitsPerson = "person" // someone must act
)

// Status is the state as pages show it: a running stage that only waits
// isn't called running.
func (w WorkItem) Status() string {
	if w.State == WorkRunning {
		switch w.Waits {
		case WaitsTurn:
			return "waiting"
		case WaitsPerson:
			return "waiting_for_a_person"
		}
	}
	return w.State
}

// SpecModuleKey is the module key the item's specs and jobs are filed under:
// its module's, or its own when it has none.
func (w WorkItem) SpecModuleKey() string {
	if w.ModuleKey != "" {
		return w.ModuleKey
	}
	return "item-" + strconv.FormatInt(w.ID, 10)
}

// Validate checks a new item's fields.
func (w WorkItem) Validate() error {
	if w.Type != WorkFeature && w.Type != WorkBug {
		return ValidationError("choose feature or bug")
	}
	if strings.TrimSpace(w.Title) == "" {
		return ValidationError("an item needs a title")
	}
	return nil
}

// WorkTransition is one row of an item's history.
type WorkTransition struct {
	ID        int64
	Event     string
	FromStage string
	FromState string
	ToStage   string
	ToState   string
	Actor     string
	ActorKind string
	ActorID   int64
	Comment   string
	CreatedAt string
}

// WorkRun is one execution of a stage for an item.
type WorkRun struct {
	ID         int64
	WorkItemID int64
	Stage      string
	Attempt    int
	Status     string
	Ref        string
	Message    string
	Waits      string // WaitsTurn, WaitsPerson or empty
	StartedAt  string
	FinishedAt string
}

// CreateWorkItem stores a new item in its first stage, state new.
func (s *Store) CreateWorkItem(ctx context.Context, w WorkItem, firstStage string, actorID int64) (int64, error) {
	if err := w.Validate(); err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO work_items (project_id, type, title, description_md, module_id, stage, created_by)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		w.ProjectID, w.Type, strings.TrimSpace(w.Title), w.DescriptionMD, nullID(w.ModuleID), firstStage, actorID)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

const workItemColumns = `
	w.id, w.project_id, w.type, w.title, w.description_md, COALESCE(w.module_id, 0),
	COALESCE(m.key, ''), COALESCE(m.title, ''), w.stage, w.state, w.paused, w.message,
	COALESCE((SELECT r.waits FROM work_item_runs r WHERE r.work_item_id = w.id AND r.status = 'active'), ''), w.version,
	c.name, w.created_at, w.updated_at, EXISTS (SELECT 1 FROM app_requests q WHERE q.work_item_id = w.id)
	FROM work_items w
	JOIN actors c ON c.id = w.created_by
	LEFT JOIN modules m ON m.id = w.module_id`

func scanWorkItem(sc interface{ Scan(...any) error }) (WorkItem, error) {
	var w WorkItem
	err := sc.Scan(&w.ID, &w.ProjectID, &w.Type, &w.Title, &w.DescriptionMD, &w.ModuleID, &w.ModuleKey,
		&w.ModuleTitle, &w.Stage, &w.State, &w.Paused, &w.Message, &w.Waits, &w.Version, &w.CreatedBy, &w.CreatedAt, &w.UpdatedAt, &w.Requested)
	return w, err
}

func (s *Store) queryWorkItems(ctx context.Context, where string, args ...any) ([]WorkItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+workItemColumns+` `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkItem
	for rows.Next() {
		w, err := scanWorkItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// WorkItem returns one item of a project.
func (s *Store) WorkItem(ctx context.Context, projectID, id int64) (WorkItem, error) {
	w, err := scanWorkItem(s.db.QueryRowContext(ctx, `SELECT `+workItemColumns+` WHERE w.id = ? AND w.project_id = ?`, id, projectID))
	return w, notFound(err)
}

// WorkItemByID returns an item of any project.
func (s *Store) WorkItemByID(ctx context.Context, id int64) (WorkItem, error) {
	w, err := scanWorkItem(s.db.QueryRowContext(ctx, `SELECT `+workItemColumns+` WHERE w.id = ?`, id))
	return w, notFound(err)
}

// WorkFilter selects items; empty fields match everything.
type WorkFilter struct {
	Type, Stage, State string
}

// WorkItems returns a project's items, most recently changed first.
func (s *Store) WorkItems(ctx context.Context, projectID int64, f WorkFilter) ([]WorkItem, error) {
	return s.queryWorkItems(ctx, `WHERE w.project_id = ?
		AND (? = '' OR w.type = ?) AND (? = '' OR w.stage = ?) AND (? = '' OR w.state = ?)
		ORDER BY w.updated_at DESC, w.id DESC`, projectID, f.Type, f.Type, f.Stage, f.Stage, f.State, f.State)
}

// ReadyWorkItems returns the items of all projects that are ready and not
// paused, oldest change first.
func (s *Store) ReadyWorkItems(ctx context.Context) ([]WorkItem, error) {
	return s.queryWorkItems(ctx, `WHERE w.state = 'ready' AND w.paused = 0
		AND w.project_id IN (SELECT id FROM projects WHERE stopped_at IS NULL) ORDER BY w.updated_at, w.id`)
}

// WorkChange is one transition of an item, written in one transaction with
// its history row and run bookkeeping.
type WorkChange struct {
	ItemID  int64
	Version int // the version the change is based on
	Event   string
	To      WorkItem // Stage, State and Paused are used
	ActorID int64
	Comment string
	Message *string // new item message; nil keeps it

	StartRun    bool   // start a run of To.Stage (dispatch)
	FinishRunID int64  // end this run, if it is still active
	RunStatus   string // its final status
	RunMessage  string
}

// ApplyWorkChange writes a transition if the item still has c.Version, and
// returns the new version and the id of a started run. A run to finish that
// is no longer active (e.g. cancelled meanwhile) refuses the whole change
// with ErrRunEnded.
func (s *Store) ApplyWorkChange(ctx context.Context, c WorkChange) (version int, runID int64, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	var from WorkItem
	if err := tx.QueryRowContext(ctx, `SELECT stage, state, version, project_id, type FROM work_items WHERE id = ?`, c.ItemID).
		Scan(&from.Stage, &from.State, &from.Version, &from.ProjectID, &from.Type); err != nil {
		return 0, 0, notFound(err)
	}
	if from.Version != c.Version {
		return 0, 0, ErrWorkItemStale
	}
	if c.FinishRunID != 0 {
		res, err := tx.ExecContext(ctx, `
			UPDATE work_item_runs SET status = ?, message = ?, finished_at = `+isoNow+`
			WHERE id = ? AND work_item_id = ? AND status = 'active'`, c.RunStatus, c.RunMessage, c.FinishRunID, c.ItemID)
		if err != nil {
			return 0, 0, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return 0, 0, ErrRunEnded
		}
	}
	if c.To.State == WorkCancelled {
		if _, err := tx.ExecContext(ctx, `
			UPDATE work_item_runs SET status = 'cancelled', finished_at = `+isoNow+`
			WHERE work_item_id = ? AND status = 'active'`, c.ItemID); err != nil {
			return 0, 0, err
		}
	}
	msgSet, msg := 0, ""
	if c.Message != nil {
		msgSet, msg = 1, *c.Message
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE work_items SET stage = ?, state = ?, paused = ?, version = version + 1, updated_at = `+isoNow+`,
		       message = CASE WHEN ? THEN ? ELSE message END
		WHERE id = ?`, c.To.Stage, c.To.State, c.To.Paused, msgSet, msg, c.ItemID); err != nil {
		return 0, 0, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO work_item_transitions (work_item_id, event, from_stage, from_state, to_stage, to_state, actor_id, comment)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ItemID, c.Event, from.Stage, from.State, c.To.Stage, c.To.State, c.ActorID, c.Comment); err != nil {
		return 0, 0, err
	}
	if c.StartRun {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO work_item_runs (work_item_id, stage, attempt)
			VALUES (?, ?, 1 + (SELECT COUNT(*) FROM work_item_runs WHERE work_item_id = ? AND stage = ?))`,
			c.ItemID, c.To.Stage, c.ItemID, c.To.Stage)
		if err != nil {
			return 0, 0, err
		}
		if runID, err = res.LastInsertId(); err != nil {
			return 0, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	event(ctx, c.To.State == WorkFailed, "work_item."+c.Event, from.ProjectID, instrument.KV{Key: "work_item.id", Value: c.ItemID},
		instrument.KV{Key: "type", Value: from.Type}, instrument.KV{Key: "stage", Value: c.To.Stage}, instrument.KV{Key: "state", Value: c.To.State})
	return from.Version + 1, runID, nil
}

// WorkTransitions returns an item's history, oldest first.
func (s *Store) WorkTransitions(ctx context.Context, itemID int64) ([]WorkTransition, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id, t.event, t.from_stage, t.from_state, t.to_stage, t.to_state, a.name, a.kind, a.id, t.comment, t.created_at
		FROM work_item_transitions t JOIN actors a ON a.id = t.actor_id
		WHERE t.work_item_id = ? ORDER BY t.id`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkTransition
	for rows.Next() {
		var t WorkTransition
		if err := rows.Scan(&t.ID, &t.Event, &t.FromStage, &t.FromState, &t.ToStage, &t.ToState, &t.Actor,
			&t.ActorKind, &t.ActorID, &t.Comment, &t.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

const workRunColumns = `id, work_item_id, stage, attempt, status, external_ref, message, waits, started_at, COALESCE(finished_at, '') FROM work_item_runs`

func (s *Store) queryWorkRuns(ctx context.Context, where string, args ...any) ([]WorkRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+workRunColumns+` `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkRun
	for rows.Next() {
		var r WorkRun
		if err := rows.Scan(&r.ID, &r.WorkItemID, &r.Stage, &r.Attempt, &r.Status, &r.Ref, &r.Message, &r.Waits,
			&r.StartedAt, &r.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ActiveWorkRuns returns the active runs of all items, oldest first.
func (s *Store) ActiveWorkRuns(ctx context.Context) ([]WorkRun, error) {
	return s.queryWorkRuns(ctx, `WHERE status = 'active' ORDER BY id`)
}

// WorkRuns returns an item's runs, oldest first.
func (s *Store) WorkRuns(ctx context.Context, itemID int64) ([]WorkRun, error) {
	return s.queryWorkRuns(ctx, `WHERE work_item_id = ? ORDER BY id`, itemID)
}

// ActiveWorkRun returns an item's active run, if any.
func (s *Store) ActiveWorkRun(ctx context.Context, itemID int64) (WorkRun, bool, error) {
	runs, err := s.queryWorkRuns(ctx, `WHERE work_item_id = ? AND status = 'active'`, itemID)
	if err != nil || len(runs) == 0 {
		return WorkRun{}, false, err
	}
	return runs[0], true, nil
}

// SetWorkRunProgress saves an active run's ref, message and what it waits for
// (WaitsTurn, WaitsPerson or empty), and copies the message to its item. It does nothing once the run has ended.
func (s *Store) SetWorkRunProgress(ctx context.Context, runID int64, ref, message, waits string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var itemID int64
	err = tx.QueryRowContext(ctx, `
		UPDATE work_item_runs SET external_ref = ?, message = ?, waits = ? WHERE id = ? AND status = 'active'
		RETURNING work_item_id`, ref, message, waits, runID).Scan(&itemID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE work_items SET message = ? WHERE id = ?`, message, itemID); err != nil {
		return err
	}
	return tx.Commit()
}

// WorkItemSpecs returns the specs written for an item, in writing order.
func (s *Store) WorkItemSpecs(ctx context.Context, projectID, itemID int64) ([]Spec, error) {
	return s.querySpecs(ctx, `WHERE s.project_id = ? AND s.work_item_id = ? ORDER BY s.id`, projectID, itemID)
}

// DecideWorkItemSpecs approves or rejects (with a note) all of an item's
// specs that wait for approval.
func (s *Store) DecideWorkItemSpecs(ctx context.Context, projectID, itemID int64, action, note string, actorID int64) error {
	specs, err := s.WorkItemSpecs(ctx, projectID, itemID)
	if err != nil {
		return err
	}
	for _, sp := range specs {
		if sp.Status != SpecWaiting {
			continue
		}
		if err := s.DecideSpec(ctx, projectID, sp.ID, action, note, sp.Version, actorID); err != nil && !errors.Is(err, ErrSpecStale) {
			return err
		}
	}
	return nil
}

// AddFollowUpSpec stores an approved spec for an item, written by a person
// (e.g. from a QA return comment), and returns its id.
func (s *Store) AddFollowUpSpec(ctx context.Context, w WorkItem, sp Spec, actorID int64) (int64, error) {
	if err := sp.Validate(); err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO specs (project_id, module_id, module_key, module_title, work_item_id, title, summary, body_md, test_md,
		                   status, decision_note, decided_by, decided_at, created_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'approved', ?, ?, `+isoNow+`, ?)`,
		w.ProjectID, nullID(w.ModuleID), w.SpecModuleKey(), workSpecTitle(w), w.ID, sp.Title, sp.Summary, sp.BodyMD, sp.TestMD,
		sp.DecisionNote, actorID, actorID)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// FollowUpTag marks, in the decision note, the spec written from a return.
func FollowUpTag(transitionID int64) string { return fmt.Sprintf("(return %d)", transitionID) }

// FollowUp tells whether the spec was written from a return, such as what QA
// found.
func (sp Spec) FollowUp() bool {
	return sp.WorkItemID != 0 && strings.Contains(sp.DecisionNote, "(return ")
}

// workSpecTitle is the module title an item's specs are filed under.
func workSpecTitle(w WorkItem) string {
	if w.ModuleTitle != "" {
		return w.ModuleTitle
	}
	return w.Title
}

// CodingLink is the job a coding-stage run started for a spec.
type CodingLink struct {
	RunID, SpecID, JobID int64
}

// CodingLinks returns the jobs a run started, by spec id.
func (s *Store) CodingLinks(ctx context.Context, runID int64) (map[int64]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT spec_id, job_id FROM work_item_coding_jobs WHERE run_id = ?`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var spec, job int64
		if err := rows.Scan(&spec, &job); err != nil {
			return nil, err
		}
		out[spec] = job
	}
	return out, rows.Err()
}

// LinkCodingJob records the job a run started for a spec.
func (s *Store) LinkCodingJob(ctx context.Context, runID, specID, jobID int64) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO work_item_coding_jobs (run_id, spec_id, job_id) VALUES (?, ?, ?)
		ON CONFLICT (run_id, spec_id) DO UPDATE SET job_id = excluded.job_id`, runID, specID, jobID)
	return err
}
