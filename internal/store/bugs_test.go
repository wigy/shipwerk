package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCreateBug(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	actor, err := s.ActorByName(ctx, "wigy")
	if err != nil {
		t.Fatal(err)
	}
	feature, err := s.CreateWorkItem(ctx, WorkItem{ProjectID: 1, Type: WorkFeature, Title: "Export"}, "specs", actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.CreateBug(ctx, 1, "  Crash on save ", "1. Save\r\n2. Crash\n", actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.WorkItem(ctx, 1, id)
	if err != nil {
		t.Fatal(err)
	}
	if b.Type != WorkBug || b.State != WorkNew || b.Title != "Crash on save" || b.DescriptionMD != "1. Save\n2. Crash" ||
		b.CreatedBy != actor.Name || b.ProjectID != 1 || b.CreatedAt == "" {
		t.Fatalf("%+v", b)
	}
	// Existing feature items are unaffected.
	if f, err := s.WorkItem(ctx, 1, feature); err != nil || f.Type != WorkFeature || f.Title != "Export" || f.State != WorkNew {
		t.Fatalf("%+v %v", f, err)
	}
}

func TestCreateBugValidation(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	actor, _ := s.ActorByName(ctx, "wigy")
	for name, c := range map[string][2]string{
		"no title":       {" ", "text"},
		"no description": {"Title", " \n"},
		"long title":     {strings.Repeat("x", MaxBugTitle+1), "text"},
	} {
		_, err := s.CreateBug(ctx, 1, c[0], c[1], actor.ID)
		var v ValidationError
		if !errors.As(err, &v) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.CreateBug(ctx, 1, strings.Repeat("ä", MaxBugTitle), "text", actor.ID); err != nil {
		t.Errorf("200 characters: %v", err)
	}
	items, _ := s.WorkItems(ctx, 1, WorkFilter{})
	if len(items) != 1 {
		t.Errorf("%d items", len(items))
	}
}
