package web

import (
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

func TestLayoutLayersAndNoOverlap(t *testing.T) {
	mods := []store.Module{{Key: "db", Title: "DB"}, {Key: "ui", Title: "UI", Summary: "A long summary that will need to wrap across several lines in the box"}, {Key: "api", Title: "API"}, {Key: "log", Title: "Log"}}
	rels := []store.Relation{
		{From: "ui", To: "api", Kind: "uses"},
		{From: "api", To: "db", Kind: "depends_on"},
		{From: "db", To: "ui", Kind: "uses"}, // cycle
		{From: "api", To: "log", Kind: "contains", Label: "owns"},
	}
	d := layoutDiagram(mods, rels)
	if len(d.Boxes) != 4 || len(d.Edges) != 4 {
		t.Fatalf("boxes %d edges %d", len(d.Boxes), len(d.Edges))
	}
	for i, a := range d.Boxes {
		if a.X < 0 || a.Y < 0 || a.X+a.W > d.Width || a.Y+a.H > d.Height {
			t.Errorf("box %s outside canvas", a.Key)
		}
		for _, b := range d.Boxes[i+1:] {
			if a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H {
				t.Errorf("boxes %s and %s overlap", a.Key, b.Key)
			}
		}
	}
	byKey := map[string]Box{}
	for _, b := range d.Boxes {
		byKey[b.Key] = b
	}
	if !(byKey["api"].Y > byKey["ui"].Y || byKey["db"].Y > byKey["api"].Y) {
		t.Errorf("dependencies should flow downward: %+v", byKey)
	}
	if len(byKey["ui"].Lines) < 2 {
		t.Errorf("summary not wrapped: %q", byKey["ui"].Lines)
	}
}

func TestLayoutEmpty(t *testing.T) {
	if d := layoutDiagram(nil, nil); len(d.Boxes) != 0 {
		t.Fatal("expected empty diagram")
	}
}

func TestWrapTruncates(t *testing.T) {
	lines := wrap("one two three four five six seven eight nine ten", 9, 2)
	if len(lines) != 2 || lines[1][len(lines[1])-3:] != "…" {
		t.Fatalf("%q", lines)
	}
}
