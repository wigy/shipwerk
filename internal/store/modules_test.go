package store

import (
	"context"
	"testing"
)

func moduleStatus(t *testing.T, s *Store, key string) string {
	t.Helper()
	var st string
	must(t, s.db.QueryRow(`SELECT status FROM modules WHERE project_id = 1 AND key = ?`, key).Scan(&st))
	return st
}

func addModule(t *testing.T, s *Store, key string) (id int64) {
	t.Helper()
	must(t, s.db.QueryRow(`INSERT INTO modules (project_id, key, title, status, created_by, updated_by)
		VALUES (1, ?, ?, 'in_progress', 1, 1) RETURNING id`, key, key).Scan(&id))
	return id
}

// approved writes one approved spec for a module and returns its id.
func approved(t *testing.T, s *Store, key string) int64 {
	t.Helper()
	must(t, writeSpecs(t, s, key, Spec{Title: "S", BodyMD: "x"}))
	specs, err := s.ModuleSpecs(context.Background(), 1, key)
	must(t, err)
	id := specs[len(specs)-1].ID
	must(t, s.DecideSpec(context.Background(), 1, id, SpecApprove, "", 0, 1))
	return id
}

func TestModuleCompletes(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	check := func(key, want, when string) {
		t.Helper()
		if got := moduleStatus(t, s, key); got != want {
			t.Errorf("%s: %s is %s, want %s", when, key, got, want)
		}
	}
	implement := func(id int64) { t.Helper(); must(t, s.DecideSpec(ctx, 1, id, SpecImplemented, "", 0, 1)) }

	id := addModule(t, s, "a")
	a1, a2 := approved(t, s, "a"), approved(t, s, "a")
	implement(a1)
	check("a", "in_progress", "one spec left")
	implement(a2)
	check("a", "complete", "all implemented")

	// Set back by a person, it stays so until its next spec.
	must(t, s.SetModuleStatus(ctx, 1, id, "in_progress", 1))
	a3 := approved(t, s, "a")
	check("a", "in_progress", "set back")
	implement(a3)
	check("a", "complete", "the next spec implemented")

	// Rejecting the last open spec counts, but only with one implemented.
	addModule(t, s, "b")
	must(t, writeSpecs(t, s, "b", Spec{Title: "B1", BodyMD: "x"}, Spec{Title: "B2", BodyMD: "x"}))
	bs, _ := s.ModuleSpecs(ctx, 1, "b")
	must(t, s.DecideSpec(ctx, 1, bs[0].ID, SpecApprove, "", 0, 1))
	implement(bs[0].ID)
	check("b", "in_progress", "one spec waits for approval")
	must(t, s.DecideSpec(ctx, 1, bs[1].ID, SpecReject, "no", 0, 1))
	check("b", "complete", "the rest rejected")
	addModule(t, s, "c")
	must(t, writeSpecs(t, s, "c", Spec{Title: "C1", BodyMD: "x"}))
	cs, _ := s.ModuleSpecs(ctx, 1, "c")
	must(t, s.DecideSpec(ctx, 1, cs[0].ID, SpecReject, "no", 0, 1))
	check("c", "in_progress", "everything rejected")

	// An open question, a running spec writer and a person's choice hold it.
	addModule(t, s, "d")
	d := approved(t, s, "d")
	agent, err := s.Agent(ctx, "module_to_specs")
	must(t, err)
	run, err := s.StartRun(ctx, 1, agent, 0, agent.ActorID, "p")
	must(t, err)
	must(t, s.ApplySpecs(ctx, 1, run, agent.ActorID, Module{Key: "d", Title: "d"}, nil, []Question{{Question: "Which?"}}, "r", 0, 0))
	implement(d)
	check("d", "in_progress", "open question")

	e := addModule(t, s, "e")
	e1 := approved(t, s, "e")
	run, err = s.StartRun(ctx, 1, agent, e, agent.ActorID, "p")
	must(t, err)
	implement(e1)
	check("e", "in_progress", "spec writer at work")
	must(t, s.FailRun(ctx, run, "", "x", 0, 0))

	must(t, s.SetProjectCheckpoint(ctx, 1, "module_complete", "human", 1))
	addModule(t, s, "f")
	implement(approved(t, s, "f"))
	check("f", "in_progress", "checkpoint set to human")
}

// A merged job completes the module.
func TestModuleCompletesOnMerge(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	addModule(t, s, "a")
	spec := approved(t, s, "a")
	var repo int64
	must(t, s.db.QueryRow(`INSERT INTO repositories (project_id, name, url, default_branch, created_by, updated_by)
		VALUES (1, 'r9', 'https://github.com/x/y', 'main', 1, 1) RETURNING id`).Scan(&repo))
	job, err := s.CreateJob(ctx, 1, spec, repo, 1)
	must(t, err)
	_, err = s.db.Exec(`UPDATE jobs SET status = 'running', merge_commit = 'abc' WHERE id = ?`, job)
	must(t, err)
	if ok, err := s.EndStep(ctx, job, 1, StepEnd{Status: JobDone, Stage: "done"}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got := moduleStatus(t, s, "a"); got != "complete" {
		t.Errorf("after the merge: %s", got)
	}
}

// The migration completes modules that already qualify, except where people
// keep the module statuses themselves.
func TestModuleCompleteMigration(t *testing.T) {
	for _, mode := range []string{"", "human"} {
		s := open(t)
		addModule(t, s, "done")
		addModule(t, s, "open")
		must(t, s.DecideSpec(context.Background(), 1, approved(t, s, "done"), SpecImplemented, "", 0, 1))
		approved(t, s, "open")
		if _, err := s.db.Exec(`UPDATE modules SET status = 'in_progress'`); err != nil {
			t.Fatal(err)
		}
		want := "complete"
		if mode != "" {
			must(t, s.SetProjectCheckpoint(context.Background(), 1, "module_in_progress", mode, 1))
			want = "in_progress"
		}
		body, err := migrationsFS.ReadFile("migrations/0039_module_complete.sql")
		must(t, err)
		_, err = s.db.Exec(string(body))
		must(t, err)
		if got := moduleStatus(t, s, "done"); got != want {
			t.Errorf("mode %q: done is %s, want %s", mode, got, want)
		}
		if got := moduleStatus(t, s, "open"); got != "in_progress" {
			t.Errorf("mode %q: open is %s", mode, got)
		}
	}
}
