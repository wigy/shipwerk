package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestSplitOpenQuestions(t *testing.T) {
	body := "# Plan\n\nDo it.\n\n## 7. Open questions\n\n- First `x`\n  goes on?\n- None.\n1. Second?\n\nA paragraph.\n\n### Detail\n\n## Tests\n\n```\n# Open questions\n- no\n```\n"
	rest, qs := SplitOpenQuestions(body)
	if want := []string{"First `x`\ngoes on?", "Second?", "A paragraph.", "### Detail"}; !slices.Equal(qs, want) {
		t.Errorf("questions: %q", qs)
	}
	if strings.Contains(rest, "First") || !strings.Contains(rest, "Do it.") || !strings.Contains(rest, "## Tests\n\n```\n# Open questions\n- no") {
		t.Errorf("rest: %q", rest)
	}
	const plain = "# Plan\n\nNo open questions here.\n"
	if rest, qs := SplitOpenQuestions(plain); rest != plain || qs != nil {
		t.Errorf("plain: %q %q", rest, qs)
	}
}

// Answers to a spec's noted questions are stored once, reach the other
// agents, survive an edit of the plan and never count as open questions.
func TestAnswerSpecQuestion(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	wigy, _ := s.ActorByName(ctx, "wigy")
	agent, _ := s.Agent(ctx, "module_to_specs")
	if strings.Contains(agent.SystemPrompt, "Open questions") || !strings.Contains(agent.SystemPrompt, `"Assumptions"`) {
		t.Errorf("system prompt: %s", agent.SystemPrompt)
	}
	run, err := s.StartRun(ctx, 1, agent, 0, wigy.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ApplySpecs(ctx, 1, run, agent.ActorID, Module{Key: "a", Title: "A"},
		[]Spec{{Title: "Cleanup", BodyMD: "Do.\n\n## Open questions\n- Keep 7 days?\n- Limits?"}},
		[]Question{{Question: "Real?", Suggestion: "Yes."}}, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	if qs, _ := s.SourceQuestions(ctx, 1, TopicSpecs, SourceModule, "a"); len(qs) != 1 || qs[0].Suggestion != "Yes." {
		t.Errorf("suggestion: %+v", qs)
	}
	specs, _ := s.Specs(ctx, 1)
	sp := specs[0]
	before, _ := s.ProjectCounts(ctx, 1)
	key := QuestionKey("Keep 7 days?")
	for _, a := range []string{"14 days", "30 days"} {
		if err := s.AnswerSpecQuestion(ctx, sp, key, a, wigy.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AnswerSpecQuestion(ctx, sp, "nope", "x", wigy.ID); err != ErrNotFound {
		t.Errorf("unknown question: %v", err)
	}
	got, err := s.OtherAnswers(ctx, 1, SourceModule, "a")
	if err != nil || len(got) != 1 || got[0].Answer != "30 days" || got[0].About() != "spec Cleanup" || got[0].AskedBy != "spec-writer" {
		t.Fatalf("answers: %+v %v", got, err)
	}
	if after, _ := s.ProjectCounts(ctx, 1); after.OpenQuestions != before.OpenQuestions {
		t.Errorf("open questions %d -> %d", before.OpenQuestions, after.OpenQuestions)
	}
	if qs, _ := s.SpecQuestions(ctx, sp); len(qs) != 2 || qs[0].AnsweredBy != "wigy" || qs[1].Answer != "" {
		t.Errorf("spec questions: %+v", qs)
	}
	sp.BodyMD = "Do."
	if qs, _ := s.SpecQuestions(ctx, sp); len(qs) != 1 || qs[0].Answer != "30 days" {
		t.Errorf("after an edit: %+v", qs)
	}
	if err := s.AnswerSpecQuestion(ctx, sp, key, "", wigy.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.OtherAnswers(ctx, 1, SourceModule, "a"); len(got) != 0 {
		t.Errorf("cleared answer kept: %+v", got)
	}
}
