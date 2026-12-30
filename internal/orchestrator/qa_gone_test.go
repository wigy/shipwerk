package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
)

// tested carries a new job of a tested spec as far as it goes.
func (e env) tested(t *testing.T) store.Job {
	t.Helper()
	sp := e.testedSpec(t, "store", "Rename store", "1. Open the page.")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	e.settle(t, id, time.Minute)
	e.passCI(t, id)
	return e.settle(t, id, 5*time.Minute)
}

// What the QA agent found on a server that went away under it isn't held
// against the change: the head is deployed and tested again.
func TestDeploymentGoneUnderTest(t *testing.T) {
	e, q := qaSetup(t, checkpoint.TestAgent)
	q.replies = []string{"FAIL 404 no such deployment", "PASS all good"}
	q.gone = []string{"deployment 85 replaced it"}
	j := e.tested(t)
	id := j.ID
	if j.Status != store.JobDone || q.deploys != 2 || j.QARounds != 0 {
		t.Fatalf("%s %s %q deploys %d rounds %d\n%s", j.Stage, j.Status, j.Reason, q.deploys, j.QARounds, e.events(id))
	}
	if tests, _ := e.st.JobTests(context.Background(), id); len(tests) != 1 || !tests[0].Passed {
		t.Errorf("tests %+v", tests)
	}
}

// A server that keeps going away isn't deployed forever.
func TestDeploymentKeepsGoingAway(t *testing.T) {
	e, q := qaSetup(t, checkpoint.TestAgent)
	for range 5 {
		q.replies = append(q.replies, "UNTESTABLE nothing there")
		q.gone = append(q.gone, "it expired")
	}
	j := e.tested(t)
	if j.Status != store.JobWaiting || q.deploys != MaxTestDeploys || !strings.Contains(j.Reason, "went away 3 times") {
		t.Fatalf("%s %q deploys %d", j.Status, j.Reason, q.deploys)
	}
}
