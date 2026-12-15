package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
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

// The review checkpoint has its own modes; others keep human and auto.
func TestReviewCheckpointModes(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if c, _ := s.Checkpoint(ctx, "review"); c.Mode != checkpoint.ReviewAgent {
		t.Fatalf("default review mode %q", c.Mode)
	}
	for _, mode := range []string{checkpoint.ReviewHuman, checkpoint.ReviewNone, checkpoint.ReviewAgent} {
		if err := s.SetCheckpoint(ctx, "review", mode, 1); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if err := s.SetProjectCheckpoint(ctx, 1, "review", mode, 1); err != nil {
			t.Fatalf("project %s: %v", mode, err)
		}
	}
	var invalid ValidationError
	if err := s.SetCheckpoint(ctx, "review", checkpoint.Auto, 1); !errors.As(err, &invalid) {
		t.Errorf("auto accepted for review: %v", err)
	}
	if err := s.SetCheckpoint(ctx, "merge_pr", checkpoint.ReviewNone, 1); !errors.As(err, &invalid) {
		t.Errorf("none accepted for merge: %v", err)
	}
}

func TestCheckpointKeysUnique(t *testing.T) {
	seen := map[string]bool{}
	stages := map[string]bool{}
	for _, s := range checkpoint.Stages {
		stages[s] = true
	}
	for _, c := range checkpoint.All {
		if seen[c.Key] || !stages[c.Stage] || !c.Allows(c.Default) {
			t.Errorf("bad checkpoint %+v", c)
		}
		seen[c.Key] = true
		for _, m := range c.WarnModes() {
			if c.Warning != "" && !c.Allows(m) {
				t.Errorf("%s warns on unknown mode %q", c.Key, m)
			}
		}
	}
}

// addProject adds a second project and returns its id.
func addProject(t *testing.T, s *Store) int64 {
	t.Helper()
	res, err := s.db.Exec(`INSERT INTO projects (name, description, created_by) VALUES ('Other', '', 1)`)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestProjectCheckpointResolver(t *testing.T) {
	const h, a = checkpoint.Human, checkpoint.Auto
	// spec_approval defaults to human. Each step is "global", "set" or "clear".
	type step struct{ op, mode string }
	for _, tc := range []struct {
		name         string
		steps        []step
		mode, global string
		overridden   bool
	}{
		{"inherit", nil, h, h, false},
		{"inherit a changed default", []step{{"global", a}}, a, a, false},
		{"override", []step{{"set", a}}, a, h, true},
		{"override keeps over a changed default", []step{{"set", h}, {"global", a}}, h, a, true},
		{"override equal to default, then default changed", []step{{"global", a}, {"set", a}, {"global", h}}, a, h, true},
		{"clear", []step{{"set", a}, {"clear", ""}}, h, h, false},
		{"clear inherits the current default", []step{{"set", h}, {"global", a}, {"clear", ""}}, a, a, false},
		{"clear without override", []step{{"clear", ""}}, h, h, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := open(t)
			wigy, _ := s.ActorByName(ctx, "wigy")
			for _, st := range tc.steps {
				var err error
				switch st.op {
				case "global":
					err = s.SetCheckpoint(ctx, "spec_approval", st.mode, wigy.ID)
				case "set":
					err = s.SetProjectCheckpoint(ctx, 1, "spec_approval", st.mode, wigy.ID)
				case "clear":
					err = s.ClearProjectCheckpoint(ctx, 1, "spec_approval")
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			c, err := s.ProjectCheckpoint(ctx, 1, "spec_approval")
			if err != nil {
				t.Fatal(err)
			}
			if c.Mode != tc.mode || c.GlobalMode != tc.global || c.Overridden != tc.overridden || c.IsAuto() != (tc.mode == a) {
				t.Fatalf("%+v", c)
			}
			if c.Overridden != (c.UpdatedBy == "wigy" && c.UpdatedAt != "") {
				t.Fatalf("attribution: %+v", c)
			}
		})
	}
}

func TestProjectCheckpointOverrides(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	wigy, _ := s.ActorByName(ctx, "wigy")
	writer, _ := s.Agent(ctx, "module_to_specs")
	other := addProject(t, s)

	// Without overrides a project gets exactly the global settings.
	if err := s.SetCheckpoint(ctx, "open_pr", checkpoint.Human, wigy.ID); err != nil {
		t.Fatal(err)
	}
	check := func(projectID int64, overrides map[string]string) {
		t.Helper()
		global, err := s.Checkpoints(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.ProjectCheckpoints(ctx, projectID)
		if err != nil || len(got) != len(global) {
			t.Fatalf("%d checkpoints, %v", len(got), err)
		}
		for i, g := range global {
			want, overridden := overrides[g.Key]
			if !overridden {
				want = g.Mode
			}
			if c := got[i]; c.Key != g.Key || c.Mode != want || c.GlobalMode != g.Mode || c.Overridden != overridden {
				t.Errorf("project %d, %s: %+v", projectID, g.Key, c)
			}
		}
	}
	check(1, nil)
	check(other, nil)

	// One override changes one checkpoint of one project; setting it again
	// updates the row.
	for _, mode := range []string{checkpoint.Human, checkpoint.Auto} {
		if err := s.SetProjectCheckpoint(ctx, other, "merge_pr", mode, wigy.ID); err != nil {
			t.Fatal(err)
		}
	}
	check(1, nil)
	check(other, map[string]string{"merge_pr": checkpoint.Auto})
	if err := s.SetProjectCheckpoint(ctx, other, "merge_pr", checkpoint.Human, writer.ActorID); err != nil {
		t.Fatal(err)
	}
	list, err := s.ProjectCheckpointOverrides(ctx, other)
	if err != nil || len(list) != 1 || list[0].Key != "merge_pr" || list[0].Mode != checkpoint.Human ||
		list[0].UpdatedBy != "spec-writer" || list[0].UpdatedAt == "" {
		t.Fatalf("overrides %+v, %v", list, err)
	}

	// Invalid input stores nothing.
	if err := s.SetProjectCheckpoint(ctx, 1, "merge_pr", "maybe", wigy.ID); err == nil {
		t.Fatal("invalid mode accepted")
	}
	if err := s.SetProjectCheckpoint(ctx, 1, "nope", checkpoint.Auto, wigy.ID); err != ErrNotFound {
		t.Fatalf("unknown checkpoint: %v", err)
	}
	if err := s.SetProjectCheckpoint(ctx, 999, "merge_pr", checkpoint.Auto, wigy.ID); err != ErrNotFound {
		t.Fatalf("unknown project: %v", err)
	}
	if err := s.ClearProjectCheckpoint(ctx, 1, "nope"); err != ErrNotFound {
		t.Fatalf("clearing unknown checkpoint: %v", err)
	}
	if _, err := s.ProjectCheckpoint(ctx, 1, "nope"); err != ErrNotFound {
		t.Fatalf("resolving unknown checkpoint: %v", err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM project_checkpoint_overrides`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d rows, %v", n, err)
	}

	// Overrides go with their project.
	if _, err := s.db.Exec(`DELETE FROM projects WHERE id = ?`, other); err != nil {
		t.Fatal(err)
	}
	if list, err := s.ProjectCheckpointOverrides(ctx, other); err != nil || len(list) != 0 {
		t.Fatalf("overrides left: %+v, %v", list, err)
	}
}

func TestProjectCheckpointMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")

	// A database from before the overrides, with a chosen global mode.
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	const before = 17
	for _, name := range names[:before] {
		body, err := migrationsFS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(body)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d;
		INSERT INTO checkpoint_modes (key, mode, updated_by) SELECT 'merge_pr', 'auto', id FROM actors WHERE name = 'wigy'`, before)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	all, err := s.ProjectCheckpoints(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range all {
		want := c.Default
		if c.Key == "merge_pr" {
			want = checkpoint.Auto
		}
		if c.Mode != want || c.Overridden {
			t.Errorf("after migrating: %+v", c)
		}
	}
}
