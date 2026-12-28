package web

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/specwriter"
)

// Make Specs for All runs the spec writer on every module that isn't
// complete and has no specs, one after another (max_parallel is 1).
func TestMakeAllSpecs(t *testing.T) {
	e := newEnv(t, Options{SpecRunner: specAgent(`{"questions":[{"question":"Which format?"}]}`)})
	e.srv.specQueue.wait = 10 * time.Millisecond
	ctx := t.Context()
	if p := get(t, e.ts.URL+"/projects/1/planning"); strings.Contains(p, "Make Specs for All") {
		t.Error("offered without a plan")
	}
	e.plan(t, "a", "b", "c", "d")
	e.specs(t, "c", "Has one")
	mods, _ := e.st.Modules(ctx, 1)
	for _, m := range mods {
		if m.Key == "b" {
			if err := e.st.SetModuleStatus(ctx, 1, m.ID, "complete", e.actor.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	p := get(t, e.ts.URL+"/projects/1/planning")
	if !strings.Contains(p, "Make Specs for All (2)") || strings.Count(p, ">Make Specs</button>") != 2 || strings.Count(p, ">Make More Specs</button>") != 1 || strings.Contains(p, "Implement") {
		t.Errorf("planning page: want Make Specs for All (2) Make Specs on a and d, and Make More Specs on c")
	}
	if res, body := e.post(t, "/projects/1/planning/specs", nil); res.StatusCode != 303 {
		t.Fatalf("make all: %d %s", res.StatusCode, body)
	}
	for i := 0; len(e.srv.specQueue.Queued(1)) > 0 || i == 0; i++ {
		if i > 500 {
			t.Fatal("the queue didn't drain")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var got []string
	for range 500 {
		active, _ := e.st.ActiveRuns(ctx, 1)
		if len(active) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	runs, _ := e.st.Runs(ctx, 1, 20)
	for _, r := range runs {
		if r.AgentKey == specwriter.AgentKey && r.Status == "done" && r.StartedBy == "wigy" && r.Request != "p" { // not the helper's
			got = append(got, r.ModuleKey)
		}
	}
	slices.Sort(got)
	if strings.Join(got, ",") != "a,d" {
		t.Errorf("spec runs for %v, want a and d", got)
	}
}

// With nothing to make specs for, the button says so and doesn't look busy.
func TestMakeAllSpecsNothingToDo(t *testing.T) {
	e := newEnv(t, Options{})
	e.plan(t, "a")
	mods, _ := e.st.Modules(t.Context(), 1)
	if err := e.st.SetModuleStatus(t.Context(), 1, mods[0].ID, "complete", e.actor.ID); err != nil {
		t.Fatal(err)
	}
	p := get(t, e.ts.URL+"/projects/1/planning")
	if !strings.Contains(p, "No modules need specs") || !strings.Contains(p, `class="secondary unavailable" disabled`) || strings.Contains(p, "Make Specs for All") {
		t.Error("planning page: want a disabled button that says no modules need specs")
	}
}
