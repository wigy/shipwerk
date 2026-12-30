package deploy

import (
	"context"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

func TestGone(t *testing.T) {
	ctx := context.Background()
	f := newFakeRunner(t)
	e := setup(t, "exit 1")
	e.runnerTarget(t, f.URL)
	add := func(runner string) store.Deployment {
		t.Helper()
		id, err := e.st.StartDeployment(ctx, store.Deployment{ProjectID: 1, Env: store.EnvQA, Repository: "app", Commit: e.head}, 1)
		if err != nil {
			t.Fatal(err)
		}
		if runner != "" {
			f.status[runner] = "running"
			if err := e.st.SetDeploymentRunner(ctx, id, f.URL, runner); err != nil {
				t.Fatal(err)
			}
		}
		e.st.FinishDeployment(ctx, id, "")
		d, err := e.st.Deployment(ctx, 1, id)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	d := add("r1")
	if why := e.d.Gone(ctx, d); why != "" {
		t.Errorf("running: %q", why)
	}
	f.status["r1"] = "stopped"
	if why := e.d.Gone(ctx, d); why == "" {
		t.Error("stopped on the runner, not noticed")
	}
	if d, _ = e.st.Deployment(ctx, 1, d.ID); d.Ended == "" {
		t.Error("not recorded")
	}
	// A server of our own runs the latest deployment.
	a := add("")
	if why := e.d.Gone(ctx, a); why != "" {
		t.Errorf("the latest: %q", why)
	}
	add("")
	if why := e.d.Gone(ctx, a); why == "" {
		t.Error("replaced, not noticed")
	}
}
