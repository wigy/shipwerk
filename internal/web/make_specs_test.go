package web

import (
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

func TestMakeSpecsButton(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t, Options{})
	e.plan(t, "m")
	want := func(when, label string) {
		t.Helper()
		for _, page := range []string{"/projects/1/planning", "/projects/1/specs/modules/m"} {
			if p := get(t, e.ts.URL+page); !strings.Contains(p, ">"+label+"</button>") {
				t.Errorf("%s: %s lacks %q", when, page, label)
			}
		}
	}
	want("no specs", "Make Specs")
	sp := e.specs(t, "m", "One")[0]
	want("a spec", "Make More Specs")

	// The spec writer asks two questions; one of its own answers doesn't count.
	agent, _ := e.st.Agent(ctx, "module_to_specs")
	mods, _ := e.st.Modules(ctx, 1)
	run := func(qs ...store.Question) {
		t.Helper()
		id, err := e.st.StartRun(ctx, 1, agent, mods[0].ID, e.actor.ID, "p")
		if err != nil {
			t.Fatal(err)
		}
		want("running", "Spec writer working…")
		if err := e.st.ApplySpecs(ctx, 1, id, agent.ActorID, mods[0], nil, qs, "", 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	run(store.Question{Question: "Which format?", Suggestion: "JSON"}, store.Question{Question: "How long?"})
	qs, _ := e.st.SourceQuestions(ctx, 1, store.TopicSpecs, store.SourceModule, "m")
	if len(qs) != 2 {
		t.Fatalf("%d questions", len(qs))
	}
	answer := func(i int, by int64) {
		t.Helper()
		if err := e.st.AnswerQuestion(ctx, 1, qs[i].ID, "JSON", by); err != nil {
			t.Fatal(err)
		}
	}
	want("asked", "Make More Specs")
	answer(0, agent.ActorID)
	want("one open", "Make More Specs")
	answer(1, agent.ActorID)
	want("answered automatically", "Make More Specs")
	answer(1, e.actor.ID)
	want("answered", "Continue with Answers")
	run()
	want("the answers were read", "Make More Specs")

	if err := e.st.DecideSpec(ctx, 1, sp.ID, store.SpecReject, "no", 0, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	want("only rejected", "Make Specs")
}
