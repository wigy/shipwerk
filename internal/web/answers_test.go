package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/planner"
	"github.com/wigy/shipwerk/internal/store"
)

// Answers show on the decisions page, and one can be made a decision once.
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
	post := func(id int64) *http.Response {
		t.Helper()
		res, err := http.Post(fmt.Sprintf("%s/projects/1/questions/%d/decision", ts.URL, id), "", nil)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res
	}
	if res := post(q.ID); res.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("unanswered: %d", res.StatusCode)
	}
	if err := st.AnswerQuestion(ctx, 1, q.ID, "72h <b>max</b>", actor.ID); err != nil {
		t.Fatal(err)
	}
	decisions := ts.URL + "/projects/1/decisions"
	page := get(t, decisions)
	for _, want := range []string{"Answers to agents", "Which TTL?", "72h &lt;b&gt;max", fmt.Sprintf(`/projects/1/planning/questions#q-%d"`, q.ID), "Make it a decision"} {
		if !strings.Contains(page, want) {
			t.Errorf("decisions page lacks %q", want)
		}
	}
	if strings.Contains(page, "Unanswered?") || strings.Contains(get(t, ts.URL+"/projects/1/milestones"), "Which TTL?") {
		t.Error("question shown where it doesn't belong")
	}
	if !strings.Contains(get(t, ts.URL+"/projects/1/planning/questions"), "Make it a decision") {
		t.Error("no button on the questions page")
	}

	before, _ := st.Items(ctx, store.Decisions, 1)
	res := post(q.ID)
	post(q.ID) // twice makes one
	items, _ := st.Items(ctx, store.Decisions, 1)
	if len(items) != len(before)+1 {
		t.Fatalf("%d decisions, had %d", len(items), len(before))
	}
	d := items[len(items)-1]
	if d.Title != "Which TTL?" || d.Status != "accepted" || !strings.HasPrefix(d.BodyMD, "72h <b>max</b>\n") || !strings.Contains(d.BodyMD, "Cleanup.") {
		t.Errorf("%+v", d)
	}
	if res.Request.URL.Path != fmt.Sprintf("/projects/1/decisions/%d", d.ID) {
		t.Errorf("went to %s", res.Request.URL.Path)
	}
	if page := get(t, decisions); strings.Contains(page, "Make it a decision") || !strings.Contains(page, "Now the decision") {
		t.Error("the answer isn't shown as a decision")
	}
	// Without the decision the answer counts again.
	if err := st.DeleteItem(ctx, store.Decisions, 1, d.ID); err != nil {
		t.Fatal(err)
	}
	if qs, _ = st.Questions(ctx, 1, store.TopicPlanning); qs[0].DecisionID != 0 || qs[0].AnswerText() != "72h <b>max</b>" {
		t.Errorf("%+v", qs[0])
	}
}
