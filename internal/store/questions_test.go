package store

import (
	"context"
	"strings"
	"testing"
)

func TestSpecQuestions(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	wigy, _ := s.ActorByName(ctx, "wigy")
	agent, err := s.Agent(ctx, "module_to_specs")
	if err != nil {
		t.Fatal(err)
	}
	apply := func(key string, specs []Spec, questions ...string) error {
		t.Helper()
		run, err := s.StartRun(ctx, 1, agent, 0, wigy.ID, "p")
		if err != nil {
			t.Fatal(err)
		}
		var qs []Question
		for _, q := range questions {
			qs = append(qs, Question{Question: q})
		}
		err = s.ApplySpecs(ctx, 1, run, agent.ActorID, Module{Key: key, Title: key}, specs, qs, "r", 1, 1)
		if err != nil {
			if err := s.FailRun(ctx, run, "", "x", 0, 0); err != nil {
				t.Fatal(err)
			}
		}
		return err
	}
	if err := apply("store", nil, "Which format?", "which  FORMAT"); err != nil {
		t.Fatal(err)
	}
	if err := apply("store", nil, " Which format ?", "Which limit?"); err != nil {
		t.Fatal(err)
	}
	if err := apply("ui", nil, "Which format?"); err != nil { // another source
		t.Fatal(err)
	}
	qs, err := s.SourceQuestions(ctx, 1, TopicSpecs, SourceModule, "store")
	if err != nil || len(qs) != 2 || qs[0].Question != "Which format?" || qs[1].Question != "Which limit?" ||
		qs[0].AskedBy != "spec-writer" || qs[0].SourceRef != "store" {
		t.Fatalf("store questions: %+v %v", qs, err)
	}
	if all, _ := s.Questions(ctx, 1, TopicSpecs); len(all) != 3 {
		t.Fatalf("spec questions: %+v", all)
	}
	if planning, _ := s.Questions(ctx, 1, TopicPlanning); len(planning) != 0 {
		t.Fatalf("planning questions: %+v", planning)
	}

	// A failure while saving questions keeps neither them nor the specs.
	if _, err := s.db.Exec(`CREATE TRIGGER boom BEFORE INSERT ON questions WHEN NEW.question = 'boom'
		BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	if err := apply("store", []Spec{{Title: "t", BodyMD: "p"}}, "Fine?", "boom"); err == nil {
		t.Fatal("expected failure")
	}
	if specs, _ := s.ModuleSpecs(ctx, 1, "store"); len(specs) != 0 {
		t.Fatalf("specs stored: %+v", specs)
	}
	if all, _ := s.Questions(ctx, 1, TopicSpecs); len(all) != 3 {
		t.Fatalf("questions stored: %+v", all)
	}
}

// Answers about other sources are told apart from a source's own and the
// planner's, and carry their module's title.
func TestOtherAnswers(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	wigy, _ := s.ActorByName(ctx, "wigy")
	planner, _ := s.Agent(ctx, "vision_to_plan")
	writer, _ := s.Agent(ctx, "module_to_specs")
	run, err := s.StartRun(ctx, 1, planner, 0, wigy.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyPlan(ctx, 1, run, planner.ActorID, Plan{Modules: []Module{{Key: "a", Title: "Module A"}, {Key: "b", Title: "Module B"}},
		Questions: []Question{{Question: "Plan?"}}}, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	mods, _ := s.Modules(ctx, 1)
	for _, m := range mods {
		run, err := s.StartRun(ctx, 1, writer, m.ID, wigy.ID, "p")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ApplySpecs(ctx, 1, run, writer.ActorID, m, nil, []Question{{Question: "About " + m.Key + "?"}, {Question: "Open?"}}, "", 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, topic := range []string{TopicPlanning, TopicSpecs} {
		qs, _ := s.Questions(ctx, 1, topic)
		for _, q := range qs {
			if q.Question != "Open?" {
				s.AnswerQuestion(ctx, 1, q.ID, "Yes.", wigy.ID)
			}
		}
	}
	got, err := s.OtherAnswers(ctx, 1, SourceModule, "a")
	if err != nil || len(got) != 1 || got[0].Question != "About b?" || got[0].About() != "module Module B" {
		t.Fatalf("for module a: %+v %v", got, err)
	}
	if all, _ := s.OtherAnswers(ctx, 1, "", ""); len(all) != 2 {
		t.Errorf("for the planner: %d", len(all))
	}
	// An answer an older version made a decision of points to the decision.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO decisions (id, project_id, position, title, status, body_md, created_by, updated_by)
		VALUES (900, 1, 9, 'B it is', 'accepted', 'Yes.', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE questions SET decision_id = 900 WHERE id = ?`, got[0].ID); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.OtherAnswers(ctx, 1, SourceModule, "a"); !strings.Contains(got[0].AnswerText(), "B it is") {
		t.Errorf("decided: %q", got[0].AnswerText())
	}
}
