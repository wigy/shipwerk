package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"regexp"
	"strconv"
	"strings"
)

// SourceSpec is the source kind of answers to the open questions noted in a
// spec's plan; the source ref is the spec's id. Such a question is stored
// only while it has an answer.
const SourceSpec = "spec"

var (
	openQuestionsHeading = regexp.MustCompile(`(?i)^(#{1,6})[ \t]+(?:[\d.]+[ \t]+)?open questions?\b`)
	anyHeading           = regexp.MustCompile(`^(#{1,6})[ \t]`)
	listItem             = regexp.MustCompile(`^ {0,3}(?:[-*+]|\d+[.)])[ \t]+(.*)$`)
)

// SplitOpenQuestions takes the "Open questions" section out of a spec's plan
// and returns the rest and the questions, one per list item (or paragraph).
// Specs written before the spec writer asked such things properly have one.
func SplitOpenQuestions(body string) (rest string, questions []string) {
	var keep []string
	var cur []string
	flush := func() {
		q := strings.TrimSpace(strings.Join(cur, "\n"))
		cur = nil
		if n := normalizeQuestion(q); n != "" && n != "none" {
			questions = append(questions, q)
		}
	}
	level, fenced := 0, false // level of the section's heading while inside it
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
		}
		if !fenced {
			if h := anyHeading.FindStringSubmatch(line); level > 0 && h != nil && len(h[1]) <= level {
				flush()
				level = 0
			}
			if h := openQuestionsHeading.FindStringSubmatch(line); level == 0 && h != nil {
				level = len(h[1])
				continue
			}
		}
		if level == 0 {
			keep = append(keep, line)
			continue
		}
		if m := listItem.FindStringSubmatch(line); m != nil && !fenced {
			flush()
			line = m[1]
		} else if strings.TrimSpace(line) == "" && !fenced {
			flush()
			continue
		}
		cur = append(cur, strings.TrimSpace(line))
	}
	flush()
	return strings.Join(keep, "\n"), questions
}

// QuestionKey identifies a question noted in a spec by its text.
func QuestionKey(question string) string {
	sum := sha256.Sum256([]byte(normalizeQuestion(question)))
	return hex.EncodeToString(sum[:8])
}

// SpecQuestions returns the open questions noted in a spec with their
// answers, then answered ones its plan no longer has.
func (s *Store) SpecQuestions(ctx context.Context, sp Spec) ([]Question, error) {
	stored, err := s.SourceQuestions(ctx, sp.ProjectID, TopicSpecs, SourceSpec, strconv.FormatInt(sp.ID, 10))
	if err != nil {
		return nil, err
	}
	answered := map[string]Question{}
	for _, q := range stored {
		answered[QuestionKey(q.Question)] = q
	}
	var out []Question
	seen := map[string]bool{}
	_, noted := SplitOpenQuestions(sp.BodyMD)
	for _, text := range noted {
		key := QuestionKey(text)
		if seen[key] {
			continue
		}
		seen[key] = true
		q, ok := answered[key]
		if !ok {
			q = Question{ProjectID: sp.ProjectID, Topic: TopicSpecs, SourceKind: SourceSpec,
				SourceRef: strconv.FormatInt(sp.ID, 10), SourceTitle: sp.Title, AskedBy: sp.CreatedBy, Question: text}
		}
		out = append(out, q)
	}
	for _, q := range stored {
		if !seen[QuestionKey(q.Question)] {
			out = append(out, q)
		}
	}
	return out, nil
}

// AnswerSpecQuestion stores the answer to the question with the given key
// (QuestionKey) of a spec. An empty answer removes it.
func (s *Store) AnswerSpecQuestion(ctx context.Context, sp Spec, key, answer string, actorID int64) error {
	qs, err := s.SpecQuestions(ctx, sp)
	if err != nil {
		return err
	}
	for _, q := range qs {
		if QuestionKey(q.Question) != key {
			continue
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		// Look again inside the transaction: two saves may race.
		id, err := specQuestionID(ctx, tx, sp, key)
		if err != nil {
			return err
		}
		switch {
		case answer == "":
			_, err = tx.ExecContext(ctx, `DELETE FROM questions WHERE id = ?`, id)
		case id != 0:
			_, err = tx.ExecContext(ctx, `UPDATE questions SET answer = ?, answered_by = ?, answered_at = `+isoNow+` WHERE id = ?`, answer, actorID, id)
		default:
			_, err = tx.ExecContext(ctx, `
				INSERT INTO questions (project_id, topic, source_kind, source_ref, run_id, asked_by, question, reason, answer, answered_by, answered_at)
				SELECT project_id, ?, ?, CAST(id AS TEXT), run_id, created_by, ?, '', ?, ?, `+isoNow+` FROM specs WHERE id = ? AND project_id = ?`,
				TopicSpecs, SourceSpec, q.Question, answer, actorID, sp.ID, sp.ProjectID)
		}
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	return ErrNotFound
}

// specQuestionID finds a spec's stored question; 0 if there is none.
func specQuestionID(ctx context.Context, tx *sql.Tx, sp Spec, key string) (int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, question FROM questions WHERE project_id = ? AND source_kind = ? AND source_ref = ?`,
		sp.ProjectID, SourceSpec, strconv.FormatInt(sp.ID, 10))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			return 0, err
		}
		if QuestionKey(text) == key {
			return id, nil
		}
	}
	return 0, rows.Err()
}
