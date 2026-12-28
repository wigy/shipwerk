package store

import (
	"context"
	"database/sql"
	"strings"
)

// Topics group questions by the work that asked them.
const (
	TopicPlanning = "planning"
	TopicSpecs    = "specs"
)

// SourceModule is the source kind of questions about a module; the source ref
// is the module's key.
const SourceModule = "module"

// Question is something an agent needs a human to answer.
type Question struct {
	ID         int64
	ProjectID  int64
	Topic      string
	SourceKind string // what the question is about; empty if the whole project
	SourceRef  string
	// SourceTitle is the module's, work item's or spec's title, if it still exists.
	SourceTitle string
	RunID       int64
	AskedBy     string
	Question    string
	Reason      string
	Suggestion  string // the answer the agent would pick, if it gave one
	Answer      string
	AnsweredBy  string
	CreatedAt   string
	// The decision the answer was made into, if any: agents follow it instead
	// of the answer. Older versions had a button for that; every agent gets
	// every answer now.
	DecisionID    int64
	DecisionTitle string
}

// About says what the question is about.
func (q Question) About() string {
	name := q.SourceTitle
	if name == "" {
		name = q.SourceRef
	}
	switch q.SourceKind {
	case SourceModule:
		return "module " + name
	case SourceWorkItem:
		return "work item " + name
	case SourceSpec:
		return "spec " + name
	}
	return "the project"
}

// AnswerText is the answer for agents' prompts: empty if there is none, and
// a pointer to the decision once the answer became one.
func (q Question) AnswerText() string {
	if a := strings.TrimSpace(q.Answer); a == "" || q.DecisionID == 0 {
		return a
	}
	return "This became the project decision \"" + q.DecisionTitle + "\"; follow the decision."
}

// AnsweredQuestions returns a project's answered questions on every topic,
// oldest first.
func (s *Store) AnsweredQuestions(ctx context.Context, projectID int64) ([]Question, error) {
	return s.queryQuestions(ctx, `WHERE q.project_id = ? AND trim(q.answer) != ''`, projectID)
}

// OtherAnswers returns a project's answered questions that are neither the
// planner's nor about the given source, oldest first.
func (s *Store) OtherAnswers(ctx context.Context, projectID int64, kind, ref string) ([]Question, error) {
	return s.queryQuestions(ctx, `WHERE q.project_id = ? AND q.topic != ? AND trim(q.answer) != ''
		AND NOT (COALESCE(q.source_kind, '') = ? AND COALESCE(q.source_ref, '') = ?)`, projectID, TopicPlanning, kind, ref)
}

// Questions returns a project's questions on one topic, oldest first.
func (s *Store) Questions(ctx context.Context, projectID int64, topic string) ([]Question, error) {
	return s.queryQuestions(ctx, `WHERE q.project_id = ? AND q.topic = ?`, projectID, topic)
}

// openQuestion is the condition on questions q for one that still waits for
// an answer: a done or cancelled work item's no longer does.
const openQuestion = `TRIM(q.answer) = '' AND NOT (COALESCE(q.source_kind, '') = 'work_item' AND EXISTS (
	SELECT 1 FROM work_items wi WHERE wi.project_id = q.project_id AND wi.id = CAST(q.source_ref AS INTEGER)
		AND wi.state IN ('done', 'cancelled')))`

// OpenWorkItemQuestions returns a project's open questions about work items,
// oldest first.
func (s *Store) OpenWorkItemQuestions(ctx context.Context, projectID int64) ([]Question, error) {
	return s.queryQuestions(ctx, `WHERE q.project_id = ? AND q.source_kind = ? AND `+openQuestion, projectID, SourceWorkItem)
}

// SourceQuestions returns the questions on one topic about one source, oldest
// first.
func (s *Store) SourceQuestions(ctx context.Context, projectID int64, topic, kind, ref string) ([]Question, error) {
	return s.queryQuestions(ctx, `WHERE q.project_id = ? AND q.topic = ? AND q.source_kind = ? AND q.source_ref = ?`,
		projectID, topic, kind, ref)
}

// ModulesWithNewAnswers returns the keys of the modules whose spec questions
// are all answered, at least one by a person since the last successful run of
// the spec writer (agentKey) on the module started: what that run didn't know.
func (s *Store) ModulesWithNewAnswers(ctx context.Context, projectID int64, agentKey string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.key FROM modules m
		JOIN questions q ON q.project_id = m.project_id AND q.topic = ?2 AND q.source_kind = ?3 AND q.source_ref = m.key
		WHERE m.project_id = ?1
		GROUP BY m.id
		HAVING SUM(TRIM(q.answer) = '') = 0
		   AND MAX(CASE WHEN q.answered_by != q.asked_by THEN q.answered_at END) >
		       (SELECT MAX(r.started_at) FROM agent_runs r JOIN agents a ON a.id = r.agent_id
		        WHERE r.module_id = m.id AND a.key = ?4 AND r.status = 'done')`,
		projectID, TopicSpecs, SourceModule, agentKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		out[key] = true
	}
	return out, rows.Err()
}

func (s *Store) queryQuestions(ctx context.Context, where string, args ...any) ([]Question, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT q.id, q.project_id, q.topic, COALESCE(q.source_kind, ''), COALESCE(q.source_ref, ''),
		       q.run_id, a.name, q.question, q.reason, q.suggestion, q.answer, COALESCE(b.name, ''), q.created_at,
		       COALESCE(q.decision_id, 0), COALESCE(d.title, ''), COALESCE(m.title, w.title, sp.title, '')
		FROM questions q
		JOIN actors a ON a.id = q.asked_by
		LEFT JOIN actors b ON b.id = q.answered_by
		LEFT JOIN decisions d ON d.id = q.decision_id
		LEFT JOIN modules m ON q.source_kind = 'module' AND m.project_id = q.project_id AND m.key = q.source_ref
		LEFT JOIN work_items w ON q.source_kind = 'work_item' AND w.project_id = q.project_id AND w.id = CAST(q.source_ref AS INTEGER)
		LEFT JOIN specs sp ON q.source_kind = 'spec' AND sp.project_id = q.project_id AND sp.id = CAST(q.source_ref AS INTEGER)
		`+where+` ORDER BY q.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Question
	for rows.Next() {
		var q Question
		if err := rows.Scan(&q.ID, &q.ProjectID, &q.Topic, &q.SourceKind, &q.SourceRef,
			&q.RunID, &q.AskedBy, &q.Question, &q.Reason, &q.Suggestion, &q.Answer, &q.AnsweredBy, &q.CreatedAt,
			&q.DecisionID, &q.DecisionTitle, &q.SourceTitle); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// normalizeQuestion ignores case, spacing and closing punctuation, to
// recognize a question that was already asked.
func normalizeQuestion(q string) string {
	return strings.TrimRight(strings.Join(strings.Fields(strings.ToLower(q)), " "), " ?.!:")
}

// addSourceQuestions stores the questions an agent asked about one source,
// skipping those already asked about it on the same topic. With auto, a
// question's suggestion is its answer, by the agent.
func addSourceQuestions(ctx context.Context, tx *sql.Tx, projectID, runID, actorID int64, topic, kind, ref string, qs []Question, auto bool) error {
	if len(qs) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT question FROM questions
		WHERE project_id = ? AND topic = ? AND source_kind = ? AND source_ref = ?`, projectID, topic, kind, ref)
	if err != nil {
		return err
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return err
		}
		seen[normalizeQuestion(text)] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, q := range qs {
		n := normalizeQuestion(q.Question)
		if seen[n] {
			continue
		}
		seen[n] = true
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO questions (project_id, topic, source_kind, source_ref, run_id, asked_by, question, reason, suggestion)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			projectID, topic, kind, ref, runID, actorID, q.Question, q.Reason, q.Suggestion); err != nil {
			return err
		}
	}
	if auto {
		return answerWithSuggestions(ctx, tx, projectID, topic, kind, ref)
	}
	return nil
}

// answerWithSuggestions answers a source's open questions that have a
// suggestion with it, attributed to the agent that asked.
func answerWithSuggestions(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, projectID int64, topic, kind, ref string) error {
	_, err := db.ExecContext(ctx, `
		UPDATE questions SET answer = suggestion, answered_by = asked_by, answered_at = `+isoNow+`
		WHERE project_id = ? AND topic = ? AND source_kind = ? AND source_ref = ?
		  AND answer = '' AND TRIM(suggestion) != '' AND decision_id IS NULL`, projectID, topic, kind, ref)
	return err
}

// AnswerWithSuggestions answers the open spec questions about one source
// (a module or work item) with their suggestions, when the project's
// answer_questions checkpoint is automatic. It reports whether it is.
func (s *Store) AnswerWithSuggestions(ctx context.Context, projectID int64, kind, ref string) (bool, error) {
	cp, err := s.ProjectCheckpoint(ctx, projectID, "answer_questions")
	if err != nil || !cp.IsAuto() {
		return false, err
	}
	return true, answerWithSuggestions(ctx, s.db, projectID, TopicSpecs, kind, ref)
}

// AutoAnswered reports whether the question's answer is its asker's own
// suggestion, given automatically.
func (q Question) AutoAnswered() bool {
	return q.Answer != "" && q.AnsweredBy == q.AskedBy && q.Answer == q.Suggestion
}

// AnswerQuestion stores (or clears, when empty) the answer to a question of
// the given project.
func (s *Store) AnswerQuestion(ctx context.Context, projectID, questionID int64, answer string, actorID int64) error {
	var res sql.Result
	var err error
	if answer == "" {
		res, err = s.db.ExecContext(ctx, `
			UPDATE questions SET answer = '', answered_by = NULL, answered_at = NULL
			WHERE id = ? AND project_id = ?`, questionID, projectID)
	} else {
		res, err = s.db.ExecContext(ctx, `
			UPDATE questions SET answer = ?, answered_by = ?, answered_at = `+isoNow+`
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
