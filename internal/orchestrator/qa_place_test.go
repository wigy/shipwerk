package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
)

// runnerSetup is a pipeline whose QA server is a QA Runner and whose QA
// agent can't test the first n changes.
func runnerSetup(t *testing.T, n int) (env, *fakeQA) {
	t.Helper()
	e, q := qaSetup(t, checkpoint.TestAgent)
	e.overrideCheckpoint(t, "deploy_qa", checkpoint.Auto)
	q.runner = "https://qa.example.com"
	if err := e.st.SetDeployTarget(context.Background(), store.DeployTarget{ProjectID: 1, Env: store.EnvQA, Kind: store.TargetRunner,
		RepositoryID: 1, RunnerAPI: q.runner, RunnerToken: "shipwerk-token-0123"}, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= n; i++ {
		q.replies = append(q.replies, fmt.Sprintf("UNTESTABLE needs card %d", i))
	}
	return e, q
}

// tend ends the deployments QA Runner needn't run, as deploy.Deployer.Tend
// does, and returns the jobs whose deployments stay up.
func (e env) tend(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	ds, err := e.st.Deployments(ctx, 1, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if d.RunnerID == "" {
			if err := e.st.SetDeploymentRunner(ctx, d.ID, d.RunnerAPI, fmt.Sprintf("d%d", d.ID)); err != nil {
				t.Fatal(err)
			}
		}
	}
	all, err := e.st.RunnerDeployments(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var up []string
	for _, d := range all {
		if d.Needed {
			up = append(up, fmt.Sprint(d.JobID))
		} else if err := e.st.EndDeployment(ctx, d.ID, d.Why); err != nil {
			t.Fatal(err)
		}
	}
	return strings.Join(up, " ")
}

// The change the QA agent leaves to a person stays up beside the next one
// under test; of several, the longest waiting, until a person asks for
// another or is done with it.
func TestPlaceForPeople(t *testing.T) {
	ctx := context.Background()
	e, q := runnerSetup(t, 3)
	up := func(want ...int64) {
		t.Helper()
		if got, want := e.tend(t), strings.Trim(fmt.Sprint(want), "[]"); got != want {
			t.Fatalf("up: jobs %q, want %q", got, want)
		}
	}
	says := func(id int64, parts ...string) {
		t.Helper()
		j := e.job(t, id)
		for _, p := range parts {
			if j.Status != store.JobWaiting || !strings.Contains(j.Reason, p) {
				t.Fatalf("job %d %s: %q lacks %q", id, j.Status, j.Reason, p)
			}
		}
	}
	a := e.toQA(t, "store")
	e.settle(t, a, time.Minute)
	e.o.PlaceForPeople(ctx)
	up(a)
	says(a, "couldn't follow the testing steps", "needs card 1")

	// The next is tested although a's is up, which stays.
	b := e.toQA(t, "web")
	e.settle(t, b, time.Minute)
	if q.deploys != 2 || len(q.tested) != 2 {
		t.Fatalf("deploys %d, tested %d", q.deploys, len(q.tested))
	}
	up(a)
	e.o.PlaceForPeople(ctx)
	says(b, fmt.Sprintf("Job %d's change is on QA", a), "QA agent: needs card 2")
	if q.deploys != 2 {
		t.Fatalf("deployed without need: %d", q.deploys)
	}

	// a's expires: it is put back, and still says what the agent found.
	if err := e.st.EndDeployment(ctx, e.job(t, a).QADeployment, "it expired"); err != nil {
		t.Fatal(err)
	}
	says(a, "runs no more: it expired", "needs card 1")
	e.o.PlaceForPeople(ctx)
	e.o.PlaceForPeople(ctx)
	up(a)
	says(a, "left this change to a person", "Test it by the spec's testing steps", "QA agent: needs card 1")
	if q.deploys != 3 || len(q.tested) != 2 {
		t.Fatalf("deploys %d, tested %d", q.deploys, len(q.tested))
	}

	// A person asks for b, which then goes first.
	e.act(t, b, ActDeployTest, "")
	e.settle(t, b, time.Minute)
	up(b)
	says(b, "Test it by the spec's testing steps")
	e.o.PlaceForPeople(ctx)
	says(a, fmt.Sprintf("Job %d's change is on QA", b))
	e.act(t, b, ActAcceptTest, "")
	if j := e.settle(t, b, time.Minute); j.Status != store.JobDone {
		t.Fatalf("b: %s %q", j.Status, j.Reason)
	}

	// b is done: a's comes back and can be accepted.
	up()
	e.o.PlaceForPeople(ctx)
	up(a)
	e.act(t, a, ActAcceptTest, "")
	if j := e.settle(t, a, time.Minute); j.Status != store.JobDone || len(q.tested) != 2 {
		t.Fatalf("a: %s %q, tested %d", j.Status, j.Reason, len(q.tested))
	}
	up()
}

// Retry has the QA agent test again what is up, where it is.
func TestRetryOnKeptDeployment(t *testing.T) {
	ctx := context.Background()
	e, q := runnerSetup(t, 1)
	a := e.toQA(t, "store")
	e.settle(t, a, time.Minute)
	e.act(t, a, ActRetry, "")
	if j := e.settle(t, a, time.Minute); j.Status != store.JobDone || q.deploys != 1 || len(q.tested) != 2 {
		t.Fatalf("%s %q deploys %d tested %d", j.Status, j.Reason, q.deploys, len(q.tested))
	}
	e.o.PlaceForPeople(ctx)
	if got := e.tend(t); got != "" {
		t.Fatalf("still up: %s", got)
	}
}

// A full server is tried again after a while; a deployment that fails for
// another reason waits for a person and lets the next have the place.
func TestPlaceForPeopleNoRoom(t *testing.T) {
	ctx := context.Background()
	e, q := runnerSetup(t, 2)
	a, b := e.toQA(t, "store"), int64(0)
	e.settle(t, a, time.Minute)
	b = e.toQA(t, "web")
	e.settle(t, b, time.Minute)
	e.tend(t)
	fails := func(msg string) {
		t.Helper()
		if err := e.st.EndDeployment(ctx, e.job(t, a).QADeployment, "it expired"); err != nil {
			t.Fatal(err)
		}
		q.fail, q.error = true, msg
		e.o.PlaceForPeople(ctx)
		q.fail = false
		e.o.PlaceForPeople(ctx)
	}
	fails(store.NoRoom)
	if j := e.job(t, a); q.deploys != 3 || !strings.Contains(j.Reason, "no room") {
		t.Fatalf("deploys %d, %q", q.deploys, j.Reason)
	}
	*e.clock = time.Now().Add(NoRoomPause + time.Minute) // deployments finish by the real clock
	e.o.PlaceForPeople(ctx)
	if j := e.job(t, a); q.deploys != 4 || !strings.Contains(j.Reason, "Test it by") {
		t.Fatalf("deploys %d, %q", q.deploys, j.Reason)
	}
	fails("build failed")
	if j := e.job(t, a); !strings.Contains(j.Reason, "build failed") || !strings.Contains(j.Reason, "needs card 1") {
		t.Fatalf("%q", j.Reason)
	}
	if got := e.tend(t); got != fmt.Sprint(b) {
		t.Fatalf("up: %q, want job %d", got, b)
	}
}

// A change whose deployment keeps ending isn't built again and again.
func TestPlaceForPeopleGivesUp(t *testing.T) {
	ctx := context.Background()
	e, q := runnerSetup(t, 1)
	a := e.toQA(t, "store")
	e.settle(t, a, time.Minute)
	for range store.MaxKept + 2 {
		if err := e.st.EndDeployment(ctx, e.job(t, a).QADeployment, "it crashed"); err != nil {
			t.Fatal(err)
		}
		e.o.PlaceForPeople(ctx)
	}
	if j := e.job(t, a); q.deploys != store.MaxKept || !strings.Contains(j.Reason, "keeps ending (the last one: it crashed)") {
		t.Fatalf("deploys %d, %q", q.deploys, j.Reason)
	}
	e.act(t, a, ActDeployTest, "")
	if j := e.settle(t, a, time.Minute); q.deploys != store.MaxKept+1 || !strings.Contains(j.Reason, "Test it by") {
		t.Fatalf("deploys %d, %q", q.deploys, j.Reason)
	}
}
