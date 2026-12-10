package store

import (
	"context"
	"testing"

	"github.com/wigy/shipwerk/internal/checkpoint"
)

func TestCheckpoints(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	wigy, _ := s.ActorByName(ctx, "wigy")

	all, err := s.Checkpoints(ctx)
	if err != nil || len(all) != len(checkpoint.All) {
		t.Fatalf("%d checkpoints, %v", len(all), err)
	}
	for _, c := range all {
		if c.Mode != c.Default || c.UpdatedBy != "" {
			t.Errorf("%s: not at default: %+v", c.Key, c)
		}
	}
	if err := s.SetCheckpoint(ctx, "spec_approval", checkpoint.Auto, wigy.ID); err != nil {
		t.Fatal(err)
	}
	c, _ := s.Checkpoint(ctx, "spec_approval")
	if !c.IsAuto() || c.UpdatedBy != "wigy" {
		t.Fatalf("after set: %+v", c)
	}
	if err := s.SetCheckpoint(ctx, "spec_approval", "maybe", wigy.ID); err == nil {
		t.Fatal("invalid mode accepted")
	}
	if err := s.SetCheckpoint(ctx, "nope", checkpoint.Auto, wigy.ID); err != ErrNotFound {
		t.Fatalf("unknown checkpoint: %v", err)
	}
	if _, err := s.Checkpoint(ctx, "nope"); err != ErrNotFound {
		t.Fatalf("unknown checkpoint: %v", err)
	}
}

func TestCheckpointKeysUnique(t *testing.T) {
	seen := map[string]bool{}
	stages := map[string]bool{}
	for _, s := range checkpoint.Stages {
		stages[s] = true
	}
	for _, c := range checkpoint.All {
		if seen[c.Key] || !stages[c.Stage] || (c.Default != checkpoint.Human && c.Default != checkpoint.Auto) {
			t.Errorf("bad checkpoint %+v", c)
		}
		seen[c.Key] = true
	}
}
