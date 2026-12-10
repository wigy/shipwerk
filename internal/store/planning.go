package store

import (
	"context"
	"database/sql"
	"errors"
)

var ErrRunActive = errors.New("an agent run is already in progress for this project")

type Run struct {
	ID           int64
	ProjectID    int64
	AgentName    string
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
}

type Module struct {
	ID        int64
	Key       string
	Title     string
	Summary   string
	BodyMD    string
	UpdatedBy string
	UpdatedAt string
}

type Relation struct {
	From  string // module key
	To    string // module key
	Kind  string // uses, depends_on, contains, extends
	Label string
}

type Question struct {
	ID         int64
	ProjectID  int64
	RunID      int64
	AskedBy    string
	Question   string
	Reason     string
	Answer     string
	AnsweredBy string
	CreatedAt  string
}

// Plan is the complete set of modules and relations an agent returns.
type Plan struct {
	Modules   []Module // Key, Title, Summary, BodyMD are used
	Relations []Relation
	Questions []Question // new questions: Question, Reason are used
}

const isoNow = `strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`

// FailStaleRuns marks runs left "running" by a previous server process as
// failed. Call once at startup.
func (s *Store) FailStaleRuns(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE agent_runs SET status = 'failed', error = 'server stopped during the run',
		       finished_at = `+isoNow+`
		WHERE status = 'running'`)
	return err
}

// StartRun records a new running agent run. Only one run per project may be
// active at a time.
func (s *Store) StartRun(ctx context.Context, projectID int64, agent Agent, startedBy int64, request string) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM agent_runs WHERE project_id = ? AND status = 'running'`,
		projectID).Scan(&n); err != nil {
		return 0, err
	}
	if n > 0 {
		return 0, ErrRunActive
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO agent_runs (project_id, agent_id, started_by, status, provider, model, request)
		VALUES (?, ?, ?, 'running', ?, ?, ?)`,
		projectID, agent.ID, startedBy, agent.Provider, agent.Model, request)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// FailRun marks a run failed, keeping whatever response was received.
func (s *Store) FailRun(ctx context.Context, runID int64, response, msg string, in, out int) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE agent_runs SET status = 'failed', response = ?, error = ?, input_tokens = ?,
		       output_tokens = ?, finished_at = `+isoNow+`
		WHERE id = ?`, response, msg, in, out, runID)
	return err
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
			INSERT INTO planning_questions (project_id, run_id, asked_by, question, reason)
			VALUES (?, ?, ?, ?, ?)`, projectID, runID, actorID, q.Question, q.Reason); err != nil {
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

func (s *Store) Modules(ctx context.Context, projectID int64) ([]Module, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.id, m.key, m.title, m.summary, m.body_md, a.name, m.updated_at
		FROM modules m JOIN actors a ON a.id = m.updated_by
		WHERE m.project_id = ? ORDER BY m.position, m.id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Module
	for rows.Next() {
		var m Module
		if err := rows.Scan(&m.ID, &m.Key, &m.Title, &m.Summary, &m.BodyMD, &m.UpdatedBy, &m.UpdatedAt); err != nil {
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

func (s *Store) Questions(ctx context.Context, projectID int64) ([]Question, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT q.id, q.project_id, q.run_id, a.name, q.question, q.reason, q.answer, COALESCE(b.name, ''), q.created_at
		FROM planning_questions q
		JOIN actors a ON a.id = q.asked_by
		LEFT JOIN actors b ON b.id = q.answered_by
		WHERE q.project_id = ? ORDER BY q.id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Question
	for rows.Next() {
		var q Question
		if err := rows.Scan(&q.ID, &q.ProjectID, &q.RunID, &q.AskedBy, &q.Question, &q.Reason, &q.Answer, &q.AnsweredBy, &q.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// AnswerQuestion stores (or clears, when empty) the answer to a question of
// the given project.
func (s *Store) AnswerQuestion(ctx context.Context, projectID, questionID int64, answer string, actorID int64) error {
	var res sql.Result
	var err error
	if answer == "" {
		res, err = s.db.ExecContext(ctx, `
			UPDATE planning_questions SET answer = '', answered_by = NULL, answered_at = NULL
			WHERE id = ? AND project_id = ?`, questionID, projectID)
	} else {
		res, err = s.db.ExecContext(ctx, `
			UPDATE planning_questions SET answer = ?, answered_by = ?, answered_at = `+isoNow+`
			WHERE id = ? AND project_id = ?`, answer, actorID, questionID, projectID)
	}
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

func (s *Store) Runs(ctx context.Context, projectID int64, limit int) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, r.project_id, g.name, a.name, r.status, r.provider, r.model, r.request,
		       r.response, r.error, r.input_tokens, r.output_tokens, r.started_at,
		       COALESCE(r.finished_at, '')
		FROM agent_runs r
		JOIN agents g ON g.id = r.agent_id
		JOIN actors a ON a.id = r.started_by
		WHERE r.project_id = ? ORDER BY r.id DESC LIMIT ?`, projectID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		var r Run
		if err := rows.Scan(&r.ID, &r.ProjectID, &r.AgentName, &r.StartedBy, &r.Status, &r.Provider,
			&r.Model, &r.Request, &r.Response, &r.Error, &r.InputTokens, &r.OutputTokens,
			&r.StartedAt, &r.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
