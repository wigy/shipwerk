package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

// The coding and review agents get people's answers about the plan and the
// job's module, not other modules'; an answer made a decision comes as the
// decision.
func TestAnswersReachAgents(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	sp := e.approvedSpec(t, "store", "One")
	e.approvedSpec(t, "other", "Two")

	planner, _ := e.st.Agent(ctx, "vision_to_plan")
	mods, _ := e.st.Modules(ctx, 1)
	run, err := e.st.StartRun(ctx, 1, planner, 0, e.wigy.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.ApplyPlan(ctx, 1, run, planner.ActorID, store.Plan{Modules: mods, Questions: []store.Question{
		{Question: "Which maximum TTL?"}, {Question: "Which database?", Reason: "Schema."}, {Question: "Still open?"}}}, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	writer, _ := e.st.Agent(ctx, "module_to_specs")
	for _, m := range mods {
		if m.Key != "store" && m.Key != "other" {
			continue
		}
		run, err := e.st.StartRun(ctx, 1, writer, m.ID, e.wigy.ID, "p")
		if err != nil {
			t.Fatal(err)
		}
		if err := e.st.ApplySpecs(ctx, 1, run, writer.ActorID, m, nil, []store.Question{{Question: "Format of " + m.Key + "?"}}, "", 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	answers := map[string]string{"Which maximum TTL?": "72h is good.", "Which database?": "PostgreSQL.",
		"Format of store?": "Markdown.", "Format of other?": "YAML."}
	for _, topic := range []string{store.TopicPlanning, store.TopicSpecs} {
		qs, _ := e.st.Questions(ctx, 1, topic)
		for _, q := range qs {
			if a := answers[q.Question]; a != "" {
				if err := e.st.AnswerQuestion(ctx, 1, q.ID, a, e.wigy.ID); err != nil {
					t.Fatal(err)
				}
			}
			if q.Question == "Which database?" {
				if _, err := e.st.DecideAnswer(ctx, 1, q.ID, e.wigy.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	e.settle(t, e.createJob(t, sp), time.Minute)
	for _, role := range []string{"coder", "reviewer"} {
		p := e.prompt(role)
		for _, want := range []string{"Q: Which maximum TTL?\nA: 72h is good.", "Q: Format of store?\nA: Markdown.", "## Which database?\n\nPostgreSQL."} {
			if !strings.Contains(p, want) {
				t.Errorf("%s prompt lacks %q:\n%s", role, want, p)
			}
		}
		for _, not := range []string{"YAML", "Still open?", "Q: Which database?"} {
			if strings.Contains(p, not) {
				t.Errorf("%s prompt has %q", role, not)
			}
		}
	}
}
