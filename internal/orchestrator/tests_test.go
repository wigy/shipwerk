package orchestrator

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
)

// Failing tests go back to the coding agent with their output; passing
// tests continue to review. The agents are told what the level asks.
func TestTestStepFixLoop(t *testing.T) {
	e := setup(t)
	fail := filepath.Join(e.dir, "tests-fail")
	os.WriteFile(fail, nil, 0o644)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit") // its second attempt changes nothing: the job waits
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)

	j := e.settle(t, id, time.Minute)
	if j.Stage != store.StageImplement || j.FixAttempts != 1 || j.AutotestStatus != store.AutotestFailed {
		t.Fatalf("after failing tests: %s %s attempts %d %s", j.Stage, j.Status, j.FixAttempts, j.AutotestStatus)
	}
	fb, _ := e.st.JobFeedback(context.Background(), id, true)
	if len(fb) != 1 || fb[0].Source != "tests" || !strings.Contains(fb[0].Body, "FAIL: TestThing") {
		t.Fatalf("feedback: %+v", fb)
	}
	coder := e.prompt("coder")
	for _, want := range []string{"# Automated tests", "The project requires unit tests: every change adds or updates unit tests", "tests-fail"} {
		if !strings.Contains(coder, want) {
			t.Errorf("coder prompt lacks %q:\n%s", want, coder)
		}
	}

	os.Remove(fail)
	e.agentModes(t, "coder", "commit")
	e.act(t, id, ActSendBack, "Try again.")
	j = e.settle(t, id, time.Minute)
	if j.Stage != store.StageCI || j.AutotestStatus != store.AutotestPassed || j.AutotestHead != j.HeadCommit {
		t.Fatalf("after passing tests: %s %s %s", j.Stage, j.Status, j.AutotestStatus)
	}
	if !strings.Contains(e.prompt("coder"), "FAIL: TestThing") {
		t.Error("the coder didn't get the failure")
	}
	if r := e.prompt("reviewer"); !strings.Contains(r, "passed on this change") || !strings.Contains(r, "hollow tests") {
		t.Errorf("reviewer prompt:\n%s", r)
	}
	if ev := e.events(id); !strings.Contains(ev, "test/back/") || !strings.Contains(ev, "test/advance/shipwerk: The tests passed on") {
		t.Errorf("events:\n%s", ev)
	}
}

// Without a test command the job waits; a person may continue without
// tests, and the merge accepts that.
func TestTestStepWithoutCommand(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	repos, _ := e.st.Repositories(ctx, 1)
	r := repos[0]
	r.TestCmd = ""
	if err := e.st.UpdateRepository(ctx, r, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	e.setCheckpoint(t, "merge_pr", checkpoint.Auto)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	if j.Status != store.JobWaiting || j.Stage != store.StageTest || !strings.Contains(j.Reason, "has no test command") {
		t.Fatalf("no command: %s %s %s", j.Stage, j.Status, j.Reason)
	}
	if !strings.Contains(e.prompt("coder"), "no test command set in Shipwerk") {
		t.Error("coder not told about the missing command")
	}
	acts := strings.Join(Actions(j, false), ",")
	if !strings.Contains(acts, "skip_tests,send_back") {
		t.Fatalf("actions: %v", acts)
	}
	e.act(t, id, ActSkipTests, "")
	e.passCI(t, id)
	if j = e.settle(t, id, time.Minute); j.Status != store.JobDone || j.AutotestStatus != store.AutotestSkipped {
		t.Fatalf("skipped tests: %s %s %s", j.Status, j.Reason, j.AutotestStatus)
	}
}

// With no automated tests the step passes without running anything, and a
// repository without workflows doesn't wait for CI.
func TestNoTestsNoCI(t *testing.T) {
	e := setup(t)
	os.WriteFile(filepath.Join(e.dir, "tests-fail"), nil, 0o644) // would fail if it ran
	for _, args := range [][]string{{"rm", "-q", "-r", ".github"}, {"commit", "-q", "-m", "no CI"}, {"push", "-q", "origin", "main"}} {
		if out, err := exec.Command("git", append([]string{"-C", e.checkout}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	e.overrideCheckpoint(t, "automated_tests", checkpoint.TestsNone)
	e.setCheckpoint(t, "merge_pr", checkpoint.Auto)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	if j.Status != store.JobDone || j.AutotestStatus != store.AutotestSkipped || j.CIStatus != "skipped" {
		t.Fatalf("%s %s %s autotest %s ci %s", j.Stage, j.Status, j.Reason, j.AutotestStatus, j.CIStatus)
	}
	ev := e.events(id)
	for _, want := range []string{"No automated tests", "No CI: the repository has no GitHub Actions workflows."} {
		if !strings.Contains(ev, want) {
			t.Errorf("events lack %q:\n%s", want, ev)
		}
	}
	if !strings.Contains(e.prompt("coder"), "requires no automated tests") {
		t.Error("coder prompt")
	}
}

// A merge re-checks the tests: a head that didn't pass them goes back.
func TestMergeNeedsPassedTests(t *testing.T) {
	e := setup(t)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	if j.Stage != store.StageCI {
		t.Fatalf("%s %s", j.Stage, j.Reason)
	}
	// As if the head had failed its tests: the merge sends it back to them.
	e.st.UpdateJob(context.Background(), id, store.JobFields{"autotest_status": store.AutotestFailed})
	e.passCI(t, id)
	j = e.settle(t, id, time.Minute)
	if j.Stage != store.StageMerge || j.AutotestStatus != store.AutotestPassed {
		t.Fatalf("%s %s %s", j.Stage, j.Status, j.AutotestStatus)
	}
	if !strings.Contains(e.events(id), "The tests haven't passed on") {
		t.Errorf("events:\n%s", e.events(id))
	}
}

// The tests fail for a reason outside the code, so the coding agent has
// nothing to change: a person continues with the work and the tests run again.
func TestKeepWorkAfterNoChanges(t *testing.T) {
	e := setup(t)
	failing := filepath.Join(e.dir, "tests-fail")
	os.WriteFile(failing, nil, 0o644)
	e.setCheckpoint(t, "merge_pr", checkpoint.Auto)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit", "nothing")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	if j.Status != store.JobWaiting || j.Stage != store.StageImplement || !strings.Contains(j.Reason, "continue with the work") {
		t.Fatalf("no changes: %s %s %s", j.Stage, j.Status, j.Reason)
	}
	os.Remove(failing)
	e.act(t, id, ActKeepWork, "")
	if fb, _ := e.st.JobFeedback(context.Background(), id, true); len(fb) != 0 {
		t.Errorf("feedback still pending: %+v", fb)
	}
	e.passCI(t, id)
	if j = e.settle(t, id, time.Minute); j.Status != store.JobDone || j.AutotestStatus != store.AutotestPassed {
		t.Fatalf("kept work: %s %s %s %s", j.Stage, j.Status, j.Reason, j.AutotestStatus)
	}
}

// Keeping the work also settles a review that requested changes, which would
// otherwise send the same commit back again.
func TestKeepWorkAfterReview(t *testing.T) {
	e := setup(t)
	e.setCheckpoint(t, "merge_pr", checkpoint.Auto)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit", "nothing")
	e.agentModes(t, "reviewer", "changes")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	if j.Status != store.JobWaiting || j.Stage != store.StageImplement {
		t.Fatalf("no changes: %s %s %s", j.Stage, j.Status, j.Reason)
	}
	e.act(t, id, ActKeepWork, "")
	e.passCI(t, id)
	if j = e.settle(t, id, time.Minute); j.Status != store.JobDone {
		t.Fatalf("kept work: %s %s %s", j.Stage, j.Status, j.Reason)
	}
}

// Without any commits there is no work to continue with.
func TestKeepWorkNeedsCommits(t *testing.T) {
	j := store.Job{Status: store.JobWaiting, Stage: store.StageImplement}
	if a := strings.Join(Actions(j, false), ","); strings.Contains(a, ActKeepWork) {
		t.Errorf("actions: %s", a)
	}
}
