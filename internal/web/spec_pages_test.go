package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/planner"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
)

type testEnv struct {
	st    *store.Store
	actor store.Actor
	srv   *Server
	ts    *httptest.Server
}

func newEnv(t *testing.T, opts Options) *testEnv {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SeedExample(context.Background()); err != nil { // the example project
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	actor, _ := st.ActorByName(ctx, "wigy")
	srv, err := New(st, actor, opts)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &testEnv{st: st, actor: actor, srv: srv, ts: ts}
}

// plan replaces project 1's plan with modules of the given keys.
func (e *testEnv) plan(t *testing.T, keys ...string) {
	t.Helper()
	ctx := context.Background()
	agent, _ := e.st.Agent(ctx, planner.AgentKey)
	run, err := e.st.StartRun(ctx, 1, agent, 0, e.actor.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	var mods []store.Module
	for _, k := range keys {
		mods = append(mods, store.Module{Key: k, Title: "Module " + k})
	}
	if err := e.st.ApplyPlan(ctx, 1, run, agent.ActorID, store.Plan{Modules: mods}, "", 0, 0); err != nil {
		t.Fatal(err)
	}
}

// specs stores specs for a module of the plan and returns them.
func (e *testEnv) specs(t *testing.T, key string, titles ...string) []store.Spec {
	t.Helper()
	ctx := context.Background()
	agent, _ := e.st.Agent(ctx, "module_to_specs")
	var m store.Module
	mods, _ := e.st.Modules(ctx, 1)
	for _, x := range mods {
		if x.Key == key {
			m = x
		}
	}
	run, err := e.st.StartRun(ctx, 1, agent, m.ID, e.actor.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	var sps []store.Spec
	for _, title := range titles {
		sps = append(sps, store.Spec{Title: title, BodyMD: "Plan of " + title})
	}
	if err := e.st.ApplySpecs(ctx, 1, run, agent.ActorID, m, sps, nil, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	out, _ := e.st.ModuleSpecs(ctx, 1, key)
	return out
}

// post sends a form without following the redirect.
func (e *testEnv) post(t *testing.T, path string, form url.Values) (*http.Response, string) {
	t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.PostForm(e.ts.URL+path, form)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := res.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return res, b.String()
}

func TestSpecsOverview(t *testing.T) {
	e := newEnv(t, Options{})
	if page := get(t, e.ts.URL+"/projects/1/specs"); !strings.Contains(page, "The plan has no modules yet") {
		t.Error("no empty state")
	}
	e.plan(t, "store", "web", "gone")
	e.specs(t, "store", "S1", "S2")
	e.specs(t, "gone", "G1")
	e.plan(t, "store", "web") // re-planning removes "gone"

	page := get(t, e.ts.URL+"/projects/1/specs")
	waiting, rest, _ := strings.Cut(page, "By module")
	byModule, removed, _ := strings.Cut(rest, "Removed from the plan")
	for _, want := range []string{"S1", "S2", "G1"} {
		if !strings.Contains(waiting, want) {
			t.Errorf("waiting list lacks %s", want)
		}
	}
	if !strings.Contains(byModule, "Module store") || !strings.Contains(byModule, "Module web") ||
		!strings.Contains(byModule, `pill-waiting_approval">2<`) || !strings.Contains(byModule, "no specs yet") {
		t.Errorf("by module:\n%s", byModule)
	}
	if !strings.Contains(removed, "Module gone") {
		t.Errorf("removed module not listed:\n%s", removed)
	}
	// The removed module's page still shows its specs.
	if page := get(t, e.ts.URL+"/projects/1/specs/modules/gone"); !strings.Contains(page, "G1") || !strings.Contains(page, "no longer in the plan") {
		t.Error("removed module page")
	}
	if page := get(t, e.ts.URL+"/projects/1/specs/modules/web"); !strings.Contains(page, "No specs yet") || !strings.Contains(page, "Write specs") {
		t.Error("empty module page")
	}
}

func TestSpecPageSafety(t *testing.T) {
	e := newEnv(t, Options{})
	e.plan(t, "m")
	sp := e.specs(t, "m", "<script>alert(1)</script>")[0]
	path := "/projects/1/specs/" + strconv.FormatInt(sp.ID, 10)
	page := get(t, e.ts.URL+path)
	if strings.Contains(page, "<script>alert") {
		t.Error("title not escaped")
	}
	if res, _ := http.Get(e.ts.URL + "/projects/2/specs/" + strconv.FormatInt(sp.ID, 10)); res.StatusCode != 404 {
		t.Errorf("other project's URL: %s", res.Status)
	}
	// GET on action routes changes nothing.
	for _, p := range []string{path + "/decision", path + "/edit"} {
		if res, _ := http.Get(e.ts.URL + p + "?action=approve&version=1"); res.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("GET %s: %s", p, res.Status)
		}
	}
	if cur, _ := e.st.Spec(context.Background(), 1, sp.ID); cur.Status != store.SpecWaiting {
		t.Error("GET changed the spec")
	}
}

// Both starting jobs on approval and the spec page follow the project's
// start_coding override.
func TestStartCodingFollowsProjectOverride(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		global, override string
		jobs             int
	}{
		{"human", "auto", 1},
		{"auto", "human", 0},
	} {
		e := newEnv(t, Options{})
		o := orchestrator.New(e.st, runctl.New(e.st), t.TempDir())
		o.Shutdown(ctx) // queue jobs without running them
		e.srv.opts.Orchestrator = o
		repos, _ := e.st.Repositories(ctx, 1)
		if err := e.st.SetCheckout(ctx, repos[0].ID, t.TempDir(), ""); err != nil {
			t.Fatal(err)
		}
		if err := e.st.SetCheckpoint(ctx, "start_coding", tc.global, e.actor.ID); err != nil {
			t.Fatal(err)
		}
		if err := e.st.SetProjectCheckpoint(ctx, 1, "start_coding", tc.override, e.actor.ID); err != nil {
			t.Fatal(err)
		}
		e.plan(t, "m")
		sp := e.specs(t, "m", "One")[0]
		path := "/projects/1/specs/" + strconv.FormatInt(sp.ID, 10)
		res, _ := e.post(t, path+"/decision", url.Values{"action": {"approve"}, "version": {strconv.Itoa(sp.Version)}})
		if res.StatusCode != 303 {
			t.Fatalf("approve: %s", res.Status)
		}
		jobs, err := e.st.SpecJobs(ctx, 1, sp.ID)
		if err != nil || len(jobs) != tc.jobs {
			t.Fatalf("override %s: %d jobs, %v", tc.override, len(jobs), err)
		}
		// The note shows next to the start button, once no job is active.
		for _, j := range jobs {
			if _, err := o.Cancel(ctx, 1, j.ID, e.actor.ID); err != nil {
				t.Fatal(err)
			}
		}
		page := get(t, e.ts.URL+path)
		if got := strings.Contains(page, "start coding checkpoint is automatic"); got != (tc.override == "auto") {
			t.Errorf("override %s: automatic note shown: %v", tc.override, got)
		}
	}
}

func TestSpecReviewHandlers(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Options{})
	e.plan(t, "m")
	sp := e.specs(t, "m", "One")[0]
	path := "/projects/1/specs/" + strconv.FormatInt(sp.ID, 10)
	v := func() string {
		cur, _ := e.st.Spec(ctx, 1, sp.ID)
		return strconv.Itoa(cur.Version)
	}

	// Rejecting needs a note; the page is shown again with the error.
	res, body := e.post(t, path+"/decision", url.Values{"action": {"reject"}, "note": {" "}, "version": {v()}})
	if res.StatusCode != 422 || !strings.Contains(body, "say why") {
		t.Fatalf("reject without note: %s", res.Status)
	}
	// A stale version is refused.
	if res, _ := e.post(t, path+"/decision", url.Values{"action": {"approve"}, "version": {"99"}}); res.StatusCode != 409 {
		t.Fatalf("stale approve: %s", res.Status)
	}
	if res, _ := e.post(t, path+"/decision", url.Values{"action": {"approve"}, "version": {v()}}); res.StatusCode != 303 {
		t.Fatalf("approve: %s", res.Status)
	}
	page := get(t, e.ts.URL+path)
	if !strings.Contains(page, "by wigy") || !strings.Contains(page, `value="reopen"`) || strings.Contains(page, `value="approve"`) {
		t.Error("approved spec page shows wrong actions")
	}
	// Editing an approved spec warns, and a change sends it back.
	if page := get(t, e.ts.URL+path+"?edit"); !strings.Contains(page, "Saving a change sends it back for approval") {
		t.Error("no warning on editing an approved spec")
	}
	res, body = e.post(t, path+"/edit", url.Values{"title": {"One"}, "summary": {""}, "body": {"New plan"}, "version": {"1"}})
	if res.StatusCode != 409 || !strings.Contains(body, "New plan") {
		t.Fatalf("stale edit must keep the text: %s", res.Status)
	}
	if res, _ := e.post(t, path+"/edit", url.Values{"title": {"One"}, "body": {"New plan"}, "version": {v()}}); res.StatusCode != 303 {
		t.Fatalf("edit: %s", res.Status)
	}
	if cur, _ := e.st.Spec(ctx, 1, sp.ID); cur.Status != store.SpecWaiting || cur.BodyMD != "New plan" {
		t.Fatalf("after edit: %+v", cur)
	}
}

// A complete module offers no Implement or Write specs, and refuses one
// posted anyway; implemented specs say so.
func TestCompleteModuleAndImplementedSpecs(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Options{})
	e.plan(t, "done")
	sps := e.specs(t, "done", "Finished")
	mods, _ := e.st.Modules(ctx, 1)
	if err := e.st.SetModuleStatus(ctx, 1, mods[0].ID, "complete", e.actor.ID); err != nil {
		t.Fatal(err)
	}
	if body := get(t, e.ts.URL+"/projects/1/planning"); strings.Contains(body, "/modules/"+strconv.FormatInt(mods[0].ID, 10)+"/implement") {
		t.Error("planning offers Implement for a complete module")
	}
	if body := get(t, e.ts.URL+"/projects/1/specs/modules/done"); strings.Contains(body, "Write specs</button>") || !strings.Contains(body, "This module is complete") {
		t.Error("module specs page offers Write specs for a complete module")
	}
	before, _ := e.st.Runs(ctx, 1, 100)
	if res, body := e.post(t, "/projects/1/modules/"+strconv.FormatInt(mods[0].ID, 10)+"/implement", nil); res.StatusCode != http.StatusOK || !strings.Contains(body, "is complete") {
		t.Errorf("implement on a complete module: %s", res.Status)
	}
	if after, _ := e.st.Runs(ctx, 1, 100); len(after) != len(before) {
		t.Error("a spec run started for a complete module")
	}

	id := strconv.FormatInt(sps[0].ID, 10)
	if err := e.st.DecideSpec(ctx, 1, sps[0].ID, store.SpecApprove, "", 0, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	sp, _ := e.st.Spec(ctx, 1, sps[0].ID)
	if res, _ := e.post(t, "/projects/1/specs/"+id+"/decision", url.Values{"action": {"implemented"}, "version": {strconv.Itoa(sp.Version)}}); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("mark implemented: %s", res.Status)
	}
	body := get(t, e.ts.URL+"/projects/1/specs/"+id)
	if !strings.Contains(body, `pill-implemented`) || !strings.Contains(body, "marked by wigy") || strings.Contains(body, "?edit") {
		t.Error("spec page doesn't show the spec as implemented")
	}
}

// The pages say what an approved spec waits for.
func TestSpecsInLine(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Options{})
	o := orchestrator.New(e.st, runctl.New(e.st), t.TempDir())
	o.Shutdown(ctx) // queue jobs without running them
	e.srv.opts.Orchestrator = o
	if err := e.st.SetCheckpoint(ctx, "start_coding", "auto", e.actor.ID); err != nil {
		t.Fatal(err)
	}
	e.plan(t, "m")
	sps := e.specs(t, "m", "One", "Two")
	for _, sp := range sps {
		if res, _ := e.post(t, specURL(1, sp.ID)+"/decision", url.Values{"action": {"approve"}, "version": {strconv.Itoa(sp.Version)}}); res.StatusCode != 303 {
			t.Fatalf("approve: %s", res.Status)
		}
	}
	jobs, _ := e.st.SpecJobs(ctx, 1, sps[0].ID)
	if two, _ := e.st.SpecJobs(ctx, 1, sps[1].ID); len(jobs) != 1 || len(two) != 0 {
		t.Fatalf("jobs: %d %d", len(jobs), len(two))
	}
	pages := []string{specURL(1, sps[1].ID), "/projects/1/specs/modules/m"}
	for _, p := range pages {
		if got := get(t, e.ts.URL+p); strings.Count(got, "In line: starts on its own after job 1") != 1 {
			t.Errorf("%s doesn't say the spec is in line", p)
		}
	}
	if _, err := o.Cancel(ctx, 1, jobs[0].ID, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	for _, p := range pages {
		if got := get(t, e.ts.URL+p); !strings.Contains(got, "On hold: job 1 was cancelled") {
			t.Errorf("%s doesn't say the spec is on hold", p)
		}
	}
}
