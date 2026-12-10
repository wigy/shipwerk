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
	c, err := s.ContextByName(ctx, "sketch")
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.Document(ctx, ps[0].ID, c)
	if err != nil || d.BodyMD == "" || d.UpdatedBy != "wigy" {
		t.Fatalf("seed sketch: %+v %v", d, err)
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
	c, _ := s.ContextByName(ctx, "sketch")

	for _, body := range []string{"one\r\n", "one\n", "two"} { // middle save is a no-op
		if err := s.SaveDocument(ctx, 1, c.ID, a.ID, body); err != nil {
			t.Fatal(err)
		}
	}
	d, err := s.Document(ctx, 1, c)
	if err != nil || d.BodyMD != "two" || d.UpdatedBy != "wigy" {
		t.Fatalf("document: %+v %v", d, err)
	}
	revs, _ := s.Revisions(ctx, d.ID)
	if len(revs) != 3 { // seed + "one" + "two"
		t.Fatalf("want 3 revisions, got %d", len(revs))
	}
	if revs[0].BodyMD != "two" || revs[0].Actor != "wigy" {
		t.Fatalf("latest revision: %+v", revs[0])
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
