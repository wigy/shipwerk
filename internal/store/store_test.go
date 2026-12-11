package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// open is a new database with the example project the tests are written
// against.
func open(t *testing.T) *Store {
	t.Helper()
	s := openEmpty(t)
	if err := s.SeedExample(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

func openEmpty(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestSeed(t *testing.T) {
	ctx := context.Background()
	s := openEmpty(t)
	if ps, err := s.Projects(ctx); err != nil || len(ps) != 0 {
		t.Fatalf("a new database has projects: %+v %v", ps, err)
	}
	if err := s.SeedExample(ctx); err != nil {
		t.Fatal(err)
	}

	a, err := s.ActorByName(ctx, "wigy")
	if err != nil || a.Kind != "human" {
		t.Fatalf("seed actor: %+v %v", a, err)
	}
	ps, err := s.Projects(ctx)
	if err != nil || len(ps) != 1 || ps[0].Name != "Shipwerk" {
		t.Fatalf("seed projects: %+v %v", ps, err)
	}
	c, err := s.ContextByName(ctx, "vision")
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.Document(ctx, ps[0].ID, c)
	if err != nil || d.BodyMD == "" || d.UpdatedBy != "wigy" {
		t.Fatalf("seed vision: %+v %v", d, err)
	}
	revs, err := s.Revisions(ctx, d.ID)
	if err != nil || len(revs) != 1 {
		t.Fatalf("seed revisions: %+v %v", revs, err)
	}
}

func TestSaveDocumentRecordsActorAndRevisions(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	a, _ := s.ActorByName(ctx, "wigy")
	c, _ := s.ContextByName(ctx, "vision")

	for _, body := range []string{"one\r\n", "one\n", "two"} { // middle save is a no-op
		if err := s.SaveDocument(ctx, 1, c.ID, a.ID, body); err != nil {
			t.Fatal(err)
		}
	}
	d, err := s.Document(ctx, 1, c)
	if err != nil || d.BodyMD != "two" || d.UpdatedBy != "wigy" {
		t.Fatalf("document: %+v %v", d, err)
	}
	// All saves fall within the window of the seed revision by the same actor.
	revs, _ := s.Revisions(ctx, d.ID)
	if len(revs) != 1 || revs[0].BodyMD != "two" || revs[0].Actor != "wigy" {
		t.Fatalf("revisions: %+v", revs)
	}
}

func TestRevisionWindow(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	wigy, _ := s.ActorByName(ctx, "wigy")
	c, _ := s.ContextByName(ctx, "vision")
	bot, err := s.ActorByName(ctx, "vision-to-plan")
	if err != nil || bot.Kind != "agent" {
		t.Fatalf("agent actor: %+v %v", bot, err)
	}
	count := func() int {
		d, _ := s.Document(ctx, 1, c)
		revs, _ := s.Revisions(ctx, d.ID)
		return len(revs)
	}
	save := func(actor int64, body string) {
		t.Helper()
		if err := s.SaveDocument(ctx, 1, c.ID, actor, body); err != nil {
			t.Fatal(err)
		}
	}

	save(wigy.ID, "a") // merges into the seed revision
	if n := count(); n != 1 {
		t.Fatalf("same actor in window: want 1 revision, got %d", n)
	}
	save(bot.ID, "b") // another actor starts a new revision
	if n := count(); n != 2 {
		t.Fatalf("other actor: want 2 revisions, got %d", n)
	}
	save(wigy.ID, "c")
	if n := count(); n != 3 {
		t.Fatalf("actor switches back: want 3 revisions, got %d", n)
	}
	if _, err := s.db.Exec(`UPDATE document_revisions SET created_at = '2000-01-01T00:00:00.000Z'`); err != nil {
		t.Fatal(err)
	}
	save(wigy.ID, "d") // window expired
	if n := count(); n != 4 {
		t.Fatalf("expired window: want 4 revisions, got %d", n)
	}
}

func TestReopenDoesNotReseed(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	for range 2 {
		s, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
}

func TestAgents(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	wigy, _ := s.ActorByName(ctx, "wigy")

	g, err := s.Agent(ctx, "vision_to_plan")
	if err != nil || g.Provider != "local-dev" || g.SystemPrompt == "" || g.UpdatedBy != "" {
		t.Fatalf("seed agent: %+v %v", g, err)
	}
	if err := s.UpdateAgent(ctx, g.Key, "local-dev", "m", "p", 3, wigy.ID); err != nil {
		t.Fatal(err)
	}
	g, _ = s.Agent(ctx, g.Key)
	if g.Model != "m" || g.SystemPrompt != "p" || g.MaxParallel != 3 || g.UpdatedBy != "wigy" {
		t.Fatalf("updated agent: %+v", g)
	}
	if err := s.UpdateAgent(ctx, "nope", "x", "m", "p", 1, wigy.ID); err != ErrNotFound {
		t.Fatalf("missing agent: %v", err)
	}
	for _, n := range []int{0, MaxParallelLimit + 1} {
		if err := s.UpdateAgent(ctx, g.Key, "local-dev", "m", "p", n, wigy.ID); err == nil {
			t.Errorf("max parallel %d accepted", n)
		}
	}
	for key, kind := range map[string]string{"vision_to_plan": AgentPrompt, "module_to_specs": AgentWorkspace,
		"coder": AgentWorkspace, "reviewer": AgentWorkspace} {
		g, err := s.Agent(ctx, key)
		if err != nil || g.Kind != kind || g.MaxParallel < 1 {
			t.Errorf("agent %s: %+v %v", key, g, err)
		}
	}
}

func TestAgentParallelLimit(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	wigy, _ := s.ActorByName(ctx, "wigy")
	if _, err := s.db.Exec(`INSERT INTO projects (id, name, created_by) VALUES (2, 'Other', ?), (3, 'Third', ?)`, wigy.ID, wigy.ID); err != nil {
		t.Fatal(err)
	}
	g, _ := s.Agent(ctx, "vision_to_plan")
	if _, err := s.StartRun(ctx, 1, g, 0, wigy.ID, "p"); err != nil {
		t.Fatal(err)
	}
	// Default limit 1 applies across projects.
	_, err := s.StartRun(ctx, 2, g, 0, wigy.ID, "p")
	var busy AgentBusyError
	if !errors.As(err, &busy) || busy.Running != 1 || busy.Max != 1 {
		t.Fatalf("expected busy, got %v", err)
	}
	if err := s.UpdateAgent(ctx, g.Key, g.Provider, g.Model, g.SystemPrompt, 2, wigy.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartRun(ctx, 2, g, 0, wigy.ID, "p"); err != nil {
		t.Fatalf("second slot: %v", err)
	}
	if _, err := s.StartRun(ctx, 3, g, 0, wigy.ID, "p"); !errors.As(err, &busy) {
		t.Fatalf("third run with limit 2: %v", err)
	}
}
