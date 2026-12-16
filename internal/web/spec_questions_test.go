package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/specwriter"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/workflow"
)

// A spec's noted questions get answer boxes, and an answer can become a work
// item once the spec is built.
func TestSpecOpenQuestions(t *testing.T) {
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
	srv, err := New(st, actor, Options{Work: workflow.New(st)})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	agent, _ := st.Agent(ctx, specwriter.AgentKey)
	run, _ := st.StartRun(ctx, 1, agent, 0, actor.ID, "p")
	if err := st.ApplySpecs(ctx, 1, run, agent.ActorID, store.Module{Key: "a", Title: "A"},
		[]store.Spec{{Title: "Cleanup", BodyMD: "Do it.\n\n## Open questions\n\n- Keep `7` days?\n"}},
		[]store.Question{{Question: "Which limit?", Suggestion: "Two at a time."}}, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	if page := get(t, ts.URL+"/projects/1/specs/modules/a"); !strings.Contains(page, "Two at a time.") || !strings.Contains(page, "Use this") {
		t.Error("no suggested answer on the module page")
	}
	url, key := ts.URL+"/projects/1/specs/1", store.QuestionKey("Keep `7` days?")
	page := get(t, url)
	for _, want := range []string{"Keep <code>7</code> days?", "/projects/1/specs/1/questions/" + key, "1 open question for you", "accepts its assumptions"} {
		if !strings.Contains(page, want) {
			t.Errorf("spec page lacks %q", want)
		}
	}
	if strings.Count(page, "Open questions</h2>") != 1 || strings.Contains(page, "Make a work item") {
		t.Error("the plan repeats the questions, or a spec not built yet offers a work item")
	}
	put := func(key, answer string) int {
		req, _ := http.NewRequest(http.MethodPut, url+"/questions/"+key, strings.NewReader(answer))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if a, b := put(key, "30 <b>days"), put("nope", "x"); a != http.StatusNoContent || b != http.StatusNotFound {
		t.Errorf("answers: %d %d", a, b)
	}
	if page := get(t, ts.URL+"/projects/1/decisions"); !strings.Contains(page, "about spec Cleanup") || !strings.Contains(page, "/projects/1/specs/1#q-"+key) {
		t.Error("answer not on the decisions page")
	}
	for _, action := range []string{store.SpecApprove, store.SpecImplemented} {
		sp, _ := st.Spec(ctx, 1, 1)
		if err := st.DecideSpec(ctx, 1, 1, action, "", sp.Version, actor.ID); err != nil {
			t.Fatal(err)
		}
	}
	if page := get(t, url); !strings.Contains(page, "Make a work item to change this") || !strings.Contains(page, "30 &lt;b&gt;days") {
		t.Error("built spec offers no work item")
	}
	form := get(t, ts.URL+"/projects/1/work/new?spec=1&question="+key)
	for _, want := range []string{"Change: Cleanup", "Keep `7` days?", "30 &lt;b&gt;days"} {
		if !strings.Contains(form, want) {
			t.Errorf("work item form lacks %q", want)
		}
	}
}
