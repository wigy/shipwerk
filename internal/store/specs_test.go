package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

// writeSpecs stores specs for a module as the spec writer would.
func writeSpecs(t *testing.T, s *Store, key string, specs ...Spec) error {
	t.Helper()
	ctx := context.Background()
	agent, err := s.Agent(ctx, "module_to_specs")
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.StartRun(ctx, 1, agent, 0, agent.ActorID, "p")
	if err != nil {
		t.Fatal(err)
	}
	err = s.ApplySpecs(ctx, 1, run, agent.ActorID, Module{Key: key, Title: key}, specs, nil, "r", 0, 0)
	if err != nil {
		s.FailRun(ctx, run, "", err.Error(), 0, 0)
	}
	return err
}

func TestApplySpecsIsAllOrNothing(t *testing.T) {
	s := open(t)
	err := writeSpecs(t, s, "m", Spec{Title: "A", BodyMD: "a"}, Spec{Title: " ", BodyMD: "b"})
	if !errors.As(err, new(ValidationError)) {
		t.Fatalf("invalid batch: %v", err)
	}
	if specs, _ := s.ModuleSpecs(context.Background(), 1, "m"); len(specs) != 0 {
		t.Fatalf("stored %d specs of an invalid batch", len(specs))
	}
	if err := writeSpecs(t, s, "m", Spec{Title: "A", BodyMD: "a"}, Spec{Title: "B", BodyMD: "b"}); err != nil {
		t.Fatal(err)
	}
	if err := writeSpecs(t, s, "m", Spec{Title: "C", BodyMD: "c"}); err != nil {
		t.Fatal(err)
	}
	specs, _ := s.ModuleSpecs(context.Background(), 1, "m")
	var titles string
	for _, sp := range specs {
		titles += sp.Title
		if sp.CreatedBy != "spec-writer" || sp.Version != 1 {
			t.Errorf("spec %+v", sp)
		}
	}
	if titles != "ABC" {
		t.Fatalf("order %q", titles)
	}
}

func TestSpecTransitions(t *testing.T) {
	ctx := context.Background()
	wigy := int64(1)
	cases := []struct {
		from, action string
		note         string
		want         string // resulting status, "" if refused
	}{
		{SpecWaiting, SpecApprove, "", SpecApproved},
		{SpecWaiting, SpecReject, "why", SpecRejected},
		{SpecWaiting, SpecReject, "  ", ""},
		{SpecWaiting, SpecReopen, "", ""},
		{SpecApproved, SpecApprove, "", ""},
		{SpecApproved, SpecReject, "why", ""},
		{SpecApproved, SpecReopen, "", SpecWaiting},
		{SpecRejected, SpecApprove, "", ""},
		{SpecRejected, SpecReject, "why", ""},
		{SpecRejected, SpecReopen, "", SpecWaiting},
		{SpecWaiting, "delete", "", ""},
	}
	for _, c := range cases {
		s := open(t)
		if err := writeSpecs(t, s, "m", Spec{Title: "A", BodyMD: "a"}); err != nil {
			t.Fatal(err)
		}
		specs, _ := s.ModuleSpecs(ctx, 1, "m")
		id := specs[0].ID
		switch c.from {
		case SpecApproved:
			must(t, s.DecideSpec(ctx, 1, id, SpecApprove, "", 0, wigy))
		case SpecRejected:
			must(t, s.DecideSpec(ctx, 1, id, SpecReject, "first", 0, wigy))
		}
		before, _ := s.Spec(ctx, 1, id)
		err := s.DecideSpec(ctx, 1, id, c.action, c.note, before.Version, wigy)
		after, _ := s.Spec(ctx, 1, id)
		if c.want == "" {
			if err == nil || !reflect.DeepEqual(after, before) {
				t.Errorf("%s + %s: not refused (%v)", c.from, c.action, err)
			}
			continue
		}
		if err != nil || after.Status != c.want || after.Version != before.Version+1 || after.UpdatedBy != "wigy" {
			t.Errorf("%s + %s: %v %+v", c.from, c.action, err, after)
		}
		if c.want == SpecWaiting && (after.DecidedBy != "" || after.DecisionNote != before.DecisionNote) {
			t.Errorf("reopen: decider %q, note %q", after.DecidedBy, after.DecisionNote)
		}
		if c.want != SpecWaiting && (after.DecidedBy != "wigy" || after.DecidedAt == "") {
			t.Errorf("%s: decision not recorded: %+v", c.action, after)
		}
	}
}

func TestEditSpec(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	must(t, writeSpecs(t, s, "m", Spec{Title: "A", BodyMD: "a"}, Spec{Title: "B", BodyMD: "b"}))
	specs, _ := s.ModuleSpecs(ctx, 1, "m")
	a, b := specs[0], specs[1]
	must(t, s.DecideSpec(ctx, 1, a.ID, SpecApprove, "", 0, 1))
	a, _ = s.Spec(ctx, 1, a.ID)

	// Saving without changes keeps the approval.
	if changed, err := s.EditSpec(ctx, 1, a.ID, "A", "", "a\r\n", "", a.Version, 1); err != nil || changed {
		t.Fatalf("unchanged save: %v %v", changed, err)
	}
	if cur, _ := s.Spec(ctx, 1, a.ID); cur.Status != SpecApproved {
		t.Fatalf("unchanged save changed status to %s", cur.Status)
	}
	// A stale version changes nothing.
	if _, err := s.EditSpec(ctx, 1, a.ID, "A2", "", "a", "", a.Version-1, 1); !errors.Is(err, ErrSpecStale) {
		t.Fatalf("stale: %v", err)
	}
	// A real change needs approval again.
	if changed, err := s.EditSpec(ctx, 1, a.ID, "A2", "s", "a2", "", a.Version, 1); err != nil || !changed {
		t.Fatalf("edit: %v", err)
	}
	cur, _ := s.Spec(ctx, 1, a.ID)
	if cur.Status != SpecWaiting || cur.Title != "A2" || cur.DecidedBy != "" || cur.Version != a.Version+1 {
		t.Fatalf("after edit: %+v", cur)
	}
	// The manual testing section is part of the spec.
	if changed, err := s.EditSpec(ctx, 1, a.ID, "A2", "s", "a2", " 1. Open /a\r\n", cur.Version, 1); err != nil || !changed {
		t.Fatalf("test edit: %v %v", changed, err)
	}
	if cur, _ = s.Spec(ctx, 1, a.ID); cur.TestMD != "1. Open /a" {
		t.Fatalf("test section %q", cur.TestMD)
	}
	// Rejected specs must be reopened first; blank plans are refused.
	must(t, s.DecideSpec(ctx, 1, b.ID, SpecReject, "no", 0, 1))
	if _, err := s.EditSpec(ctx, 1, b.ID, "B", "", "b2", "", 2, 1); err == nil {
		t.Fatal("edited a rejected spec")
	}
	if _, err := s.EditSpec(ctx, 1, a.ID, "A3", "", " ", "", cur.Version, 1); err == nil {
		t.Fatal("blank plan accepted")
	}
	if _, err := s.EditSpec(ctx, 2, a.ID, "A3", "", "x", "", cur.Version, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other project: %v", err)
	}
}

func TestApprovedSpecs(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	must(t, writeSpecs(t, s, "b", Spec{Title: "B1", BodyMD: "x"}, Spec{Title: "B2", BodyMD: "x"}))
	must(t, writeSpecs(t, s, "a", Spec{Title: "A1", BodyMD: "x"}, Spec{Title: "A2", BodyMD: "x"}))
	all, _ := s.Specs(ctx, 1)
	for _, sp := range all {
		if sp.Title != "A2" {
			must(t, s.DecideSpec(ctx, 1, sp.ID, SpecApprove, "", 0, 1))
		}
	}
	got, err := s.ApprovedSpecs(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	var titles string
	for _, sp := range got {
		titles += sp.Title + " "
	}
	if titles != "A1 B1 B2 " {
		t.Fatalf("approved: %q", titles)
	}
	if other, _ := s.ApprovedSpecs(ctx, 2); len(other) != 0 {
		t.Fatal("other project's specs")
	}
}

func TestImplementedSpecs(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	must(t, writeSpecs(t, s, "a", Spec{Title: "A1", BodyMD: "x"}, Spec{Title: "A2", BodyMD: "x"}))
	all, _ := s.Specs(ctx, 1)
	a1, a2 := all[0], all[1]
	if err := s.DecideSpec(ctx, 1, a1.ID, SpecImplemented, "", 0, 1); err == nil {
		t.Fatal("a waiting spec was marked implemented")
	}
	must(t, s.DecideSpec(ctx, 1, a1.ID, SpecApprove, "", 0, 1))
	must(t, s.DecideSpec(ctx, 1, a2.ID, SpecApprove, "", 0, 1))
	must(t, s.DecideSpec(ctx, 1, a1.ID, SpecImplemented, "", 0, 1))
	a1, _ = s.Spec(ctx, 1, a1.ID)
	if !a1.Implemented() || a1.Label() != "implemented" || a1.ImplementedBy != "wigy" || a1.ImplementedJob != 0 {
		t.Fatalf("marked: %+v", a1)
	}
	if got, _ := s.ApprovedSpecs(ctx, 1); len(got) != 1 || got[0].ID != a2.ID {
		t.Fatalf("approved specs include implemented ones: %v", got)
	}
	for _, action := range []string{SpecReopen, SpecImplemented} {
		if err := s.DecideSpec(ctx, 1, a1.ID, action, "", 0, 1); err == nil {
			t.Errorf("%s allowed on an implemented spec", action)
		}
	}
	if _, err := s.EditSpec(ctx, 1, a1.ID, "New", "", "y", "", a1.Version, 1); err == nil {
		t.Error("implemented spec edited")
	}
	if _, err := s.CreateJob(ctx, 1, a1.ID, 1, 1); err == nil {
		t.Error("job created for an implemented spec")
	}
	must(t, s.DecideSpec(ctx, 1, a1.ID, SpecUnimplement, "", a1.Version, 1))
	if a1, _ = s.Spec(ctx, 1, a1.ID); a1.Implemented() || a1.Label() != SpecApproved {
		t.Fatalf("unmarked: %+v", a1)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
