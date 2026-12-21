package web

import (
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

func TestProjectsShowJobs(t *testing.T) {
	e, j := qaJob(t) // waits for a person's test
	ctx := t.Context()
	check := func(when, text string, working int) {
		t.Helper()
		p := get(t, e.ts.URL+"/")
		if !strings.Contains(p, text) || strings.Count(p, `class="boat sailing"`) != working {
			t.Errorf("%s: want %q and %d rocking boats\n%s", when, text, working, p)
		}
	}
	check("waiting", `1 job: <span class="needs-you">1 needs you</span>`, 0)
	step := func(end store.StepEnd) {
		t.Helper()
		if _, err := e.st.EndStep(ctx, j.ID, e.actor.ID, end); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.st.ResumeJob(ctx, 1, j.ID, e.actor.ID, "", nil, "again"); err != nil {
		t.Fatal(err)
	}
	check("tested on the server", "1 job: <span>1 working</span>", 1)
	e.st.BeginStep(ctx, j.ID)
	check("running", "1 job: <span>1 working</span>", 1)
	step(store.StepEnd{Status: store.JobQueued, Stage: store.StageImplement, Kind: "back"})
	check("queued", "1 job: <span>1 in line</span>", 0)
	e.st.BeginStep(ctx, j.ID)
	step(store.StepEnd{Status: store.JobDone, Stage: store.StageDone, Kind: "done"})
	if p := get(t, e.ts.URL+"/"); strings.Contains(p, "boat") {
		t.Error("boats without active jobs")
	}
}
