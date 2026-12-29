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
	check("waiting", "<span>Needs you: ", 0)
	step := func(end store.StepEnd) {
		t.Helper()
		if _, err := e.st.EndStep(ctx, j.ID, e.actor.ID, end); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.st.ResumeJob(ctx, 1, j.ID, e.actor.ID, "", nil, "again"); err != nil {
		t.Fatal(err)
	}
	check("tested on the server", `<span class="tip"><span>Job 1</span>`, 1)
	e.st.BeginStep(ctx, j.ID)
	check("running", "<span>Being tested</span>", 1)
	step(store.StepEnd{Status: store.JobQueued, Stage: store.StageImplement, Kind: "back"})
	check("queued", "<span>Waiting for its turn</span>", 0)
	e.st.BeginStep(ctx, j.ID)
	step(store.StepEnd{Status: store.JobDone, Stage: store.StageDone, Kind: "done"})
	if p := get(t, e.ts.URL+"/"); strings.Contains(p, "boat") {
		t.Error("boats without active jobs")
	}
}

// Agents also work outside jobs: planning shows on the project's card, its
// board and its summary; a job's own agents show only as the job.
func TestPagesShowAgentsAtWork(t *testing.T) {
	e := newEnv(t, Options{})
	ctx := t.Context()
	pages := []string{"/", "/projects/1", "/projects/1/summary"}
	check := func(when, text string, robots int) {
		t.Helper()
		for _, u := range pages {
			p := get(t, e.ts.URL+u)
			if !strings.Contains(p, text) || strings.Count(p, `class="agent"`) != robots {
				t.Errorf("%s, %s: want %q and %d robots\n%s", when, u, text, robots, p)
			}
		}
	}
	start := func(key string) int64 {
		t.Helper()
		agent, err := e.st.Agent(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		id, err := e.st.StartRun(ctx, 1, agent, 0, e.actor.ID, "p")
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	check("idle", "", 0)
	start("coder")
	check("coding", "", 0)
	start("vision_to_plan")
	check("planning", "<span>Planning</span> <span>Agent: Vision to plan</span>", 1)
	start("module_to_specs")
	check("planning and specs", "<span>Writing specs</span>", 2)
}
