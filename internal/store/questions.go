package store

import (
	"context"
	"database/sql"
)

// Topics group questions by the work that asked them.
const TopicPlanning = "planning"

// Question is something an agent needs a human to answer.
type Question struct {
	ID         int64
	ProjectID  int64
	Topic      string
	RunID      int64
	AskedBy    string
	Question   string
	Reason     string
	Answer     string
	AnsweredBy string
	CreatedAt  string
}

// Questions returns a project's questions on one topic, oldest first.
func (s *Store) Questions(ctx context.Context, projectID int64, topic string) ([]Question, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT q.id, q.project_id, q.topic, q.run_id, a.name, q.question, q.reason, q.answer, COALESCE(b.name, ''), q.created_at
		FROM questions q
		JOIN actors a ON a.id = q.asked_by
		LEFT JOIN actors b ON b.id = q.answered_by
		WHERE q.project_id = ? AND q.topic = ? ORDER BY q.id`, projectID, topic)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Question
	for rows.Next() {
		var q Question
		if err := rows.Scan(&q.ID, &q.ProjectID, &q.Topic, &q.RunID, &q.AskedBy, &q.Question, &q.Reason, &q.Answer, &q.AnsweredBy, &q.CreatedAt); err != nil {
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
