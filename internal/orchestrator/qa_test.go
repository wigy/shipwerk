package orchestrator

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
)

// fakeQA deploys at once and answers QA agent runs from a queue of
// replies ("PASS …", "FAIL …" or "UNTESTABLE …").
type fakeQA struct {
	st      *store.Store
	mu      sync.Mutex
	replies []string
	deploys int
	runner  string      // the QA Runner's address, if it is one
	fail    bool        // deployments fail
	error   string      // why (default: build failed)
	tested  []store.Job // as the QA agent got them
	gone    []string    // answers of Gone, in turn; none left: it runs
}

func (f *fakeQA) DeployJob(ctx context.Context, j store.Job, env string, forPerson int, actorID int64) (int64, error) {
	f.mu.Lock()
	f.deploys++
	f.mu.Unlock()
	id, err := f.st.StartDeployment(ctx, store.Deployment{ProjectID: j.ProjectID, Env: env, JobID: j.ID,
		Repository: "shipwerk", Commit: j.HeadCommit, Host: "this machine", URL: "http://127.0.0.1:8081", RunnerAPI: f.runner, ForPerson: forPerson}, actorID)
	if err != nil {
		return 0, err
	}
	msg := ""
	if f.fail {
		if msg = f.error; msg == "" {
			msg = "build failed"
		}
	}
	return id, f.st.FinishDeployment(ctx, id, msg)
}

func (f *fakeQA) Gone(ctx context.Context, dep store.Deployment) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.gone) == 0 {
		return ""
	}
	why := f.gone[0]
	f.gone = f.gone[1:]
	return why
}

func (f *fakeQA) TestJob(ctx context.Context, j store.Job, dep store.Deployment, actorID int64) (int64, error) {
	agent, err := f.st.Agent(ctx, "tester")
	if err != nil {
		return 0, err
	}
	id, err := f.st.StartRun(ctx, j.ProjectID, agent, 0, actorID, "test "+j.SpecTitle)
	if err != nil {
		return 0, err
	}
	f.mu.Lock()
	f.tested = append(f.tested, j)
	reply := "PASS all good"
	if len(f.replies) > 0 {
		reply, f.replies = f.replies[0], f.replies[1:]
	}
	f.mu.Unlock()
	return id, f.st.CompleteRun(ctx, id, reply, 1, 1)
}

func (f *fakeQA) Report(j store.Job, reply string) (QAVerdict, string, error) {
	switch {
	case strings.HasPrefix(reply, "PASS"):
		return QAPassed, strings.TrimSpace(reply[4:]), nil
	case strings.HasPrefix(reply, "UNTESTABLE"):
		return QAUntestable, strings.TrimSpace(reply[10:]), nil
	}
	return QAFailed, strings.TrimSpace(reply[4:]), nil
}

// qaSetup is a pipeline with a QA server and the given testing mode.
func qaSetup(t *testing.T, mode string) (env, *fakeQA) {
	t.Helper()
	e := setup(t)
	e.setCheckpoint(t, "merge_pr", checkpoint.Auto)
	e.overrideCheckpoint(t, "manual_testing", mode)
	q := &fakeQA{st: e.st}
	e.o.QA = q
	if err := e.st.SetDeployTarget(context.Background(), store.DeployTarget{ProjectID: 1, Env: store.EnvQA, Kind: store.TargetLocal,
		RepositoryID: 1, Dir: filepath.Join(e.dir, "qa"), StartCmd: "./app", URL: "http://127.0.0.1:8081"}, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	return e, q
}

// toQA carries a new job of a tested spec to the qa stage.
func (e env) toQA(t *testing.T, key string) int64 {
	t.Helper()
	sp := e.testedSpec(t, key, "Rename "+key, "1. Open the page.\n2. Rename it.")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	e.settle(t, id, time.Minute)
	e.passCI(t, id)
	j := e.settle(t, id, time.Minute)
	if j.Stage != store.StageQA {
		t.Fatalf("not in QA: %s %s %s\n%s", j.Stage, j.Status, j.Reason, e.events(id))
	}
	return id
}

func hasAction(j store.Job, a string) bool {
	for _, x := range Actions(j, false) {
		if x == a {
			return true
		}
	}
	return false
}

func TestHumanTesting(t *testing.T) {
	ctx := context.Background()
	e, q := qaSetup(t, checkpoint.TestHuman)
	e.overrideCheckpoint(t, "deploy_qa", checkpoint.Human)
	id := e.toQA(t, "store")
	j := e.job(t, id)
	// A person deploys first.
	if j.Status != store.JobWaiting || !strings.Contains(j.Reason, "deploy") || j.SpecTest == "" ||
		!hasAction(j, ActDeployTest) || hasAction(j, ActAcceptTest) {
		t.Fatalf("%s %s %q %v", j.Status, j.Stage, j.Reason, Actions(j, false))
	}
	e.act(t, id, ActDeployTest, "")
	j = e.settle(t, id, time.Minute)
	if j.Status != store.JobWaiting || j.QADeployment == 0 || !strings.Contains(j.Reason, "accept it or decline it") {
		t.Fatalf("after deploy: %s %q", j.Status, j.Reason)
	}
	if err := e.o.Act(ctx, 1, id, e.wigy.ID, ActDeclineTest, ""); err == nil {
		t.Error("declined without a comment")
	}
	e.act(t, id, ActDeclineTest, "Step 2: the new name isn't saved.")
	fb, _ := e.st.JobFeedback(ctx, id, true)
	if len(fb) != 1 || fb[0].Source != "qa" || !strings.Contains(fb[0].Body, "isn't saved") || !strings.Contains(fb[0].Body, "2. Rename it.") {
		t.Fatalf("feedback %+v", fb)
	}
	// Back through implement, review and CI; the new head needs deploying.
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	j = e.settle(t, id, time.Minute)
	e.passCI(t, id)
	j = e.settle(t, id, time.Minute)
	if j.Stage != store.StageQA || j.Status != store.JobWaiting || hasAction(j, ActAcceptTest) {
		t.Fatalf("second round: %s %s %q dep %d", j.Stage, j.Status, j.Reason, j.QADeployment)
	}
	e.act(t, id, ActDeployTest, "")
	e.settle(t, id, time.Minute)
	e.act(t, id, ActAcceptTest, "Works now.")
	j = e.settle(t, id, time.Minute)
	if j.Status != store.JobDone || j.TestStatus != store.TestPassed || !j.Tested() || q.deploys != 2 {
		t.Fatalf("after accept: %s %s %q deploys %d\n%s", j.Status, j.TestStatus, j.Reason, q.deploys, e.events(id))
	}
	tests, _ := e.st.JobTests(ctx, id)
	if len(tests) != 2 || tests[0].Passed || !tests[1].Passed || tests[1].Comment != "Works now." || tests[1].Actor != "wigy" {
		t.Fatalf("tests %+v", tests)
	}
	if n, _ := e.st.TestingJobs(ctx, 1); len(n) != 0 {
		t.Error("a merged job still waits for testing")
	}
}

func TestAgentTesting(t *testing.T) {
	ctx := context.Background()
	e, q := qaSetup(t, checkpoint.TestAgent)
	e.overrideCheckpoint(t, "deploy_qa", checkpoint.Auto)
	q.replies = []string{"FAIL step 2 shows an error", "PASS renamed fine"}
	sp := e.testedSpec(t, "store", "Rename", "1. Rename it.")
	e.agentModes(t, "coder", "commit", "commit")
	e.agentModes(t, "reviewer", "approve", "approve")
	id := e.createJob(t, sp)
	e.settle(t, id, time.Minute)
	e.passCI(t, id)
	j := e.settle(t, id, time.Minute) // deploys, tests, fails, back to implement … to CI
	if j.Stage != store.StageCI || j.QARounds != 1 {
		t.Fatalf("after the failure: %s %s %q rounds %d\n%s", j.Stage, j.Status, j.Reason, j.QARounds, e.events(id))
	}
	if !strings.Contains(e.prompt("coder"), "step 2 shows an error") {
		t.Error("the coding agent didn't get the QA agent's findings")
	}
	e.passCI(t, id)
	j = e.settle(t, id, time.Minute)
	if j.Status != store.JobDone || j.TestStatus != store.TestPassed || q.deploys != 2 {
		t.Fatalf("%s %q deploys %d\n%s", j.Status, j.Reason, q.deploys, e.events(id))
	}
	if ev := e.events(id); !strings.Contains(ev, "qa/back/tester") || !strings.Contains(ev, "qa/advance/tester") {
		t.Errorf("events:\n%s", ev)
	}
	tests, _ := e.st.JobTests(ctx, id)
	if len(tests) != 2 || tests[0].Passed || tests[0].RunID == 0 || tests[1].Comment != "renamed fine" {
		t.Fatalf("tests %+v", tests)
	}
}

// Steps the QA agent can't follow wait for a person, without a round
// with the coding agent.
func TestAgentTestingUntestable(t *testing.T) {
	e, q := qaSetup(t, checkpoint.TestAgent)
	e.overrideCheckpoint(t, "deploy_qa", checkpoint.Auto)
	q.replies = []string{"UNTESTABLE step 1 runs npm in the repository"}
	id := e.toQA(t, "store")
	j := e.settle(t, id, time.Minute)
	if j.Stage != store.StageQA || j.Status != store.JobWaiting || j.QARounds != 0 || j.QARun != 0 ||
		!strings.Contains(j.Reason, "couldn't follow the testing steps") || !strings.Contains(j.Reason, "runs npm") ||
		!hasAction(j, ActAcceptTest) || j.DisputedBy != "" {
		t.Fatalf("%s %s %q rounds %d\n%s", j.Stage, j.Status, j.Reason, j.QARounds, e.events(id))
	}
	e.act(t, id, ActAcceptTest, "Ran it myself.")
	if j = e.settle(t, id, time.Minute); j.Status != store.JobDone || j.TestStatus != store.TestPassed {
		t.Fatalf("%s %q\n%s", j.Status, j.Reason, e.events(id))
	}
}

func TestQAServerHeldByAnotherJob(t *testing.T) {
	e, q := qaSetup(t, checkpoint.TestHuman)
	e.overrideCheckpoint(t, "deploy_qa", checkpoint.Auto)
	a := e.toQA(t, "store")
	if j := e.settle(t, a, time.Minute); j.Status != store.JobWaiting || j.QADeployment == 0 {
		t.Fatalf("a: %s %q", j.Status, j.Reason)
	}
	b := e.toQA(t, "web")
	jb := e.settle(t, b, 0)
	if jb.Status != store.JobQueued || !strings.Contains(jb.Reason, "Waiting for job") || q.deploys != 1 {
		t.Fatalf("b: %s %q deploys %d", jb.Status, jb.Reason, q.deploys)
	}
	// b may still be deployed on purpose; then a's tester can't accept.
	e.act(t, b, ActDeployTest, "")
	e.settle(t, b, time.Minute)
	if err := e.o.Act(context.Background(), 1, a, e.wigy.ID, ActAcceptTest, ""); err == nil || !strings.Contains(err.Error(), "doesn't run this change") {
		t.Fatalf("accepted a change the server no longer runs: %v", err)
	}
	e.act(t, b, ActAcceptTest, "")
	if j := e.settle(t, b, time.Minute); j.Status != store.JobDone {
		t.Fatalf("b: %s %q", j.Status, j.Reason)
	}
}

// A job the QA agent left to a person gives the server to the next one; the
// person deploys it again to test it, and the agent isn't run once more.
func TestQAServerFreeWhileWaiting(t *testing.T) {
	ctx := context.Background()
	e, q := qaSetup(t, checkpoint.TestAgent)
	e.overrideCheckpoint(t, "deploy_qa", checkpoint.Auto)
	q.replies = []string{"UNTESTABLE needs a card", "UNTESTABLE needs another"}
	a := e.toQA(t, "store")
	if j := e.settle(t, a, time.Minute); j.Status != store.JobWaiting || j.QAPersonHead != j.HeadCommit {
		t.Fatalf("a: %s %q person %q", j.Status, j.Reason, j.QAPersonHead)
	}
	b := e.toQA(t, "web")
	if j := e.settle(t, b, time.Minute); j.Status != store.JobWaiting || q.deploys != 2 || len(q.tested) != 2 {
		t.Fatalf("b: %s %q deploys %d tested %d", j.Status, j.Reason, q.deploys, len(q.tested))
	}
	if err := e.o.Act(ctx, 1, a, e.wigy.ID, ActAcceptTest, ""); err == nil {
		t.Fatal("accepted a change the server no longer runs")
	}
	// It says where its deployment went, and still what the agent found.
	if err := e.st.EndDeployment(ctx, e.job(t, a).QADeployment, "deployment 2 replaced it"); err != nil {
		t.Fatal(err)
	}
	if j := e.job(t, a); !strings.HasPrefix(j.Reason, "The QA agent left this change to a person") || !strings.Contains(j.Reason, "runs no more: deployment 2 replaced it.") ||
		!strings.Contains(j.Reason, "\nQA agent: needs a card") {
		t.Fatalf("a's reason: %q", j.Reason)
	}
	e.act(t, a, ActDeployTest, "")
	j := e.settle(t, a, time.Minute)
	if j.Status != store.JobWaiting || !strings.Contains(j.Reason, "Test it by the spec's testing steps") || q.deploys != 3 || len(q.tested) != 2 {
		t.Fatalf("a again: %s %q deploys %d tested %d", j.Status, j.Reason, q.deploys, len(q.tested))
	}
	// Now a person tests there, so a holds the server: b's retry waits.
	if h, err := e.st.QAHolder(ctx, 1, store.EnvQA); err != nil || h != a {
		t.Fatalf("holder %d %v", h, err)
	}
	e.act(t, b, ActRetry, "")
	if j := e.settle(t, b, 0); j.Status != store.JobQueued || !strings.Contains(j.Reason, "Waiting for job") || q.deploys != 3 {
		t.Fatalf("b retried: %s %q deploys %d", j.Status, j.Reason, q.deploys)
	}
	e.act(t, a, ActAcceptTest, "")
	if j := e.settle(t, a, time.Minute); j.Status != store.JobDone {
		t.Fatalf("a: %s %q", j.Status, j.Reason)
	}
	if j := e.settle(t, b, time.Minute); q.deploys != 4 || len(q.tested) != 3 {
		t.Fatalf("b tested again: %s %q deploys %d tested %d", j.Status, j.Reason, q.deploys, len(q.tested))
	}
}

func TestTestingSkipped(t *testing.T) {
	for mode, msg := range map[string]string{checkpoint.TestNone: "manual testing is off", checkpoint.TestSkip: "this project skips QA"} {
		t.Run(mode, func(t *testing.T) { testTestingSkipped(t, mode, msg) })
	}
}

func testTestingSkipped(t *testing.T, mode, msg string) {
	e, q := qaSetup(t, mode)
	sp := e.testedSpec(t, "store", "Rename", "1. Rename it.")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	e.settle(t, id, time.Minute)
	e.passCI(t, id)
	j := e.settle(t, id, time.Minute)
	if j.Status != store.JobDone || j.TestStatus != store.TestSkipped || q.deploys != 0 ||
		!strings.Contains(e.events(id), "qa/advance/shipwerk: No testing: "+msg) {
		t.Fatalf("%s %s\n%s", j.Status, j.TestStatus, e.events(id))
	}
}

func TestDeployFailureAndSkip(t *testing.T) {
	e, q := qaSetup(t, checkpoint.TestHuman)
	q.fail = true
	id := e.toQA(t, "store")
	j := e.job(t, id)
	if j.Status != store.JobWaiting || !strings.Contains(j.Reason, "failed: build failed") {
		t.Fatalf("%s %q", j.Status, j.Reason)
	}
	q.fail = false
	e.agentModes(t, "reviewer", "approve")
	e.act(t, id, ActRetry, "") // deploys again
	if j = e.settle(t, id, time.Minute); q.deploys != 2 || !strings.Contains(j.Reason, "accept it") {
		t.Fatalf("after retry: %q deploys %d", j.Reason, q.deploys)
	}
	e.act(t, id, ActSkipTest, "")
	if j = e.settle(t, id, time.Minute); j.Status != store.JobDone || j.TestStatus != store.TestSkipped {
		t.Fatalf("after skip: %s %s", j.Status, j.TestStatus)
	}
}

// Before a head is deployed for testing, what merged into the default
// branch meanwhile is merged into the job's branch, so QA tests the change
// as it will merge (and gets fixes to how it is deployed): a retry after a
// failed deployment picks it up too.
func TestQAMergesTheDefaultBranchFirst(t *testing.T) {
	ctx := context.Background()
	e, q := qaSetup(t, checkpoint.TestHuman)
	q.fail = true
	id := e.toQA(t, "store")
	j := e.job(t, id)
	if j.Status != store.JobWaiting || !strings.Contains(j.Reason, "failed: build failed") || j.Asks || q.deploys != 1 {
		t.Fatalf("%s %q deploys %d", j.Status, j.Reason, q.deploys)
	}
	old := j.HeadCommit
	main := e.pushMain(t, "Dockerfile", "fixed\n")
	q.fail = false
	e.agentModes(t, "reviewer", "approve")
	e.act(t, id, ActRetry, "")
	j = e.settle(t, id, time.Minute)
	if j.Stage != store.StageCI || j.HeadCommit == old || j.BaseCommit != main ||
		!strings.Contains(e.events(id), "were merged into the branch before testing") {
		t.Fatalf("%s %s %q\n%s", j.Stage, j.Status, j.Reason, e.events(id))
	}
	e.passCI(t, id)
	j = e.settle(t, id, time.Minute)
	if j.Stage != store.StageQA || j.Status != store.JobWaiting || !strings.Contains(j.Reason, "accept it or decline it") || !j.Asks || q.deploys != 2 {
		t.Fatalf("%s %s %q deploys %d\n%s", j.Stage, j.Status, j.Reason, q.deploys, e.events(id))
	}
	dep, _ := e.st.Deployment(ctx, 1, j.QADeployment)
	if _, err := git(ctx, j.Worktree, "merge-base", "--is-ancestor", main, dep.Commit); err != nil {
		t.Errorf("deployed %s, which lacks main's %s", dep.Commit, main)
	}
	// Up to date: a redeploy doesn't merge again.
	e.act(t, id, ActDeployTest, "")
	if j = e.settle(t, id, time.Minute); j.Stage != store.StageQA || q.deploys != 3 {
		t.Fatalf("redeploy: %s %q deploys %d", j.Stage, j.Reason, q.deploys)
	}
}

// QA's catch-up merge counts conflict rounds too; after the limit, Retry
// gives the coding agent its rounds again.
func TestQAConflictLimitRetry(t *testing.T) {
	ctx := context.Background()
	e, q := qaSetup(t, checkpoint.TestHuman)
	q.fail = true
	id := e.toQA(t, "store")
	j := e.job(t, id)
	files, _ := filepath.Glob(filepath.Join(j.Worktree, "f-*.txt"))
	if len(files) != 1 {
		t.Fatalf("files %v", files)
	}
	e.pushMain(t, filepath.Base(files[0]), "theirs\n")
	e.st.UpdateJob(ctx, id, store.JobFields{"conflict_rounds": MaxConflictRounds})
	e.act(t, id, ActDeployTest, "")
	if j = e.settle(t, id, time.Minute); j.Stage != store.StageQA || j.Status != store.JobWaiting || !strings.Contains(j.Reason, "again after 3 rounds") {
		t.Fatalf("%s %s %q\n%s", j.Stage, j.Status, j.Reason, e.events(id))
	}
	e.agentModes(t, "coder", "merge")
	e.agentModes(t, "reviewer", "approve")
	e.act(t, id, ActRetry, "")
	if j = e.settle(t, id, time.Minute); j.Stage != store.StageCI || j.ConflictRounds != 1 {
		t.Fatalf("%s %s %q rounds %d\n%s", j.Stage, j.Status, j.Reason, j.ConflictRounds, e.events(id))
	}
}
