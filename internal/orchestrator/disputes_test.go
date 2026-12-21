package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/store"
)

const why = "The spec rules this out."

// explain makes the coding agent explain itself in its replies.
func (e env) explain(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.dir, "coder-result"), []byte(why), 0o644); err != nil {
		t.Fatal(err)
	}
}

// asked checks that the job waits for a person at stage, with both sides.
func (e env) asked(t *testing.T, j store.Job, stage, finding string) {
	t.Helper()
	if j.Status != store.JobWaiting || j.Stage != stage || !strings.Contains(j.Reason, finding) || !strings.Contains(j.Reason, "\nCoding agent: "+why) {
		t.Fatalf("%s %s %q\n%s", j.Stage, j.Status, j.Reason, e.events(j.ID))
	}
}

// atQA is a job whose first QA test fails with the coding agent changing
// nothing; then QA answers with again.
func atQA(t *testing.T, again string) (env, *fakeQA, store.Job) {
	t.Helper()
	e, q := qaSetup(t, checkpoint.TestAgent)
	e.overrideCheckpoint(t, "deploy_qa", checkpoint.Auto)
	e.explain(t)
	q.replies = []string{"FAIL step 7 shows legal", again}
	sp := e.testedSpec(t, "store", "Rename", "1. Rename it.")
	e.agentModes(t, "coder", "commit", "nothing")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	e.settle(t, id, time.Minute)
	e.passCI(t, id)
	return e, q, e.settle(t, id, time.Minute)
}

func TestQADisputeAccepted(t *testing.T) {
	e, q, j := atQA(t, "PASS the spec says so")
	if j.Status != store.JobDone || j.DisputedBy != "" || len(q.tested) != 2 {
		t.Fatalf("%s %s %q\n%s", j.Stage, j.Status, j.Reason, e.events(j.ID))
	}
	if a := q.tested[1]; a.DisputedBy != disputeQA || a.Summary != why || a.HeadCommit != q.tested[0].HeadCommit {
		t.Errorf("the QA agent didn't get the explanation: %q %q", a.DisputedBy, a.Summary)
	}
}

func TestQADisputeAsksPerson(t *testing.T) {
	ctx := context.Background()
	e, q, j := atQA(t, "FAIL still shows legal")
	e.asked(t, j, store.StageQA, "QA agent: still shows legal")
	if !hasAction(j, ActAcceptTest) || !hasAction(j, ActDeclineTest) {
		t.Errorf("actions %v", Actions(j, false))
	}
	// A person's decline isn't the agents' to settle.
	e.agentModes(t, "coder", "nothing")
	e.act(t, j.ID, ActDeclineTest, "It must list the problems.")
	if j = e.settle(t, j.ID, time.Minute); j.Status != store.JobWaiting || j.Stage != store.StageImplement || len(q.tested) != 2 {
		t.Fatalf("declined: %s %s %q", j.Stage, j.Status, j.Reason)
	}
	// Once the coding agent commits something, the dispute is over.
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	e.act(t, j.ID, ActSendBack, "Do it.")
	if j = e.settle(t, j.ID, time.Minute); j.DisputedBy != "" || j.Stage != store.StageCI {
		t.Fatalf("after a commit: %s %q", j.Stage, j.DisputedBy)
	}
	if n, _ := e.st.JobFeedback(ctx, j.ID, true); len(n) != 0 {
		t.Errorf("pending %+v", n)
	}
}

func TestReviewDispute(t *testing.T) {
	for _, again := range []string{"approve", "changes"} {
		t.Run(again, func(t *testing.T) {
			e := setup(t)
			e.explain(t)
			sp := e.approvedSpec(t, "store", "One")
			e.agentModes(t, "coder", "commit", "nothing")
			e.agentModes(t, "reviewer", "changes", again)
			id := e.createJob(t, sp)
			j := e.settle(t, id, time.Minute)
			p := e.prompt("reviewer")
			if !strings.Contains(p, "a.go:3: no test") || !strings.Contains(p, why) {
				t.Errorf("the reviewer didn't get both sides:\n%s", p)
			}
			if again == "approve" {
				if j.Stage != store.StageCI || j.DisputedBy != "" {
					t.Fatalf("%s %s %q", j.Stage, j.Status, j.Reason)
				}
				return
			}
			e.asked(t, j, store.StageReview, "Review agent: Missing test.")
			// Retry asks the review agent once more.
			e.agentModes(t, "reviewer", "approve")
			e.act(t, id, ActRetry, "")
			if j = e.settle(t, id, time.Minute); j.Stage != store.StageCI {
				t.Fatalf("retry: %s %s %q", j.Stage, j.Status, j.Reason)
			}
		})
	}
}

func TestTestsDispute(t *testing.T) {
	e := setup(t)
	e.explain(t)
	failing := filepath.Join(e.dir, "tests-fail")
	os.WriteFile(failing, nil, 0o644)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit", "nothing")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	e.asked(t, j, store.StageTest, "FAIL: TestThing")
	if n := strings.Count(e.events(id), "test/"); n != 2 { // back, wait
		t.Errorf("events:\n%s", e.events(id))
	}
	os.Remove(failing)
	e.act(t, id, ActRetry, "")
	if j = e.settle(t, id, time.Minute); j.Stage != store.StageCI || j.DisputedBy != "" || j.FixLimit != 3 {
		t.Fatalf("retry: %s %s %q", j.Stage, j.Status, j.Reason)
	}
}

func TestCIDispute(t *testing.T) {
	e := setup(t)
	e.explain(t)
	e.setCheckpoint(t, "merge_pr", checkpoint.Auto)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit", "nothing")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	// GitHub goes on showing the failed run: first as not started again yet.
	e.gh.setRuns(j.HeadCommit, github.WorkflowRun{ID: 9, Name: "test", Status: "completed", Conclusion: "failure", HeadSHA: j.HeadCommit})
	j = e.settle(t, id, 5*time.Minute)
	e.asked(t, j, store.StageCI, "CI: test: failure")
	if n := e.gh.called("rerun 9"); n != 1 {
		t.Fatalf("CI ran again %d times", n)
	}
	if !hasAction(j, ActSendBack) || !hasAction(j, ActSkipCI) {
		t.Errorf("actions %v", Actions(j, false))
	}
	// Retry runs it on GitHub again; now it passes.
	e.act(t, id, ActRetry, "")
	e.settle(t, id, 0)
	if n := e.gh.called("rerun 9"); n != 2 {
		t.Fatalf("retry: CI ran again %d times", n-1)
	}
	e.passCI(t, id)
	if j = e.settle(t, id, time.Minute); j.Status != store.JobDone || j.DisputedBy != "" {
		t.Fatalf("%s %s %q", j.Stage, j.Status, j.Reason)
	}
}
