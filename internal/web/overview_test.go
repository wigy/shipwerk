package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

)

func TestOverviewPage(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Options{})
	page := get(t, e.ts.URL+"/overview")
	for _, want := range []string{"Shipwerk", "Vision to plan", "No runs yet", `data-live-url="/overview/live"`} {
		if !strings.Contains(page, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
	// A failed run with markup in its error is escaped.
	agent, _ := e.st.Agent(ctx, "vision_to_plan")
	run, _ := e.st.StartRun(ctx, 1, agent, 0, e.actor.ID, "p")
	e.st.FailRun(ctx, run, "", "<b>boom</b>", 0, 0)
	live := get(t, e.ts.URL+"/overview/live")
	if strings.Contains(live, "<b>boom") || !strings.Contains(live, "&lt;b&gt;boom") {
		t.Error("run error not escaped")
	}
	if strings.Contains(live, "<html") || !strings.Contains(live, "pill-run-failed") {
		t.Error("live fragment is not just the fragment")
	}
	// Loading the overview changes nothing.
	before, _ := e.st.Runs(ctx, 1, 10)
	get(t, e.ts.URL+"/overview")
	after, _ := e.st.Runs(ctx, 1, 10)
	if len(before) != len(after) {
		t.Error("loading the overview started a run")
	}
}

func TestOverviewControls(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Options{})
	agent, _ := e.st.Agent(ctx, "vision_to_plan")

	// Unknown agent or run, wrong method.
	if res, _ := e.post(t, "/agents/nope/stop", nil); res.StatusCode != 404 {
		t.Errorf("unknown agent: %s", res.Status)
	}
	if res, _ := e.post(t, "/runs/999/stop", nil); res.StatusCode != 404 {
		t.Errorf("unknown run: %s", res.Status)
	}
	if res, _ := http.Get(e.ts.URL + "/agents/vision_to_plan/stop"); res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET stop: %s", res.Status)
	}
	// Cross-origin POSTs are refused.
	req, _ := http.NewRequest("POST", e.ts.URL+"/agents/vision_to_plan/stop", nil)
	req.Header.Set("Origin", "https://evil.example")
	if res, _ := http.DefaultClient.Do(req); res.StatusCode != 403 {
		t.Errorf("cross-origin: %s", res.Status)
	}
	if g, _ := e.st.Agent(ctx, agent.Key); g.Stopped {
		t.Fatal("refused request stopped the agent")
	}

	// With a running run, stopping asks first.
	run, err := e.srv.opts.Runs.Begin(ctx, 1, agent, 0, e.actor.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	defer run.End()
	res, body := e.post(t, "/agents/vision_to_plan/stop", nil)
	if res.StatusCode != 200 || !strings.Contains(body, "its running run is") || !strings.Contains(body, `name="confirm" value="1"`) {
		t.Fatalf("no confirmation: %s", res.Status)
	}
	if g, _ := e.st.Agent(ctx, agent.Key); g.Stopped {
		t.Fatal("stopped without confirmation")
	}
	res, _ = e.post(t, "/agents/vision_to_plan/stop", url.Values{"confirm": {"1"}})
	if res.StatusCode != 303 {
		t.Fatalf("stop: %s", res.Status)
	}
	if run.Context.Err() == nil {
		t.Error("run not cancelled")
	}
	page := get(t, e.ts.URL+res.Header.Get("Location"))
	if !strings.Contains(page, "Stopped Vision to plan.") || !strings.Contains(page, "Stopped by wigy") || !strings.Contains(page, `action="/agents/vision_to_plan/start"`) {
		t.Error("overview doesn't show the stop")
	}
	// Doing it again is harmless and says so.
	res, _ = e.post(t, "/agents/vision_to_plan/stop", nil)
	if page := get(t, e.ts.URL+res.Header.Get("Location")); !strings.Contains(page, "was already stopped") {
		t.Error("no-op stop message")
	}
	res, _ = e.post(t, "/agents/vision_to_plan/start", nil)
	if g, _ := e.st.Agent(ctx, agent.Key); g.Stopped || res.StatusCode != 303 {
		t.Fatal("start failed")
	}
}

// Trigger a planner run against a model that never answers, stop it from the
// overview, and check what is stored and shown.
func TestStopPlannerRunFromOverview(t *testing.T) {
	ctx := context.Background()
	asked := make(chan struct{}, 1)
	release := make(chan struct{})
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer model.Close()
	defer close(release)
	e := newEnv(t, Options{LocalLLM: http.NotFoundHandler(), LocalLLMBaseURL: model.URL})
	vision, _ := e.st.ContextByName(ctx, "vision")
	e.st.SaveDocument(ctx, 1, vision.ID, e.actor.ID, "# Vision")

	if res, _ := e.post(t, "/projects/1/planning/runs", nil); res.StatusCode != 303 {
		t.Fatalf("start planning: %s", res.Status)
	}
	<-asked
	runs, _ := e.st.ActiveRuns(ctx, 1)
	if len(runs) != 1 {
		t.Fatalf("%d active runs", len(runs))
	}
	id := strconv.FormatInt(runs[0].ID, 10)
	if live := get(t, e.ts.URL+"/overview/live"); !strings.Contains(live, `action="/runs/`+id+`/stop"`) {
		t.Fatal("running run has no stop button")
	}
	if res, _ := e.post(t, "/runs/"+id+"/stop", nil); res.StatusCode != 303 {
		t.Fatalf("stop run: %s", res.Status)
	}
	for range 200 {
		if e.srv.opts.Runs.Active() == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	r, _ := e.st.Run(ctx, runs[0].ID)
	if r.Outcome() != "stopped" || r.StoppedBy != "wigy" {
		t.Fatalf("run: %+v", r)
	}
	if g, _ := e.st.Agent(ctx, "vision_to_plan"); g.Stopped {
		t.Error("stopping a run stopped the agent")
	}
	if live := get(t, e.ts.URL+"/overview/live"); !strings.Contains(live, "pill-run-stopped") {
		t.Error("overview doesn't show the stopped run")
	}
	if page := get(t, e.ts.URL+"/projects/1/planning"); !strings.Contains(page, "The last run was stopped by wigy") {
		t.Error("planning page doesn't explain the stop")
	}
	// A stopped agent refuses with a clear message.
	agent, _ := e.st.Agent(ctx, "vision_to_plan")
	e.srv.opts.Runs.StopAgent(ctx, agent, e.actor.ID)
	if _, body := e.post(t, "/projects/1/planning/runs", nil); !strings.Contains(body, "Vision to plan is stopped") {
		t.Error("no stopped message on planning")
	}
}
