package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/checkout"
	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
)

// cloning makes the orchestrator clone the repository itself.
func (e env) cloning(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := e.st.SetCheckout(ctx, 1, "", ""); err != nil {
		t.Fatal(err)
	}
	// Its GitHub URL leads to the local origin.
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+e.origin+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "https://github.com/example/shipwerk.git")
	e.o.Checkouts = &checkout.Checkouts{Store: e.st, Dir: filepath.Join(e.dir, "repos")}
}

// A job clones its repository, and a checkout that disappears is made
// again, with the job's worktree from its pushed branch.
func TestJobClones(t *testing.T) {
	e := setup(t)
	e.cloning(t)
	id := e.createJob(t, e.approvedSpec(t, "store", "One"))
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	e.settle(t, id, time.Minute)
	e.passCI(t, id)
	j := e.settle(t, id, time.Minute)
	if j.Stage != store.StageMerge || j.Status != store.JobWaiting {
		t.Fatalf("before: %s %s %s", j.Stage, j.Status, j.Reason)
	}
	if err := os.RemoveAll(filepath.Join(e.dir, "repos")); err != nil {
		t.Fatal(err)
	}
	e.act(t, id, ActConfirmMerge, "")
	if j = e.settle(t, id, time.Minute); j.Status != store.JobDone || !strings.Contains(j.Log, "on the pushed branch") {
		t.Fatalf("after: %s %s %s\n%s", j.Stage, j.Status, j.Reason, j.Log)
	}
}

// Commits that were never pushed are gone with the checkout: the job says
// so instead of going on without them.
func TestLostCommits(t *testing.T) {
	e := setup(t)
	e.cloning(t)
	e.setCheckpoint(t, "review", checkpoint.ReviewHuman)
	id := e.createJob(t, e.approvedSpec(t, "store", "One"))
	e.agentModes(t, "coder", "commit")
	if j := e.settle(t, id, time.Minute); j.Stage != store.StageReview {
		t.Fatalf("before: %s %s", j.Stage, j.Reason)
	}
	os.RemoveAll(filepath.Join(e.dir, "repos"))
	e.act(t, id, ActAcceptReview, "")
	j := e.settle(t, id, time.Minute)
	if j.Status == store.JobDone || e.gh.called("create") != 0 || !strings.Contains(j.Reason+j.Error, "never pushed") {
		t.Fatalf("after: %s %s %q %q", j.Stage, j.Status, j.Reason, j.Error)
	}
}

func TestCloneFailureWaits(t *testing.T) {
	e := setup(t)
	e.cloning(t)
	t.Setenv("GIT_CONFIG_KEY_0", "url."+e.origin+"-missing.insteadOf")
	id := e.createJob(t, e.approvedSpec(t, "store", "One"))
	if j := e.settle(t, id, time.Minute); j.Status != store.JobWaiting || !strings.Contains(j.Reason, "Cloning repository shipwerk failed") {
		t.Fatalf("%s %s", j.Status, j.Reason)
	}
}
