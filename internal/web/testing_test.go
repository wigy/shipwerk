package web

import (
	"context"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
)

// qaJob is a job of a spec with testing steps, waiting in the qa stage
// with its head deployed to the QA server.
func qaJob(t *testing.T) (*testEnv, store.Job) {
	t.Helper()
	ctx := context.Background()
	e := newEnv(t, Options{})
	o := orchestrator.New(e.st, runctl.New(e.st), t.TempDir())
	o.Shutdown(ctx) // act without running steps
	e.srv.opts.Orchestrator = o
	e.plan(t, "m")
	agent, _ := e.st.Agent(ctx, "module_to_specs")
	mods, _ := e.st.Modules(ctx, 1)
	run, _ := e.st.StartRun(ctx, 1, agent, mods[0].ID, e.actor.ID, "p")
	if err := e.st.ApplySpecs(ctx, 1, run, agent.ActorID, mods[0], []store.Spec{{Title: "Rename things", BodyMD: "Plan <b>here</b>",
		TestMD: "1. Open **Settings**.\n2. Rename it."}}, nil, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	sps, _ := e.st.ModuleSpecs(ctx, 1, "m")
	if err := e.st.DecideSpec(ctx, 1, sps[0].ID, store.SpecApprove, "", 0, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	id, err := e.st.CreateJob(ctx, 1, sps[0].ID, 1, e.actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("ab", 20)
	if err := e.st.SetDeployTarget(ctx, store.DeployTarget{ProjectID: 1, Env: store.EnvQA, Kind: store.TargetLocal, RepositoryID: 1,
		Dir: filepath.Join(t.TempDir(), "qa"), StartCmd: "./app", URL: "http://127.0.0.1:8081"}, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	dep, _ := e.st.StartDeployment(ctx, store.Deployment{ProjectID: 1, Env: store.EnvQA, JobID: id, Repository: "shipwerk",
		Commit: head, Host: "this machine", URL: "http://127.0.0.1:8081"}, e.actor.ID)
	e.st.FinishDeployment(ctx, dep, "")
	e.st.UpdateJob(ctx, id, store.JobFields{"head_commit": head, "qa_deployment": dep, "branch": "shipwerk/job-1-m"})
	e.st.BeginStep(ctx, id)
	if _, err := e.st.EndStep(ctx, id, e.actor.ID, store.StepEnd{Status: store.JobWaiting, Stage: store.StageQA,
		Reason: "Deployed. Test it.", Kind: "wait"}); err != nil {
		t.Fatal(err)
	}
	j, _ := e.st.Job(ctx, 1, id)
	return e, j
}

func TestTestingPages(t *testing.T) {
	ctx := context.Background()
	e, j := qaJob(t)
	jobPath := "/projects/1/testing/" + strconv.FormatInt(j.ID, 10)
	list := get(t, e.ts.URL+"/projects/1/testing")
	for _, want := range []string{`href="` + jobPath + `"`, "Rename things", "ready to test", "by a person", "Not tested yet"} {
		if !strings.Contains(list, want) {
			t.Errorf("list lacks %q", want)
		}
	}
	if !strings.Contains(get(t, e.ts.URL+"/projects/1"), `/projects/1/testing`) {
		t.Error("no Testing link in the sidebar")
	}
	page := get(t, e.ts.URL+jobPath)
	steps, plan := strings.Index(page, "How to test"), strings.Index(page, "Plan ")
	if steps < 0 || plan < 0 || steps > plan || !strings.Contains(page, "<strong>Settings</strong>") {
		t.Fatalf("the testing steps must come first and be rendered (%d, %d)", steps, plan)
	}
	for _, want := range []string{`value="accept_test"`, `value="decline_test"`, "The server runs this change"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// Declining needs a comment.
	res, body := e.post(t, jobPath, url.Values{"action": {"decline_test"}})
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "say what failed") {
		t.Fatalf("decline without comment: %d", res.StatusCode)
	}
	res, _ = e.post(t, jobPath, url.Values{"action": {"decline_test"}, "note": {"Step 2 fails."}})
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/projects/1/testing?done=declined" {
		t.Fatalf("decline: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	got, _ := e.st.Job(ctx, 1, j.ID)
	tests, _ := e.st.JobTests(ctx, j.ID)
	if got.Stage != store.StageImplement || len(tests) != 1 || tests[0].Passed || tests[0].Comment != "Step 2 fails." {
		t.Fatalf("after decline: %s %+v", got.Stage, tests)
	}
	list = get(t, e.ts.URL+"/projects/1/testing?done=declined")
	if !strings.Contains(list, "went back to the coding agent") || !strings.Contains(list, "Step 2 fails.") || strings.Contains(list, "ready to test") {
		t.Error("the list doesn't show the result")
	}
	if res, _ := e.post(t, jobPath, url.Values{"action": {"merge"}}); res.StatusCode != http.StatusBadRequest {
		t.Errorf("other actions: %d", res.StatusCode)
	}
}

func TestTestingAccept(t *testing.T) {
	ctx := context.Background()
	e, j := qaJob(t)
	jobPath := "/projects/1/testing/" + strconv.FormatInt(j.ID, 10)
	res, _ := e.post(t, jobPath, url.Values{"action": {"accept_test"}})
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("accept: %d", res.StatusCode)
	}
	got, _ := e.st.Job(ctx, 1, j.ID)
	if got.Stage != store.StageMerge || !got.Tested() || got.TestStatus != store.TestPassed {
		t.Fatalf("after accept: %s %s", got.Stage, got.TestStatus)
	}
	if page := get(t, e.ts.URL+jobPath); !strings.Contains(page, "isn't waiting for testing now") || strings.Contains(page, `value="accept_test"`) {
		t.Error("an accepted change still offers testing")
	}
}

// The QA agent's screenshots show with its result, only in their project.
func TestTestingScreenshots(t *testing.T) {
	ctx := context.Background()
	e, j := qaJob(t)
	agent, err := e.st.Agent(ctx, "tester")
	if err != nil {
		t.Fatal(err)
	}
	run, err := e.st.StartRun(ctx, 1, agent, 0, e.actor.ID, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.AddScreenshots(ctx, run, []store.Screenshot{{Name: "step-1<b>.png", MediaType: "image/png", Data: []byte("\x89PNG")}}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.AddJobTest(ctx, store.JobTest{JobID: j.ID, Head: j.HeadCommit, Passed: true, Comment: "Fine.", RunID: run}, agent.ActorID); err != nil {
		t.Fatal(err)
	}
	page := get(t, e.ts.URL+"/projects/1/testing/"+strconv.FormatInt(j.ID, 10))
	if !strings.Contains(page, `<img src="/projects/1/screenshots/1"`) || !strings.Contains(page, "step-1&lt;b&gt;.png") {
		t.Error("the page lacks the screenshot")
	}
	for path, want := range map[string]int{"/projects/1/screenshots/1": 200, "/projects/1/screenshots/2": 404, "/projects/1/screenshots/x": 404} {
		res, err := http.Get(e.ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want || want == 200 && res.Header.Get("Content-Type") != "image/png" {
			t.Errorf("%s: %d %s", path, res.StatusCode, res.Header.Get("Content-Type"))
		}
	}
}
