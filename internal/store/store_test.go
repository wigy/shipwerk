package store

import (
	"context"
	"path/filepath"
	"testing"
)

func open(t *testing.T) *Store {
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
	s := open(t)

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
	if err := s.UpdateAgent(ctx, g.Key, "local-dev", "m", "p", wigy.ID); err != nil {
		t.Fatal(err)
	}
	g, _ = s.Agent(ctx, g.Key)
	if g.Model != "m" || g.SystemPrompt != "p" || g.UpdatedBy != "wigy" {
		t.Fatalf("updated agent: %+v", g)
	}
	if err := s.UpdateAgent(ctx, "nope", "x", "m", "p", wigy.ID); err != ErrNotFound {
		t.Fatalf("missing agent: %v", err)
	}
}
