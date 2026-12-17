package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
)

// specJob is the only job of a spec; 0 without one.
func (e env) specJob(t *testing.T, sp store.Spec) int64 {
	t.Helper()
	jobs, err := e.st.SpecJobs(context.Background(), 1, sp.ID)
	if err != nil || len(jobs) > 1 {
		t.Fatalf("jobs of %s: %d %v", sp.Title, len(jobs), err)
	}
	if len(jobs) == 0 {
		return 0
	}
	return jobs[0].ID
}

// A module's approved specs are implemented one after another.
func TestNextSpecStartsAfterMerge(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	e.setCheckpoint(t, "merge_pr", checkpoint.Auto)
	one, two, three := e.approvedSpec(t, "store", "One"), e.approvedSpec(t, "store", "Two"), e.approvedSpec(t, "store", "Three")
	other := e.approvedSpec(t, "web", "Other")
	e.o.Dispatch(ctx)
	e.o.Wait()
	if e.specJob(t, one) != 0 {
		t.Fatal("started although a person starts coding")
	}

	e.setCheckpoint(t, "start_coding", checkpoint.Auto)
	if err := e.st.SetMaxJobs(ctx, 1, 0); err != nil { // modules in parallel
		t.Fatal(err)
	}
	e.agentModes(t, "coder", "commit", "commit", "commit", "commit")
	e.agentModes(t, "reviewer", "approve", "approve", "approve", "approve")
	e.o.Dispatch(ctx)
	e.o.Wait()
	first := e.specJob(t, one)
	if first == 0 || e.specJob(t, other) == 0 || e.specJob(t, two) != 0 {
		t.Fatalf("at first: %d %d %d", first, e.specJob(t, other), e.specJob(t, two))
	}
	e.settle(t, first, time.Minute)
	e.passCI(t, first)
	if j := e.settle(t, first, time.Minute); j.Status != store.JobDone {
		t.Fatalf("first: %s %s", j.Status, j.Reason)
	}
	e.o.Dispatch(ctx)
	e.o.Wait()
	second := e.specJob(t, two)
	if second == 0 || e.specJob(t, three) != 0 {
		t.Fatalf("after the first merge: %d %d", second, e.specJob(t, three))
	}

	// A cancelled job holds the specs after it, until its spec is dealt with.
	if _, err := e.o.Cancel(ctx, 1, second, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	e.o.Dispatch(ctx)
	e.o.Wait()
	if e.specJob(t, three) != 0 {
		t.Fatal("skipped a cancelled spec")
	}
	if j, err := e.st.HoldingJob(ctx, 1, "store"); err != nil || j.ID != second {
		t.Fatalf("holding: %d %v", j.ID, err)
	}
	sp, _ := e.st.Spec(ctx, 1, two.ID)
	if err := e.st.DecideSpec(ctx, 1, two.ID, "implemented", "", sp.Version, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	e.o.Dispatch(ctx)
	e.o.Wait()
	if id := e.specJob(t, three); id == 0 || !strings.Contains(e.events(id), "queued/shipwerk") {
		t.Fatalf("third: %d", id)
	}
}

// Specs of a complete module aren't started.
func TestNextSpecSkipsCompleteModule(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	sp := e.approvedSpec(t, "store", "One")
	mods, _ := e.st.Modules(ctx, 1)
	for _, m := range mods {
		if m.Key == "store" {
			if err := e.st.SetModuleStatus(ctx, 1, m.ID, "complete", e.wigy.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.setCheckpoint(t, "start_coding", checkpoint.Auto)
	e.o.Dispatch(ctx)
	e.o.Wait()
	if e.specJob(t, sp) != 0 {
		t.Error("started")
	}
}
