package store

import (
	"context"
	"testing"
)

func TestSeededMilestonesAndDecisions(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	ms, err := s.Items(ctx, Milestones, 1)
	if err != nil || len(ms) != 2 || ms[0].Status != "done" || ms[1].Status != "in_progress" || ms[0].CreatedBy != "wigy" {
		t.Fatalf("milestones: %+v %v", ms, err)
	}
	ds, err := s.Items(ctx, Decisions, 1)
	if err != nil || len(ds) != 6 || ds[0].Title != "Written in Go" || ds[0].Status != "accepted" {
		t.Fatalf("decisions: %+v %v", ds, err)
	}
}

func TestItemLifecycle(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	wigy, _ := s.ActorByName(ctx, "wigy")
	bot, _ := s.ActorByName(ctx, "vision-to-plan")

	id, err := s.CreateItem(ctx, Milestones, 1, "Specs", wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	it, err := s.Item(ctx, Milestones, 1, id)
	if err != nil || it.Position != 3 || it.Status != "planned" {
		t.Fatalf("created: %+v %v", it, err)
	}
	if err := s.UpdateItem(ctx, Milestones, 1, id, "Specs v2", "in_progress", "body", wigy.ID); err != nil {
		t.Fatal(err)
	}
	// An unchanged save by someone else doesn't change attribution.
	if err := s.UpdateItem(ctx, Milestones, 1, id, "Specs v2", "in_progress", "body", bot.ID); err != nil {
		t.Fatal(err)
	}
	it, _ = s.Item(ctx, Milestones, 1, id)
	if it.Title != "Specs v2" || it.BodyMD != "body" || it.UpdatedBy != "wigy" {
		t.Fatalf("updated: %+v", it)
	}
	if err := s.UpdateItem(ctx, Milestones, 1, id, "x", "accepted", "", wigy.ID); err == nil {
		t.Fatal("decision status accepted for a milestone")
	}
	if err := s.UpdateItem(ctx, Milestones, 2, id, "x", "done", "", wigy.ID); err != ErrNotFound {
		t.Fatalf("other project: %v", err)
	}
	if _, err := s.Item(ctx, Decisions, 1, id+100); err != ErrNotFound {
		t.Fatalf("missing: %v", err)
	}
	if err := s.DeleteItem(ctx, Milestones, 1, id); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteItem(ctx, Milestones, 1, id); err != ErrNotFound {
		t.Fatalf("double delete: %v", err)
	}
}
