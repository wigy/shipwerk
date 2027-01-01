package workflow

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

type fakeDeployer struct {
	st     *store.Store
	starts []string // env per Start
	gone   string   // answer of Gone
}

func (f *fakeDeployer) Gone(ctx context.Context, dep store.Deployment) string { return f.gone }

func (f *fakeDeployer) Start(ctx context.Context, projectID int64, env string, workRunID, actorID int64) (int64, error) {
	f.starts = append(f.starts, env)
	return f.st.StartDeployment(ctx, store.Deployment{ProjectID: projectID, Env: env, WorkRunID: workRunID,
		Repository: "app", Commit: strings.Repeat("ab", 20), Host: "h", URL: "http://qa.example.com"}, actorID)
}

type fakeTester struct {
	st    *store.Store
	specs []store.Spec
	runs  []int64
}

func (f *fakeTester) Test(ctx context.Context, w store.WorkItem, dep store.Deployment, specs []store.Spec, actorID int64) (int64, error) {
	agent, err := f.st.Agent(ctx, "tester")
	if err != nil {
		return 0, err
	}
	id, err := f.st.StartRun(ctx, w.ProjectID, agent, 0, actorID, "test")
	f.specs, f.runs = specs, append(f.runs, id)
	return id, err
}

func (f *fakeTester) Stop(ctx context.Context, runID, actorID int64) error { return nil }

type qaEnv struct {
	env
	d      *fakeDeployer
	tester *fakeTester
	repoID int64
}

// qaSetup is a workflow whose only handler is QA, with testing mode.
func qaSetup(t *testing.T, mode string) qaEnv {
	ctx := context.Background()
	e := setup(t)
	if err := e.st.SetCheckpoint(ctx, "manual_testing", mode, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	q := qaEnv{env: e, d: &fakeDeployer{st: e.st}, tester: &fakeTester{st: e.st}}
	e.svc.Register(StageQA, QAStage{Store: e.st, Deploy: q.d, Tester: q.tester})
	var err error
	if q.repoID, err = e.st.AddRepository(ctx, store.Repository{ProjectID: 1, Name: "app", URL: "https://github.com/o/app", DefaultBranch: "main"}, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	return q
}

func (q qaEnv) target(t *testing.T, env string) {
	t.Helper()
	if err := q.st.SetDeployTarget(context.Background(), store.DeployTarget{ProjectID: 1, Env: env, RepositoryID: q.repoID,
		Host: "h", Dir: "/srv/app", Container: "app", URL: "http://qa.example.com"}, q.wigy.ID); err != nil {
		t.Fatal(err)
	}
}

// toQA takes a new bug with specs through the manual specs and coding
// stages to running in QA.
func (q qaEnv) toQA(t *testing.T, specs ...store.Spec) int64 {
	t.Helper()
	ctx := context.Background()
	id := q.create(t, store.WorkBug, true)
	w := q.item(t, id)
	for _, sp := range specs {
		if _, err := q.st.AddFollowUpSpec(ctx, w, sp, q.wigy.ID); err != nil {
			t.Fatal(err)
		}
	}
	q.tick(1)
	q.apply(t, id, EvSucceed, "") // specs
	q.tick(1)
	q.apply(t, id, EvSucceed, "") // coding
	q.tick(2)
	return id
}

func (q qaEnv) allowed(t *testing.T, id int64) []string {
	t.Helper()
	a, err := q.svc.Allowed(context.Background(), q.item(t, id))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestQASkipped(t *testing.T) {
	q := qaSetup(t, "none")
	id := q.toQA(t)
	q.tick(2)
	w := q.item(t, id)
	is(t, w, StageQA, store.WorkApproval) // a bug waits for approval after QA
	if len(q.d.starts) != 0 {
		t.Error("deployed with testing off")
	}
}

// Skipping QA also drops the approval after it, even one the project chose,
// and turning it off again brings the choice back.
func TestQASkippedCompletely(t *testing.T) {
	ctx := context.Background()
	q := qaSetup(t, "human")
	choose := func() error {
		return q.svc.SetApprovals(ctx, 1, store.WorkBug, map[string]bool{StageCoding: false, StageQA: true}, q.wigy.ID)
	}
	if err := q.svc.SetApprovals(ctx, 1, store.WorkBug, map[string]bool{StageQA: false}, q.wigy.ID); err != nil {
		t.Fatal(err)
	}
	if err := choose(); err != nil {
		t.Fatal(err)
	}
	if err := q.st.SetProjectCheckpoint(ctx, 1, "manual_testing", "skip", q.wigy.ID); err != nil {
		t.Fatal(err)
	}
	id := q.toQA(t)
	q.tick(2)
	if w := q.item(t, id); w.Stage != StageRelease {
		t.Fatalf("item at %s/%s (%s), want release", w.Stage, w.State, w.Message)
	}
	if len(q.d.starts) != 0 {
		t.Error("deployed with QA skipped")
	}
	if got := approvals(t, q.env, 1, store.WorkBug)[StageQA]; got != "off/checkpoint" {
		t.Errorf("skipped: %s", got)
	}
	if err := choose(); err == nil || !strings.Contains(err.Error(), "skips QA") {
		t.Errorf("approval after skipped QA: %v", err)
	}
	if err := q.st.ClearProjectCheckpoint(ctx, 1, "manual_testing"); err != nil {
		t.Fatal(err)
	}
	if got := approvals(t, q.env, 1, store.WorkBug)[StageQA]; got != "on/project" {
		t.Errorf("after turning QA back on: %s", got)
	}
}

func TestQANoServer(t *testing.T) {
	q := qaSetup(t, "human")
	id := q.toQA(t, store.Spec{Title: "Login", BodyMD: "b", TestMD: "1. Log in"})
	w := q.item(t, id)
	is(t, w, StageQA, store.WorkFailed)
	if !strings.Contains(w.Message, "No server to test on") {
		t.Errorf("%q", w.Message)
	}
}

func TestQAHuman(t *testing.T) {
	ctx := context.Background()
	q := qaSetup(t, "human")
	q.target(t, store.EnvQA)
	id := q.toQA(t, store.Spec{Title: "Fix", BodyMD: "b", TestMD: "1. Open /x"})
	if !slices.Equal(q.d.starts, []string{store.EnvQA}) {
		t.Fatalf("deployments %v", q.d.starts)
	}
	q.tick(1)
	if w := q.item(t, id); !strings.Contains(w.Message, "Deploying abababababab to QA") {
		t.Fatalf("%q", w.Message)
	}
	if slices.Contains(q.allowed(t, id), EvSucceed) {
		t.Error("a person can report while deploying")
	}
	deps, _ := q.st.Deployments(ctx, 1, 1)
	q.st.FinishDeployment(ctx, deps[0].ID, "")
	q.tick(1)
	w := q.item(t, id)
	is(t, w, StageQA, store.WorkRunning)
	if !strings.Contains(w.Message, "Follow each spec's manual testing section") || !strings.Contains(w.Message, "http://qa.example.com") {
		t.Fatalf("%q", w.Message)
	}
	if a := q.allowed(t, id); !slices.Contains(a, EvSucceed) || !slices.Contains(a, EvReturn) {
		t.Fatalf("allowed %v", a)
	}
	q.apply(t, id, EvSucceed, "")
	is(t, q.item(t, id), StageQA, store.WorkApproval)
	if len(q.tester.runs) != 0 {
		t.Error("the QA agent ran in human mode")
	}
}

func TestQAAgentReturnsFailures(t *testing.T) {
	ctx := context.Background()
	q := qaSetup(t, "agent")
	q.target(t, store.EnvQA)
	id := q.toQA(t, store.Spec{Title: "Login", BodyMD: "b", TestMD: "1. Log in"},
		store.Spec{Title: "Internal", BodyMD: "b"}) // no testing section: not given to the agent
	deps, _ := q.st.Deployments(ctx, 1, 1)
	q.st.FinishDeployment(ctx, deps[0].ID, "")
	q.tick(1)
	if len(q.tester.runs) != 1 || len(q.tester.specs) != 1 || q.tester.specs[0].Title != "Login" {
		t.Fatalf("tester got %d runs, specs %+v", len(q.tester.runs), q.tester.specs)
	}
	if slices.Contains(q.allowed(t, id), EvSucceed) {
		t.Error("a person can report while the agent tests")
	}
	spec := strconv.FormatInt(q.tester.specs[0].ID, 10)
	q.st.CompleteRun(ctx, q.tester.runs[0], "I tried.\n{\"results\":[{\"spec\":"+spec+",\"passed\":false,\"notes\":\"step 1: got 500\"}],\"summary\":\"Login is broken.\"}", 1, 1)
	q.tick(1)
	w := q.item(t, id)
	is(t, w, StageCoding, store.WorkReady)
	hist, _ := q.st.WorkTransitions(ctx, id)
	last := hist[len(hist)-1]
	if last.Event != EvReturn || last.Actor != "tester" || !strings.Contains(last.Comment, "Spec "+spec+" (Login): step 1: got 500") {
		t.Fatalf("return %+v", last)
	}
}

func TestQAAgentPasses(t *testing.T) {
	ctx := context.Background()
	q := qaSetup(t, "agent")
	q.target(t, store.EnvQA)
	id := q.toQA(t, store.Spec{Title: "Login", BodyMD: "b", TestMD: "1. Log in"})
	deps, _ := q.st.Deployments(ctx, 1, 1)
	q.st.FinishDeployment(ctx, deps[0].ID, "")
	q.tick(1)
	spec := strconv.FormatInt(q.tester.specs[0].ID, 10)
	q.st.CompleteRun(ctx, q.tester.runs[0], `{"results":[{"spec":`+spec+`,"passed":true,"notes":"ok"}],"summary":"Fine."}`, 1, 1)
	q.tick(1)
	w := q.item(t, id)
	is(t, w, StageQA, store.WorkApproval)
}

// Specs the agent couldn't test, with none failing, wait for a person.
func TestQAAgentUntestable(t *testing.T) {
	ctx := context.Background()
	q := qaSetup(t, "agent")
	q.target(t, store.EnvQA)
	id := q.toQA(t, store.Spec{Title: "Tool", BodyMD: "b", TestMD: "1. Run npm run tool"})
	deps, _ := q.st.Deployments(ctx, 1, 1)
	q.st.FinishDeployment(ctx, deps[0].ID, "")
	q.tick(1)
	spec := strconv.FormatInt(q.tester.specs[0].ID, 10)
	q.st.CompleteRun(ctx, q.tester.runs[0], `{"results":[{"spec":`+spec+`,"passed":false,"untestable":true,"notes":"needs the repository"}],"summary":"Can't."}`, 1, 1)
	q.tick(1)
	q.tick(1) // polled again, it still waits
	w := q.item(t, id)
	is(t, w, StageQA, store.WorkRunning)
	if !strings.Contains(w.Message, "Spec "+spec+" (Tool): needs the repository") || !slices.Contains(q.allowed(t, id), EvSucceed) {
		t.Fatalf("message %q, allowed %v", w.Message, q.allowed(t, id))
	}
	// The server is free for others meanwhile; once replaced, the item
	// still waits for the person's report.
	if h, err := q.st.QAItemHolder(ctx, 1, store.EnvQA); err != nil || h != 0 {
		t.Fatalf("holder %d %v", h, err)
	}
	if err := q.st.EndDeployment(ctx, deps[0].ID, "replaced"); err != nil {
		t.Fatal(err)
	}
	q.tick(1)
	w = q.item(t, id)
	is(t, w, StageQA, store.WorkRunning)
	if !strings.Contains(w.Message, "runs no more (replaced)") || !slices.Contains(q.allowed(t, id), EvSucceed) {
		t.Fatalf("message %q, allowed %v", w.Message, q.allowed(t, id))
	}
}

func TestQAProductionWaitsForDeploy(t *testing.T) {
	ctx := context.Background()
	q := qaSetup(t, "human")
	q.target(t, store.EnvProduction)
	id := q.toQA(t, store.Spec{Title: "Login", BodyMD: "b", TestMD: "1. Log in"})
	w := q.item(t, id)
	if len(q.d.starts) != 0 || !strings.Contains(w.Message, "Waiting for a person to deploy to Production") {
		t.Fatalf("starts %v, %q", q.d.starts, w.Message)
	}
	if !slices.Contains(q.allowed(t, id), EvSucceed) {
		t.Error("a person can't report without deploying")
	}
	run, _, _ := q.st.ActiveWorkRun(ctx, id)
	if _, err := q.d.Start(ctx, 1, store.EnvProduction, run.ID, q.wigy.ID); err != nil { // the Deploy button
		t.Fatal(err)
	}
	q.tick(1)
	if w := q.item(t, id); !strings.Contains(w.Message, "Deploying abababababab to Production") {
		t.Fatalf("%q", w.Message)
	}
	deps, _ := q.st.Deployments(ctx, 1, 1)
	q.st.FinishDeployment(ctx, deps[0].ID, "connection refused")
	q.tick(1)
	if w := q.item(t, id); w.State != store.WorkFailed || !strings.Contains(w.Message, "connection refused") {
		t.Fatalf("%s %q", w.State, w.Message)
	}
}

// An item whose specs have nothing to test by hand passes QA without
// deploying: their automated tests check them.
func TestQANothingToTestByHand(t *testing.T) {
	q := qaSetup(t, "human")
	q.target(t, store.EnvQA)
	id := q.toQA(t, store.Spec{Title: "Rules", BodyMD: "b"})
	q.tick(1)
	w := q.item(t, id)
	if w.Stage == StageQA && w.State == store.WorkRunning || len(q.d.starts) != 0 {
		t.Fatalf("item at %s/%s (%s), deployments %v", w.Stage, w.State, w.Message, q.d.starts)
	}
	if !strings.Contains(w.Message, "No spec has anything to test by hand") {
		t.Errorf("%q", w.Message)
	}
}
