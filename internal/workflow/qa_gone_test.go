package workflow

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

// A failure on a server that went away deploys again instead of returning
// the item to coding, and not without end.
func TestQADeploymentGone(t *testing.T) {
	ctx := context.Background()
	q := qaSetup(t, "agent")
	q.target(t, store.EnvQA)
	id := q.toQA(t, store.Spec{Title: "Fix", BodyMD: "b", TestMD: "1. Open /x"})
	q.d.gone = "deployment 85 replaced it"
	for n := 1; n <= maxTestDeploys; n++ {
		if len(q.d.starts) != n {
			t.Fatalf("round %d: %d deployments, %q", n, len(q.d.starts), q.item(t, id).Message)
		}
		if holder, err := q.st.QAItemHolder(ctx, 1, store.EnvQA); err != nil || holder != id {
			t.Errorf("holder %d %v", holder, err)
		}
		deps, _ := q.st.Deployments(ctx, 1, 1)
		q.st.FinishDeployment(ctx, deps[0].ID, "")
		q.tick(1)
		if len(q.tester.runs) != n {
			t.Fatalf("round %d: %d QA runs, %q", n, len(q.tester.runs), q.item(t, id).Message)
		}
		if err := q.st.CompleteRun(ctx, q.tester.runs[n-1], `{"results":[{"spec":`+strconv.FormatInt(q.tester.specs[0].ID, 10)+`,"passed":false,"notes":"404"}],"summary":"Down."}`, 1, 1); err != nil {
			t.Fatal(err)
		}
		q.tick(1)
	}
	w := q.item(t, id)
	is(t, w, StageQA, store.WorkFailed)
	if !strings.Contains(w.Message, "runs no more: deployment 85 replaced it") {
		t.Errorf("%q", w.Message)
	}
	if holder, _ := q.st.QAItemHolder(ctx, 1, store.EnvQA); holder != 0 {
		t.Errorf("still held by %d", holder)
	}
}

// An item isn't deployed over a job's head that is being tested.
func TestQAWaitsForJobTesting(t *testing.T) {
	ctx := context.Background()
	q := qaSetup(t, "human")
	q.target(t, store.EnvQA)
	other := q.item(t, q.create(t, store.WorkBug, false))
	spec, err := q.st.AddFollowUpSpec(ctx, other, store.Spec{Title: "Other", BodyMD: "b", TestMD: "x"}, q.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	job, err := q.st.CreateJob(ctx, 1, spec, q.repoID, q.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.st.BeginStep(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := q.st.UpdateJob(ctx, job, store.JobFields{"head_commit": "abc"}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.st.EndStep(ctx, job, q.wigy.ID, store.StepEnd{Status: store.JobWaiting, Stage: store.StageQA, Kind: "ask", Reason: "Test it."}); err != nil {
		t.Fatal(err)
	}
	dep, err := q.st.StartDeployment(ctx, store.Deployment{ProjectID: 1, Env: store.EnvQA, JobID: job, Repository: "app", Commit: "abc", Host: "h"}, q.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	q.st.FinishDeployment(ctx, dep, "")
	id := q.toQA(t, store.Spec{Title: "Fix", BodyMD: "b", TestMD: "1. Open /x"})
	if w := q.item(t, id); len(q.d.starts) != 0 || !strings.Contains(w.Message, "testing on QA") {
		t.Fatalf("%q, deployments %v", w.Message, q.d.starts)
	}
	if err := q.st.EndDeployment(ctx, dep, "it expired"); err != nil {
		t.Fatal(err)
	}
	q.tick(2)
	if len(q.d.starts) != 1 {
		t.Errorf("not deployed once the server was free: %q", q.item(t, id).Message)
	}
}

// Nor over another item's that is being tested.
func TestQAWaitsForItemTesting(t *testing.T) {
	ctx := context.Background()
	q := qaSetup(t, "agent")
	q.target(t, store.EnvQA)
	a := q.toQA(t, store.Spec{Title: "A", BodyMD: "b", TestMD: "1. Open /a"})
	deps, _ := q.st.Deployments(ctx, 1, 1)
	q.st.FinishDeployment(ctx, deps[0].ID, "")
	q.tick(1)
	b := q.toQA(t, store.Spec{Title: "B", BodyMD: "b", TestMD: "1. Open /b"})
	if w := q.item(t, b); len(q.d.starts) != 1 || !strings.Contains(w.Message, "Waiting for work item "+strconv.FormatInt(a, 10)+"'s testing on QA") {
		t.Fatalf("%q, deployments %v", w.Message, q.d.starts)
	}
	if err := q.st.CompleteRun(ctx, q.tester.runs[0], `{"results":[{"spec":`+strconv.FormatInt(q.tester.specs[0].ID, 10)+`,"passed":true,"notes":"ok"}],"summary":"Good."}`, 1, 1); err != nil {
		t.Fatal(err)
	}
	q.tick(2)
	is(t, q.item(t, a), StageQA, store.WorkApproval)
	if len(q.d.starts) != 2 {
		t.Errorf("not deployed once the server was free: %q", q.item(t, b).Message)
	}
}
