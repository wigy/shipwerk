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
	RunID      int64
	AskedBy    string
	Question   string
	Reason     string
	Answer     string
	AnsweredBy string
	CreatedAt  string
	// The decision a person made of the answer, if any: agents follow it
	// instead of the answer.
	DecisionID    int64
	DecisionTitle string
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

// DecideAnswer makes an accepted decision of a question's answer and returns
// its id; an answer that is a decision already keeps it.
func (s *Store) DecideAnswer(ctx context.Context, projectID, questionID, actorID int64) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var question, reason, answer string
	var id int64
	if err := tx.QueryRowContext(ctx, `SELECT question, reason, answer, COALESCE(decision_id, 0) FROM questions WHERE id = ? AND project_id = ?`,
		questionID, projectID).Scan(&question, &reason, &answer, &id); err != nil {
		return 0, notFound(err)
	}
	if id != 0 {
		return id, nil
	}
	if answer = strings.TrimSpace(answer); answer == "" {
		return 0, ValidationError("answer the question first")
	}
	body := answer + "\n"
	if reason = strings.TrimSpace(reason); reason != "" {
		body += "\nWhy it was asked: " + reason + "\n"
	}
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO decisions (project_id, position, title, status, body_md, created_by, updated_by)
		VALUES (?, (SELECT COALESCE(MAX(position), 0) + 1 FROM decisions WHERE project_id = ?), ?, ?, ?, ?, ?)
		RETURNING id`, projectID, projectID, strings.Join(strings.Fields(question), " "), Decisions.DefaultStatus, body, actorID, actorID).Scan(&id); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE questions SET decision_id = ? WHERE id = ?`, id, questionID); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// Questions returns a project's questions on one topic, oldest first.
func (s *Store) Questions(ctx context.Context, projectID int64, topic string) ([]Question, error) {
	return s.queryQuestions(ctx, `WHERE q.project_id = ? AND q.topic = ?`, projectID, topic)
}

// SourceQuestions returns the questions on one topic about one source, oldest
// first.
func (s *Store) SourceQuestions(ctx context.Context, projectID int64, topic, kind, ref string) ([]Question, error) {
	return s.queryQuestions(ctx, `WHERE q.project_id = ? AND q.topic = ? AND q.source_kind = ? AND q.source_ref = ?`,
		projectID, topic, kind, ref)
}

func (s *Store) queryQuestions(ctx context.Context, where string, args ...any) ([]Question, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT q.id, q.project_id, q.topic, COALESCE(q.source_kind, ''), COALESCE(q.source_ref, ''),
		       q.run_id, a.name, q.question, q.reason, q.answer, COALESCE(b.name, ''), q.created_at,
		       COALESCE(q.decision_id, 0), COALESCE(d.title, '')
		FROM questions q
		JOIN actors a ON a.id = q.asked_by
		LEFT JOIN actors b ON b.id = q.answered_by
		LEFT JOIN decisions d ON d.id = q.decision_id
		`+where+` ORDER BY q.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Question
	for rows.Next() {
		var q Question
		if err := rows.Scan(&q.ID, &q.ProjectID, &q.Topic, &q.SourceKind, &q.SourceRef,
			&q.RunID, &q.AskedBy, &q.Question, &q.Reason, &q.Answer, &q.AnsweredBy, &q.CreatedAt,
			&q.DecisionID, &q.DecisionTitle); err != nil {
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
// skipping those already asked about it on the same topic.
func addSourceQuestions(ctx context.Context, tx *sql.Tx, projectID, runID, actorID int64, topic, kind, ref string, qs []Question) error {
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
			INSERT INTO questions (project_id, topic, source_kind, source_ref, run_id, asked_by, question, reason)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			projectID, topic, kind, ref, runID, actorID, q.Question, q.Reason); err != nil {
			return err
		}
	}
	return nil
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
