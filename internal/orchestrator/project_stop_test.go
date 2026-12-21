package orchestrator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
)

// A stopped project finishes its active job, fixes included, and starts no
// other until it is started again.
func TestStoppedProjectFinishesJobs(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	j := e.fixing(t) // its coding agent still has to run once more
	e.setCheckpoint(t, "start_coding", checkpoint.Auto)
	two := e.approvedSpec(t, "store", "Two")
	if _, err := e.st.StopProject(ctx, 1, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	old := j.HeadCommit
	if j = e.settle(t, j.ID, time.Minute); j.Stage != store.StageCI || j.HeadCommit == old {
		t.Fatalf("the active job didn't go on: %s %s %s", j.Stage, j.Status, j.Reason)
	}
	e.passCI(t, j.ID)
	if j = e.settle(t, j.ID, time.Minute); j.Status != store.JobDone {
		t.Fatalf("%s %s", j.Status, j.Reason)
	}
	e.o.Dispatch(ctx)
	e.o.Wait()
	if e.specJob(t, two) != 0 {
		t.Fatal("a job started in a stopped project")
	}
	repos, _ := e.st.Repositories(ctx, 1)
	if _, err := e.st.CreateJob(ctx, 1, two.ID, repos[0].ID, e.wigy.ID); !errors.Is(err, store.ErrProjectStopped) {
		t.Fatalf("by hand: %v", err)
	}

	if _, err := e.st.StartProject(ctx, 1); err != nil {
		t.Fatal(err)
	}
	e.agentModes(t, "coder", "commit")
	e.o.Dispatch(ctx)
	e.o.Wait()
	id := e.specJob(t, two)
	if id == 0 {
		t.Fatal("nothing started after Start")
	}

	// A cancelled job has ended: retrying it is new work.
	if _, err := e.o.Cancel(ctx, 1, id, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	e.st.StopProject(ctx, 1, e.wigy.ID)
	if err := e.o.Act(ctx, 1, id, e.wigy.ID, ActRetry, ""); !errors.Is(err, store.ErrProjectStopped) {
		t.Fatalf("retry: %v", err)
	}
}
