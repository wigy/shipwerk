package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestPrerequisites(t *testing.T) {
	rels := []Relation{
		{From: "game", To: "core", Kind: "depends_on"},
		{From: "game", To: "audio", Kind: "uses"},
		{From: "core", To: "parts", Kind: "contains"}, // doesn't order
		{From: "x", To: "y", Kind: "uses"},            // a cycle: ignored
		{From: "y", To: "x", Kind: "depends_on"},
	}
	pre := Prerequisites(rels)
	if got := pre["game"]; !slices.Equal(got, []string{"core", "audio"}) {
		t.Errorf("game waits for %v", got)
	}
	if len(pre["core"]) != 0 || len(pre["x"]) != 0 || len(pre["y"]) != 0 {
		t.Errorf("%v", pre)
	}
	got := OrderByPrerequisites([]string{"game", "x", "audio", "core", "y"}, rels)
	if strings.Join(got, ",") != "core,audio,game,x,y" {
		t.Errorf("order %v", got)
	}
}

// A module's specs start once the modules it builds on have none left to
// build, and a spec once the specs it names are merged; a spec there that
// waits for this module's own doesn't hold it back.
func TestWaitsFor(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	planner, _ := s.Agent(ctx, "vision_to_plan")
	run, _ := s.StartRun(ctx, 1, planner, 0, 1, "p")
	must(t, s.ApplyPlan(ctx, 1, run, planner.ActorID, Plan{
		Modules:   []Module{{Key: "core", Title: "Core"}, {Key: "game", Title: "Game"}, {Key: "audio", Title: "Audio"}},
		Relations: []Relation{{From: "game", To: "core", Kind: "depends_on"}},
	}, "", 0, 0))
	// Specs written for the plan's modules, as the spec writer stores them.
	writeSpecs := func(t *testing.T, s *Store, key string, specs ...Spec) error {
		mods, _ := s.Modules(ctx, 1)
		i := slices.IndexFunc(mods, func(m Module) bool { return m.Key == key })
		agent, _ := s.Agent(ctx, "module_to_specs")
		run, err := s.StartRun(ctx, 1, agent, mods[i].ID, agent.ActorID, "p")
		if err != nil {
			return err
		}
		return s.ApplySpecs(ctx, 1, run, agent.ActorID, mods[i], specs, nil, "r", 0, 0)
	}
	must(t, writeSpecs(t, s, "core", Spec{Title: "Skeleton", BodyMD: "x"}))
	must(t, writeSpecs(t, s, "game", Spec{Title: "Loop", BodyMD: "x"}))
	byTitle := func(title string) Spec {
		all, _ := s.Specs(ctx, 1)
		for _, sp := range all {
			if sp.Title == title {
				return sp
			}
		}
		t.Fatalf("no spec %q", title)
		return Spec{}
	}
	skeleton := byTitle("Skeleton")
	must(t, writeSpecs(t, s, "audio", Spec{Title: "Sounds", BodyMD: "x", DependsOn: []int64{skeleton.ID, 99999}}))
	for _, title := range []string{"Skeleton", "Loop", "Sounds"} {
		must(t, s.DecideSpec(ctx, 1, byTitle(title).ID, SpecApprove, "", 0, 1))
	}
	next := func() string {
		sps, err := s.NextSpecs(ctx)
		must(t, err)
		var out []string
		for _, sp := range sps {
			out = append(out, sp.Title)
		}
		return strings.Join(out, ",")
	}
	if got := next(); got != "Skeleton" {
		t.Fatalf("next: %s", got)
	}
	if why, _ := s.WaitsFor(ctx, byTitle("Loop")); !strings.Contains(why, `module Core`) || !strings.Contains(why, `"Skeleton"`) {
		t.Errorf("loop: %q", why)
	}
	if why, _ := s.WaitsFor(ctx, byTitle("Sounds")); !strings.Contains(why, `spec "Skeleton" (core)`) {
		t.Errorf("sounds: %q", why)
	}
	if deps, _ := s.SpecDependencies(ctx, 1, byTitle("Sounds").ID); len(deps) != 1 || deps[0].ID != skeleton.ID {
		t.Errorf("dependencies %+v", deps) // the unknown id is dropped
	}
	must(t, s.DecideSpec(ctx, 1, skeleton.ID, SpecImplemented, "", 0, 1))
	if got := next(); got != "Sounds,Loop" {
		t.Fatalf("after the skeleton: %s", got)
	}

	// Core gets a spec that builds on Game's loop: Game doesn't wait for it.
	must(t, writeSpecs(t, s, "core", Spec{Title: "Hooks", BodyMD: "x", DependsOn: []int64{byTitle("Loop").ID}}))
	must(t, s.DecideSpec(ctx, 1, byTitle("Hooks").ID, SpecApprove, "", 0, 1))
	if why, _ := s.WaitsFor(ctx, byTitle("Loop")); why != "" {
		t.Errorf("loop waits for a spec that waits for it: %q", why)
	}
	if got := next(); got != "Sounds,Loop" {
		t.Fatalf("with hooks: %s", got)
	}

	// Core's Hooks is needed by Audio's Echo, so it doesn't wait for Audio.
	must(t, s.DecideSpec(ctx, 1, byTitle("Loop").ID, SpecImplemented, "", 0, 1))
	run, _ = s.StartRun(ctx, 1, planner, 0, 1, "p")
	must(t, s.ApplyPlan(ctx, 1, run, planner.ActorID, Plan{
		Modules:   []Module{{Key: "core", Title: "Core"}, {Key: "game", Title: "Game"}, {Key: "audio", Title: "Audio"}},
		Relations: []Relation{{From: "game", To: "core", Kind: "depends_on"}, {From: "core", To: "audio", Kind: "uses"}},
	}, "", 0, 0))
	if why, _ := s.WaitsFor(ctx, byTitle("Hooks")); !strings.Contains(why, "module Audio") {
		t.Fatalf("hooks before anyone needs it: %q", why)
	}
	must(t, writeSpecs(t, s, "audio", Spec{Title: "Echo", BodyMD: "x", DependsOn: []int64{byTitle("Hooks").ID}}))
	if why, _ := s.WaitsFor(ctx, byTitle("Hooks")); why != "" {
		t.Errorf("hooks, needed by echo, waits: %q", why)
	}
}

// With Jobs at a time reached, nothing more starts on its own.
func TestMaxJobs(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if n, err := s.MaxJobs(ctx, 1); err != nil || n != 1 {
		t.Fatalf("default %d %v", n, err)
	}
	must(t, writeSpecs(t, s, "a", Spec{Title: "A1", BodyMD: "x"}))
	must(t, writeSpecs(t, s, "b", Spec{Title: "B1", BodyMD: "x"}))
	all, _ := s.Specs(ctx, 1)
	for _, sp := range all {
		must(t, s.DecideSpec(ctx, 1, sp.ID, SpecApprove, "", 0, 1))
	}
	a1, b1 := all[0], all[1]
	if a1.Title != "A1" {
		a1, b1 = b1, a1
	}
	if why, _ := s.WaitsFor(ctx, b1); why != "" {
		t.Fatalf("nothing active, yet: %q", why)
	}
	job, err := s.CreateJob(ctx, 1, a1.ID, 1, 1)
	must(t, err)
	if why, _ := s.WaitsFor(ctx, b1); !strings.Contains(why, "one spec at a time") || !strings.Contains(why, fmt.Sprintf("job %d is queued", job)) {
		t.Errorf("with one active: %q", why)
	}
	must(t, s.SetMaxJobs(ctx, 1, 2))
	if why, _ := s.WaitsFor(ctx, b1); why != "" {
		t.Errorf("with room for two: %q", why)
	}
	must(t, s.SetMaxJobs(ctx, 1, 1))
	// A job waiting for a person leaves its place, until too many do.
	if _, err := s.db.Exec(`UPDATE jobs SET status = 'waiting', reason = ? WHERE id = ?`, "Accept the change or send it back.\nMore.", job); err != nil {
		t.Fatal(err)
	}
	if why, _ := s.WaitsFor(ctx, b1); why != "" {
		t.Errorf("with one waiting: %q", why)
	}
	for i := 1; i < MaxWaitingJobs; i++ {
		if _, err := s.db.Exec(`INSERT INTO jobs (project_id, spec_id, module_key, created_by, status)
			SELECT project_id, spec_id, 'w' || ?, created_by, 'waiting' FROM jobs WHERE id = ?`, i, job); err != nil {
			t.Fatal(err)
		}
	}
	if why, _ := s.WaitsFor(ctx, b1); !strings.HasPrefix(why, "Waits for a person: 5 jobs wait") || !strings.Contains(why, fmt.Sprintf("job %d waits for a person: Accept the change or send it back;", job)) {
		t.Errorf("with five waiting: %q", why)
	}
	must(t, s.SetMaxJobs(ctx, 1, 0))
	if err := s.SetMaxJobs(ctx, 1, MaxJobsLimit+1); err == nil {
		t.Error("too many accepted")
	}
}
