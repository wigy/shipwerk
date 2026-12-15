package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/planner"
	"github.com/wigy/shipwerk/internal/specwriter"
	"github.com/wigy/shipwerk/internal/store"
)

func TestSpecQuestions(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SeedExample(context.Background()); err != nil { // the example project
		t.Fatal(err)
	}
	defer st.Close()
	actor, _ := st.ActorByName(ctx, "wigy")

	srv, err := New(st, actor, Options{SpecRunner: specAgent(`{"questions":[{"question":"Which format?"}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// A plan with one module and one planning question.
	plannerAgent, _ := st.Agent(ctx, planner.AgentKey)
	run, _ := st.StartRun(ctx, 1, plannerAgent, 0, actor.ID, "p")
	if err := st.ApplyPlan(ctx, 1, run, plannerAgent.ActorID, store.Plan{
		Modules:   []store.Module{{Key: "store", Title: "Store"}},
		Questions: []store.Question{{Question: "Who plans?"}},
	}, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	mods, _ := st.Modules(ctx, 1)

	implement := func() store.Run {
		t.Helper()
		res, err := http.Post(ts.URL+"/projects/1/modules/"+strconv.FormatInt(mods[0].ID, 10)+"/implement", "", nil)
		if err != nil || res.StatusCode != 200 {
			t.Fatalf("implement: %v %v", res, err)
		}
		res.Body.Close()
		for range 500 {
			active, err := st.ActiveRuns(ctx, 1)
			if err != nil {
				t.Fatal(err)
			}
			if len(active) == 0 {
				runs, _ := st.Runs(ctx, 1, 1)
				if runs[0].AgentKey != specwriter.AgentKey || runs[0].Status != "done" {
					t.Fatalf("run: %+v", runs[0])
				}
				return runs[0]
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("run did not finish")
		return store.Run{}
	}
	if first := implement(); !strings.Contains(first.Request, "Q: Who plans?") {
		t.Errorf("planning question not in context:\n%s", first.Request)
	}

	page := get(t, ts.URL+"/projects/1/specs/modules/store")
	for _, want := range []string{"Which format?", "asked by spec-writer", "1 open"} {
		if !strings.Contains(page, want) {
			t.Errorf("module page missing %q", want)
		}
	}
	if strings.Contains(page, "can't run") {
		t.Error("module page says the spec writer can't run")
	}
	if strings.Contains(page, "Who plans?") {
		t.Error("planning question on the module specs page")
	}
	overview := get(t, ts.URL+"/projects/1/specs")
	if !strings.Contains(overview, `href="/projects/1/specs/modules/store"`) || !strings.Contains(overview, "1 open") {
		t.Errorf("overview lacks the open question count:\n%s", overview)
	}
	planning := get(t, ts.URL+"/projects/1/planning/questions")
	if !strings.Contains(planning, "Who plans?") || strings.Contains(planning, "Which format?") {
		t.Error("planning questions page must show only planning questions")
	}

	qs, _ := st.Questions(ctx, 1, store.TopicSpecs)
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/projects/1/questions/"+strconv.FormatInt(qs[0].ID, 10),
		strings.NewReader("Markdown"))
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusNoContent {
		t.Fatalf("answer: %v %v", res, err)
	}
	if page := get(t, ts.URL+"/projects/1/specs/modules/store"); !strings.Contains(page, "answered by wigy") {
		t.Error("answer not attributed to the human")
	}
	if second := implement(); !strings.Contains(second.Request, "Q: Which format?\nA (wigy): Markdown") {
		t.Errorf("answer not in context:\n%s", second.Request)
	}
	if qs, _ = st.Questions(ctx, 1, store.TopicSpecs); len(qs) != 1 {
		t.Fatalf("duplicate stored: %+v", qs)
	}

	res, err = http.Get(ts.URL + "/projects/1/specs/modules/nope")
	if err != nil || res.StatusCode != http.StatusNotFound {
		t.Errorf("unknown module: %v %v", res, err)
	}
}

// specAgent is a spec writer that always replies with reply.
type specAgent string

func (a specAgent) RunAgent(ctx context.Context, agent store.Agent, dir, system, tools, prompt string, logf func(string, ...any)) (orchestrator.AgentResult, error) {
	var res orchestrator.AgentResult
	res.Result = string(a)
	return res, nil
}
