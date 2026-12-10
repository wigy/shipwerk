package store

import (
	"context"
	"testing"
)

func TestOverviewCountsPerProject(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if _, err := s.db.Exec(`INSERT INTO projects (id, name, description, created_by) VALUES (2, 'Other', '', 1)`); err != nil {
		t.Fatal(err)
	}
	vision, _ := s.ContextByName(ctx, "vision")
	must(t, s.SaveDocument(ctx, 2, vision.ID, 1, "# Other"))
	for _, title := range []string{"M1", "M2"} {
		if _, err := s.CreateItem(ctx, Milestones, 1, title, 1); err != nil {
			t.Fatal(err)
		}
	}
	must(t, writeSpecs(t, s, "m", Spec{Title: "A", BodyMD: "a"}))
	planner, _ := s.Agent(ctx, "vision_to_plan")
	run, err := s.StartRun(ctx, 2, planner, 0, 1, "p")
	if err != nil {
		t.Fatal(err)
	}
	must(t, s.ApplyPlan(ctx, 2, run, planner.ActorID, Plan{
		Modules:   []Module{{Key: "a", Title: "A"}, {Key: "b", Title: "B"}},
		Questions: []Question{{Question: "Q?"}},
	}, "", 0, 0))
	if _, err := s.StartRun(ctx, 2, planner, 0, 1, "again"); err != nil {
		t.Fatal(err)
	}

	o, err := s.Overview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Projects) != 2 {
		t.Fatalf("%d projects", len(o.Projects))
	}
	byName := map[string]ProjectOverview{}
	for _, p := range o.Projects {
		byName[p.Name] = p
	}
	one, two := byName["Shipwerk"], byName["Other"]
	if one.Milestones["planned"] != 2 || one.WaitingSpecs != 1 || one.Modules["planned"] != 0 || one.RunningRuns != 0 || one.OpenQuestions != 0 {
		t.Errorf("project 1: %+v", one)
	}
	if !two.HasVision || two.Modules["planned"] != 2 || two.OpenQuestions != 1 || two.RunningRuns != 1 || len(two.Milestones) != 0 {
		t.Errorf("project 2: %+v", two)
	}
	for _, a := range o.Agents {
		if want := map[bool]int{true: 1}[a.Key == "vision_to_plan"]; len(a.Running) != want {
			t.Errorf("%s running %d", a.Key, len(a.Running))
		}
	}
	if len(o.Recent) != 3 || o.Recent[0].ProjectName != "Other" || o.Recent[0].Status != "running" {
		t.Errorf("recent: %+v", o.Recent)
	}
}
