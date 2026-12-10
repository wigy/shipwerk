package store

import (
	"context"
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
