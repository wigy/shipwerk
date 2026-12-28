package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

var ErrRunActive = errors.New("this agent is already working on it")

// ErrRunEnded means a run's results arrived after it was stopped or
// otherwise ended; they are discarded.
var ErrRunEnded = errors.New("the run has already ended (stopped?); its results were discarded")

// InterruptedError is the error of runs a server restart interrupted.
const InterruptedError = "interrupted: the server stopped during the run"

// AgentBusyError means all of an agent's parallel run slots are taken.
type AgentBusyError struct {
	Agent   string
	Running int
	Max     int
}

func (e AgentBusyError) Error() string {
	return fmt.Sprintf("%s is busy: %d of %d parallel runs in progress (raise the limit in Settings)", e.Agent, e.Running, e.Max)
}

// nullID maps 0 to SQL NULL for optional references.
func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

type Run struct {
	ID           int64
	ProjectID    int64
	ProjectName  string
	AgentKey     string
	AgentName    string
	ModuleID     int64  // 0 when the run isn't about one module
	ModuleKey    string // empty if none, or the module was removed
	StartedBy    string
	Status       string // running, done, failed
	Provider     string
	Model        string
	Request      string
	Response     string
	Error        string
	InputTokens  int
	OutputTokens int
	StartedAt    string
	FinishedAt   string
	StoppedBy    string // who stopped the run, empty if nobody did
	Note         string // what happened with its results afterwards
}

// Outcome is how the run ended, or "running": done, failed, stopped or
// interrupted (by a server restart).
func (r Run) Outcome() string {
	switch {
	case r.Status == "failed" && r.StoppedBy != "":
		return "stopped"
	case r.Status == "failed" && (r.Error == InterruptedError || r.Error == "server stopped during the run"):
		return "interrupted"
	}
	return r.Status
}

type Module struct {
	ID        int64
	Key       string
	Title     string
	Summary   string
	BodyMD    string
	Status    string // one of ModuleStatuses; not set by agents
	UpdatedBy string
	UpdatedAt string
}

// ModuleStatuses are the allowed module states, in display order.
var ModuleStatuses = []string{"planned", "in_progress", "complete"}

// SetModuleStatus records how far a module is.
func (s *Store) SetModuleStatus(ctx context.Context, projectID, moduleID int64, status string, actorID int64) error {
	if !slices.Contains(ModuleStatuses, status) {
		return ValidationError("unknown module status " + status)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE modules SET status = ?, updated_by = ?, updated_at = `+isoNow+`
		WHERE project_id = ? AND id = ? AND status IS NOT ?`, status, actorID, projectID, moduleID, status)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	var one int
	return notFound(s.db.QueryRowContext(ctx,
		`SELECT 1 FROM modules WHERE project_id = ? AND id = ?`, projectID, moduleID).Scan(&one))
}

type Relation struct {
	From  string // module key
	To    string // module key
	Kind  string // uses, depends_on, contains, extends
	Label string
}

// Plan is the complete set of modules and relations an agent returns.
type Plan struct {
	Modules   []Module // Key, Title, Summary, BodyMD are used; Status if set
	Relations []Relation
	Questions []Question // new questions: Question, Reason are used
	Icon      string     // the project's icon (SVG), used while it has none
}

const isoNow = `strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`

// FailStaleRuns marks runs left "running" by a previous server process as
// failed. Call once at startup.
func (s *Store) FailStaleRuns(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE agent_runs SET status = 'failed', error = ?, finished_at = `+isoNow+`
		WHERE status = 'running'`, InterruptedError)
	return err
}

// StartRun records a new running agent run, optionally about one module
// (moduleID 0 for none). An agent runs at most once at a time per project and
// module, so e.g. writing specs doesn't block planning. A stopped project
// refuses the agents that begin new work (ErrProjectStopped).
func (s *Store) StartRun(ctx context.Context, projectID int64, agent Agent, moduleID, startedBy int64, request string) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if startsWork[agent.Key] {
		if err := projectRuns(ctx, tx, projectID); err != nil {
			return 0, err
		}
	}
	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM agent_runs
		 WHERE project_id = ? AND agent_id = ? AND module_id IS ? AND status = 'running'`,
		projectID, agent.ID, nullID(moduleID)).Scan(&n); err != nil {
		return 0, err
	}
	if n > 0 {
		return 0, ErrRunActive
	}
	var running, maxParallel int
	var stopped bool
	if err := tx.QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM agent_runs WHERE agent_id = ? AND status = 'running'), max_parallel, stopped
		FROM agents WHERE id = ?`, agent.ID, agent.ID).Scan(&running, &maxParallel, &stopped); err != nil {
		return 0, err
	}
	if stopped {
		return 0, AgentStoppedError{Agent: agent.Name}
	}
	if running >= maxParallel {
		return 0, AgentBusyError{Agent: agent.Name, Running: running, Max: maxParallel}
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO agent_runs (project_id, agent_id, module_id, started_by, status, provider, model, request)
		VALUES (?, ?, ?, ?, 'running', ?, ?, ?)`,
		projectID, agent.ID, nullID(moduleID), startedBy, agent.Provider, agent.Model, request)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// FailRun marks a running run failed, keeping whatever response was
// received. A run that already ended (e.g. stopped) keeps its outcome but
// gets the response and token counts.
func (s *Store) FailRun(ctx context.Context, runID int64, response, msg string, in, out int) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE agent_runs SET response = ?, input_tokens = ?, output_tokens = ?,
		       error = CASE WHEN status = 'running' THEN ? ELSE error END,
		       finished_at = COALESCE(finished_at, `+isoNow+`),
		       status = CASE WHEN status = 'running' THEN 'failed' ELSE status END
		WHERE id = ?`, response, in, out, msg, runID)
	return err
}

// SetRunNote records what happened with a run's results after it ended.
func (s *Store) SetRunNote(ctx context.Context, runID int64, note string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE agent_runs SET note = ? WHERE id = ?`, note, runID)
	return err
}

// finishRun marks a running run done inside a transaction that stores its
// results. If the run is no longer running (stopped meanwhile) it returns
// ErrRunEnded, so the caller rolls back and no results are kept.
func finishRun(ctx context.Context, tx *sql.Tx, runID int64, response string, in, out int) error {
	res, err := tx.ExecContext(ctx, `
		UPDATE agent_runs SET status = 'done', response = ?, input_tokens = ?, output_tokens = ?,
		       finished_at = `+isoNow+`
		WHERE id = ? AND status = 'running'`, response, in, out, runID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err == nil {
			err = ErrRunEnded
		}
		return err
	}
	return nil
}

// StopRun ends a running run as stopped by actorID. It reports whether the
// run was running; stopping a finished run changes nothing.
func (s *Store) StopRun(ctx context.Context, runID, actorID int64) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE agent_runs SET status = 'failed', stopped_by = ?, finished_at = `+isoNow+`,
		       error = 'stopped by ' || (SELECT name FROM actors WHERE id = ?)
		WHERE id = ? AND status = 'running'`, actorID, actorID, runID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		var one int
		err = notFound(s.db.QueryRowContext(ctx, `SELECT 1 FROM agent_runs WHERE id = ?`, runID).Scan(&one))
	}
	return n > 0, err
}

// RunningRunIDs returns the ids of an agent's running runs, all projects.
func (s *Store) RunningRunIDs(ctx context.Context, agentID int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM agent_runs WHERE agent_id = ? AND status = 'running' ORDER BY id`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Run returns one run of any project.
func (s *Store) Run(ctx context.Context, id int64) (Run, error) {
	runs, err := s.queryRuns(ctx, `WHERE r.id = ?`, id)
	if err != nil {
		return Run{}, err
	}
	if len(runs) == 0 {
		return Run{}, ErrNotFound
	}
	return runs[0], nil
}

// ApplyPlan replaces the project's modules and relations with plan, adds the
// new questions and marks the run done, all attributed to actorID (the agent).
// Modules are matched by key so their identity survives re-planning.
func (s *Store) ApplyPlan(ctx context.Context, projectID, runID, actorID int64, plan Plan, response string, in, out int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := finishRun(ctx, tx, runID, response, in, out); err != nil {
		return err
	}
	if err := applyPlan(ctx, tx, projectID, runID, actorID, plan); err != nil {
		return err
	}
	return tx.Commit()
}

// applyPlan replaces the project's modules and relations with plan and adds
// its questions, and its icon if the project has none, inside tx. A module with a Status gets it (an import knows
// what exists); otherwise a module keeps its status.
func applyPlan(ctx context.Context, tx *sql.Tx, projectID, runID, actorID int64, plan Plan) error {
	if plan.Icon != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE projects SET icon = ? WHERE id = ? AND icon = ''`, plan.Icon, projectID); err != nil {
			return err
		}
	}
	ids := map[string]int64{}
	for i, m := range plan.Modules {
		var id int64
		err := tx.QueryRowContext(ctx, `
			INSERT INTO modules (project_id, key, title, summary, body_md, position, created_by, updated_by)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (project_id, key) DO UPDATE SET
			    title = excluded.title, summary = excluded.summary, body_md = excluded.body_md,
			    position = excluded.position, updated_by = excluded.updated_by, updated_at = `+isoNow+`
			RETURNING id`,
			projectID, m.Key, m.Title, m.Summary, m.BodyMD, i, actorID, actorID).Scan(&id)
		if err != nil {
			return err
		}
		ids[m.Key] = id
		if m.Status != "" {
			if !slices.Contains(ModuleStatuses, m.Status) {
				return ValidationError("unknown module status " + m.Status)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE modules SET status = ? WHERE id = ?`, m.Status, id); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM module_relations WHERE project_id = ?`, projectID); err != nil {
		return err
	}
	// Remove modules the plan no longer has.
	rows, err := tx.QueryContext(ctx, `SELECT id, key FROM modules WHERE project_id = ?`, projectID)
	if err != nil {
		return err
	}
	var stale []int64
	for rows.Next() {
		var id int64
		var key string
		if err := rows.Scan(&id, &key); err != nil {
			rows.Close()
			return err
		}
		if _, ok := ids[key]; !ok {
			stale = append(stale, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range stale {
		if _, err := tx.ExecContext(ctx, `DELETE FROM modules WHERE id = ?`, id); err != nil {
			return err
		}
	}
	for _, r := range plan.Relations {
		from, ok1 := ids[r.From]
		to, ok2 := ids[r.To]
		if !ok1 || !ok2 {
			return errors.New("relation refers to an unknown module: " + r.From + " -> " + r.To)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO module_relations (project_id, from_module_id, to_module_id, kind, label, created_by)
			VALUES (?, ?, ?, ?, ?, ?)`, projectID, from, to, r.Kind, r.Label, actorID); err != nil {
			return err
		}
	}
	for _, q := range plan.Questions {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO questions (project_id, topic, run_id, asked_by, question, reason)
			VALUES (?, ?, ?, ?, ?, ?)`, projectID, TopicPlanning, runID, actorID, q.Question, q.Reason); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Modules(ctx context.Context, projectID int64) ([]Module, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.id, m.key, m.title, m.summary, m.body_md, m.status, a.name, m.updated_at
		FROM modules m JOIN actors a ON a.id = m.updated_by
		WHERE m.project_id = ? ORDER BY m.position, m.id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Module
	for rows.Next() {
		var m Module
		if err := rows.Scan(&m.ID, &m.Key, &m.Title, &m.Summary, &m.BodyMD, &m.Status, &m.UpdatedBy, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) Relations(ctx context.Context, projectID int64) ([]Relation, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.key, t.key, r.kind, r.label
		FROM module_relations r
		JOIN modules f ON f.id = r.from_module_id
		JOIN modules t ON t.id = r.to_module_id
		WHERE r.project_id = ? ORDER BY r.id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Relation
	for rows.Next() {
		var r Relation
		if err := rows.Scan(&r.From, &r.To, &r.Kind, &r.Label); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Runs returns a project's most recent runs, newest first.
func (s *Store) Runs(ctx context.Context, projectID int64, limit int) ([]Run, error) {
	return s.queryRuns(ctx, `WHERE r.project_id = ? ORDER BY r.id DESC LIMIT ?`, projectID, limit)
}

// ModuleRuns returns the latest runs of one agent about one module.
func (s *Store) ModuleRuns(ctx context.Context, projectID, moduleID int64, agentKey string, limit int) ([]Run, error) {
	return s.queryRuns(ctx, `WHERE r.project_id = ? AND r.module_id = ? AND g.key = ? ORDER BY r.id DESC LIMIT ?`,
		projectID, moduleID, agentKey, limit)
}

// AgentRuns returns the latest runs of one agent in a project.
func (s *Store) AgentRuns(ctx context.Context, projectID int64, agentKey string, limit int) ([]Run, error) {
	return s.queryRuns(ctx, `WHERE r.project_id = ? AND g.key = ? ORDER BY r.id DESC LIMIT ?`, projectID, agentKey, limit)
}

// ActiveRuns returns a project's runs that are still running.
func (s *Store) ActiveRuns(ctx context.Context, projectID int64) ([]Run, error) {
	return s.queryRuns(ctx, `WHERE r.project_id = ? AND r.status = 'running' ORDER BY r.id`, projectID)
}

func (s *Store) queryRuns(ctx context.Context, where string, args ...any) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, r.project_id, p.name, g.key, g.name, COALESCE(r.module_id, 0), COALESCE(m.key, ''),
		       a.name, r.status, r.provider, r.model, r.request,
		       r.response, r.error, r.input_tokens, r.output_tokens, r.started_at,
		       COALESCE(r.finished_at, ''), COALESCE(sb.name, ''), r.note
		FROM agent_runs r
		JOIN projects p ON p.id = r.project_id
		LEFT JOIN actors sb ON sb.id = r.stopped_by
		JOIN agents g ON g.id = r.agent_id
		JOIN actors a ON a.id = r.started_by
		LEFT JOIN modules m ON m.id = r.module_id
		`+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		var r Run
		if err := rows.Scan(&r.ID, &r.ProjectID, &r.ProjectName, &r.AgentKey, &r.AgentName, &r.ModuleID, &r.ModuleKey,
			&r.StartedBy, &r.Status, &r.Provider,
			&r.Model, &r.Request, &r.Response, &r.Error, &r.InputTokens, &r.OutputTokens,
			&r.StartedAt, &r.FinishedAt, &r.StoppedBy, &r.Note); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CompleteRun marks a running agent run done. It returns ErrRunEnded if the
// run was stopped meanwhile.
func (s *Store) CompleteRun(ctx context.Context, runID int64, response string, in, out int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := finishRun(ctx, tx, runID, response, in, out); err != nil {
		return err
	}
	return tx.Commit()
}
