package store

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"testing"
)

// migratedFrom26 opens a database made by migrations 0001-0026 (which
// seeded the example project), after change ran on it.
func migratedFrom26(t *testing.T, change string) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	names, _ := fs.Glob(migrationsFS, "migrations/*.sql")
	sort.Strings(names)
	const before = 26
	for _, name := range names[:before] {
		body, _ := migrationsFS.ReadFile(name)
		if _, err := db.Exec(string(body)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d;\n%s", before, change)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestExampleProjectRemovedWhenUnused(t *testing.T) {
	ctx := context.Background()
	// Untouched, apart from its repository's agent checkout: removed.
	s := migratedFrom26(t, `UPDATE repositories SET local_path = '/data/repos/shipwerk'`)
	if ps, _ := s.Projects(ctx); len(ps) != 0 {
		t.Fatalf("the unused example project is still there: %+v", ps)
	}
	var n int
	s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM documents) + (SELECT COUNT(*) FROM document_revisions) +
		(SELECT COUNT(*) FROM milestones) + (SELECT COUNT(*) FROM decisions) + (SELECT COUNT(*) FROM repositories)`).Scan(&n)
	if n != 0 {
		t.Errorf("%d rows of it left", n)
	}
	if a, err := s.ActorByName(ctx, "wigy"); err != nil || a.ID == 0 {
		t.Error("the default actor went too")
	}

	// Used in any way: kept.
	for name, change := range map[string]string{
		"vision edited":     `UPDATE documents SET body_md = 'mine', updated_at = '2030-01-01T00:00:00.000Z'`,
		"a decision edited": `UPDATE decisions SET status = 'accepted', updated_at = '2030-01-01T00:00:00.000Z' WHERE id = 1`,
		"a milestone added": `INSERT INTO milestones (project_id, position, title, created_by, updated_by) VALUES (1, 9, 'M', 1, 1)`,
		"a project setting": `INSERT INTO project_checkpoint_overrides (project_id, checkpoint_key, mode, actor_id) VALUES (1, 'merge_pr', 'auto', 1)`,
		"a module":          `INSERT INTO modules (project_id, key, title, created_by, updated_by) VALUES (1, 'core', 'Core', 1, 1)`,
		"renamed":           `UPDATE projects SET name = 'Mine'`,
	} {
		s := migratedFrom26(t, change)
		if ps, _ := s.Projects(ctx); len(ps) != 1 {
			t.Errorf("%s: the project was removed", name)
		}
	}
}

func TestCreateProject(t *testing.T) {
	ctx := context.Background()
	s := openEmpty(t)
	a, _ := s.ActorByName(ctx, "wigy")
	id, err := s.CreateProject(ctx, "  Webshop ", "Sells things", a.ID)
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Project(ctx, id)
	if err != nil || p.Name != "Webshop" || p.Description != "Sells things" {
		t.Fatalf("%+v %v", p, err)
	}
	c, _ := s.ContextByName(ctx, "vision")
	if d, err := s.Document(ctx, id, c); err != nil || d.BodyMD != "" {
		t.Fatalf("vision: %+v %v", d, err)
	}
	for _, bad := range []string{"", "webshop", "two\nlines"} {
		if _, err := s.CreateProject(ctx, bad, "", a.ID); !isValidation(err) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func isValidation(err error) bool {
	_, ok := err.(ValidationError)
	return ok
}
