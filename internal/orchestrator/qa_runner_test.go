package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
)

// A QA Runner's deployment is needed while its change is tested; one that
// ends before that can't be accepted and is deployed again.
func TestTestDeploymentEnds(t *testing.T) {
	ctx := context.Background()
	e, q := qaSetup(t, checkpoint.TestHuman)
	id := e.toQA(t, "store")
	needed := func() bool {
		t.Helper()
		all, err := e.st.RunnerDeployments(ctx)
		if err != nil || len(all) != 1 {
			t.Fatalf("%+v %v", all, err)
		}
		return all[0].Needed
	}
	j := e.job(t, id)
	if err := e.st.SetDeploymentRunner(ctx, j.QADeployment, "https://qa.example.com", "d1"); err != nil {
		t.Fatal(err)
	}
	if !needed() {
		t.Error("not needed while a person tests")
	}
	if err := e.st.EndDeployment(ctx, j.QADeployment, "it expired"); err != nil {
		t.Fatal(err)
	}
	if j = e.job(t, id); j.Status != store.JobWaiting || !strings.Contains(j.Reason, "it expired") {
		t.Fatalf("%s %q", j.Status, j.Reason)
	}
	if err := e.o.Act(ctx, 1, id, e.wigy.ID, ActAcceptTest, ""); err == nil || !strings.Contains(err.Error(), "doesn't run this change now") {
		t.Fatalf("accepted what nobody could test: %v", err)
	}
	e.act(t, id, ActRetry, "")
	if j = e.settle(t, id, time.Minute); q.deploys != 2 || !strings.Contains(j.Reason, "accept it") {
		t.Fatalf("after retry: %q deploys %d", j.Reason, q.deploys)
	}
	if err := e.st.SetDeploymentRunner(ctx, j.QADeployment, "https://qa.example.com", "d2"); err != nil {
		t.Fatal(err)
	}
	e.act(t, id, ActAcceptTest, "")
	if j = e.settle(t, id, time.Minute); j.Status != store.JobDone {
		t.Fatalf("%s %s %q", j.Stage, j.Status, j.Reason)
	}
	if needed() {
		t.Error("still needed after the merge")
	}
}
