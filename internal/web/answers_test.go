package web

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/planner"
	"github.com/wigy/shipwerk/internal/store"
)

// Answers show on the decisions page, with what they were about.
func TestAnswersOnDecisionsPage(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SeedExample(ctx); err != nil {
		t.Fatal(err)
	}
	actor, _ := st.ActorByName(ctx, "wigy")
	srv, err := New(st, actor, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	agent, _ := st.Agent(ctx, planner.AgentKey)
	run, _ := st.StartRun(ctx, 1, agent, 0, actor.ID, "p")
	if err := st.ApplyPlan(ctx, 1, run, agent.ActorID, store.Plan{Questions: []store.Question{
		{Question: "Which TTL?", Reason: "Cleanup."}, {Question: "Unanswered?"}}}, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	qs, _ := st.Questions(ctx, 1, store.TopicPlanning)
	q := qs[0]
	if err := st.AnswerQuestion(ctx, 1, q.ID, "72h <b>max</b>", actor.ID); err != nil {
		t.Fatal(err)
	}
	decisions := ts.URL + "/projects/1/decisions"
	page := get(t, decisions)
	for _, want := range []string{"Answers to agents", "Which TTL?", "72h &lt;b&gt;max", fmt.Sprintf(`/projects/1/planning/questions#q-%d"`, q.ID), "about the project"} {
		if !strings.Contains(page, want) {
			t.Errorf("decisions page lacks %q", want)
		}
	}
	if strings.Contains(page, "Unanswered?") || strings.Contains(get(t, ts.URL+"/projects/1/milestones"), "Which TTL?") {
		t.Error("question shown where it doesn't belong")
	}
}
