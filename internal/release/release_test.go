package release

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/deploy"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/workflow"
)

func TestNext(t *testing.T) {
	for _, c := range []struct {
		last    Version
		done    int
		feature bool
		want    string
		reason  string
	}{
		{Version{}, 0, true, "v0.1.0", "new features"},
		{Version{}, 0, false, "v0.0.1", "fixes only"},
		{Version{0, 3, 2}, 1, false, "v1.0.0", "milestone M1 completed"},
		{Version{1, 0, 0}, 1, true, "v1.1.0", "new features"},
		{Version{1, 4, 0}, 1, false, "v1.4.1", "fixes only"},
		{Version{2, 0, 0}, 1, true, "v2.1.0", "new features"}, // a milestone reopened: never down
	} {
		v, reason := Next(c.last, c.done, c.feature, []string{"M1"})
		if v.String() != c.want || reason != c.reason {
			t.Errorf("%v %d %v: %s (%s), want %s (%s)", c.last, c.done, c.feature, v, reason, c.want, c.reason)
		}
	}
	if v, err := ParseVersion("1.2.3"); err != nil || v != (Version{1, 2, 3}) {
		t.Errorf("%v %v", v, err)
	}
	if _, err := ParseVersion("v1.2"); err == nil {
		t.Error("v1.2 accepted")
	}
}

type env struct {
	st             *store.Store
	work           *workflow.Service
	r              *Releaser
	local, origin  string
	commits        []string
	wigy           store.Actor
	repoID, nextID int64
}

func tgit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func setup(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SeedExample(context.Background()); err != nil { // the example project
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{st: st, work: workflow.New(st), origin: filepath.Join(dir, "origin.git"), local: filepath.Join(dir, "local")}
	e.wigy, _ = st.ActorByName(ctx, "wigy")
	st.SetCheckpoint(ctx, "manual_testing", "none", e.wigy.ID)
	ms, _ := st.Items(ctx, store.Milestones, 1) // the seed's: none done
	for _, m := range ms {
		st.UpdateItem(ctx, store.Milestones, 1, m.ID, m.Title, "planned", m.BodyMD, e.wigy.ID)
	}
	tgit(t, dir, "init", "--quiet", "--bare", "-b", "main", e.origin)
	tgit(t, dir, "clone", "--quiet", e.origin, e.local)
	for i := 1; i <= 3; i++ {
		tgit(t, e.local, "commit", "--quiet", "--allow-empty", "-m", "c")
		e.commits = append(e.commits, tgit(t, e.local, "rev-parse", "HEAD"))
	}
	tgit(t, e.local, "push", "--quiet", "origin", "HEAD:main")
	if err := st.DeleteRepository(ctx, 1, 1); err != nil { // the example one; releases use the first
		t.Fatal(err)
	}
	if e.repoID, err = st.AddRepository(ctx, store.Repository{ProjectID: 1, Name: "app", URL: "https://github.com/o/app",
		DefaultBranch: "main", LocalPath: e.local}, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	e.r = &Releaser{Store: st, Deploy: &deploy.Deployer{Store: st}}
	return e
}

// waiting makes an item that passed QA on commit (none: untested) and now
// waits in the release stage.
func (e *env) waiting(t *testing.T, typ, title, commit string) int64 {
	t.Helper()
	ctx := context.Background()
	id, err := e.work.Create(ctx, store.WorkItem{ProjectID: 1, Type: typ, Title: title}, true, e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(ev string) {
		t.Helper()
		w, _ := e.st.WorkItem(ctx, 1, id)
		if err := e.work.Apply(ctx, 1, id, ev, e.wigy.ID, "", w.Version); err != nil {
			t.Fatalf("%s at %s/%s: %v", ev, w.Stage, w.State, err)
		}
	}
	for _, stage := range []string{"specs", "coding", "qa"} {
		e.work.Tick(ctx)
		if w, _ := e.st.WorkItem(ctx, 1, id); w.State == store.WorkApproval {
			apply(workflow.EvApprove)
			e.work.Tick(ctx)
		}
		if stage == "qa" && commit != "" {
			run, _, _ := e.st.ActiveWorkRun(ctx, id)
			dep, err := e.st.StartDeployment(ctx, store.Deployment{ProjectID: 1, Env: store.EnvQA, WorkRunID: run.ID,
				Repository: "app", Commit: commit, Host: "h"}, e.wigy.ID)
			if err != nil {
				t.Fatal(err)
			}
			e.st.FinishDeployment(ctx, dep, "")
		}
		apply(workflow.EvSucceed)
	}
	e.work.Tick(ctx)
	if w, _ := e.st.WorkItem(ctx, 1, id); w.State == store.WorkApproval {
		apply(workflow.EvApprove)
	}
	e.work.Tick(ctx)
	if w, _ := e.st.WorkItem(ctx, 1, id); w.Stage != "release" || w.State != store.WorkRunning {
		t.Fatalf("item at %s/%s", w.Stage, w.State)
	}
	return id
}

func TestReleaseTagsTestedCommit(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	if p, _ := e.r.Plan(ctx, 1); p.Problem == "" {
		t.Error("nothing to release, but no problem")
	}
	a := e.waiting(t, store.WorkFeature, "A", e.commits[1])
	b := e.waiting(t, store.WorkBug, "B", e.commits[0])
	p, err := e.r.Plan(ctx, 1)
	if err != nil || p.Problem != "" {
		t.Fatalf("%v %s", err, p.Problem)
	}
	if p.Commit != e.commits[1] || len(p.Items) != 2 || p.Version.String() != "v0.1.0" || p.Reason != "new features" || p.Target != nil {
		t.Fatalf("plan %+v", p)
	}
	id, err := e.r.Release(ctx, 1, "", e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	rel, _ := e.st.Release(ctx, 1, id)
	if rel.Status != store.ReleaseDone || rel.Version != "v0.1.0" || rel.Commit != e.commits[1] {
		t.Fatalf("%+v", rel)
	}
	if tagged := tgit(t, e.origin, "rev-list", "-n", "1", "v0.1.0"); tagged != e.commits[1] {
		t.Errorf("origin's tag on %s", tagged)
	}
	for _, item := range []int64{a, b} {
		if r, err := e.st.ItemRelease(ctx, item, ""); err != nil || r.ID != id {
			t.Errorf("item %d: %v", item, err)
		}
	}
	// Only the commit after it, which no job made, is left.
	if p, _ := e.r.Plan(ctx, 1); len(p.Items) != 0 || len(p.Other) != 1 || p.Other[0].SHA != e.commits[2] {
		t.Errorf("released items still waiting: %+v %+v", p.Items, p.Other)
	}

	// A done milestone makes the next release major; an older version is refused.
	m, _ := e.st.CreateItem(ctx, store.Milestones, 1, "Self-hosting", e.wigy.ID)
	e.st.UpdateItem(ctx, store.Milestones, 1, m, "Self-hosting", "done", "", e.wigy.ID)
	e.waiting(t, store.WorkBug, "C", e.commits[2])
	if p, _ := e.r.Plan(ctx, 1); p.Version.String() != "v1.0.0" || p.Reason != "milestone Self-hosting completed" {
		t.Fatalf("milestone plan %s (%s)", p.Version, p.Reason)
	}
	var invalid store.ValidationError
	if _, err := e.r.Release(ctx, 1, "v0.1.0", e.wigy.ID); !errors.As(err, &invalid) {
		t.Errorf("old version: %v", err)
	}
	if v, err := e.r.BuildVersion(ctx, 1, e.commits[1]); err != nil || v != "v0.1.0" {
		t.Errorf("released build %q %v", v, err)
	}
	// Item C was deployed once since v0.1.0, so the next build is rc.2.
	if v, err := e.r.BuildVersion(ctx, 1, e.commits[2]); err != nil || v != "v1.0.0-rc.2+"+e.commits[2][:7] {
		t.Errorf("candidate %q %v", v, err)
	}
}

func TestReleaseDeploysToProduction(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	ssh := filepath.Join(t.TempDir(), "ssh")
	script := ssh + ".script"
	// Keeps the deployment's script, not the call after the app answers.
	os.WriteFile(ssh, []byte("#!/bin/sh\nin=$(cat)\ncase \"$in\" in *'docker run'*) printf '%s\\n' \"$in\" > "+script+";; esac\n"), 0o755)
	e.r.Deploy.SSH = ssh
	if err := e.st.SetDeployTarget(ctx, store.DeployTarget{ProjectID: 1, Env: store.EnvProduction, RepositoryID: e.repoID,
		Host: "h", Dir: "/srv/app", Container: "app"}, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	// The release stage releases at once when release_live is automatic.
	e.st.SetCheckpoint(ctx, "release_live", "auto", e.wigy.ID)
	e.work.Register(workflow.StageRelease, workflow.ReleaseStage{Store: e.st, Releaser: e.r})
	id := e.waiting(t, store.WorkBug, "Fix", e.commits[2])
	e.r.Deploy.Wait()
	rels, _ := e.st.Releases(ctx, 1)
	if len(rels) != 1 || rels[0].Version != "v0.0.1" || rels[0].DeploymentID == 0 {
		t.Fatalf("%+v", rels)
	}
	dep, _ := e.st.Deployment(ctx, 1, rels[0].DeploymentID)
	if dep.Version != "v0.0.1" || dep.Commit != e.commits[2] || dep.Status != store.DeployDone {
		t.Fatalf("%+v", dep)
	}
	if s, _ := os.ReadFile(script); !strings.Contains(string(s), "-e APP_VERSION='v0.0.1'") {
		t.Errorf("script:\n%s", s)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		e.work.Tick(ctx)
		w, _ := e.st.WorkItem(ctx, 1, id)
		if w.State == store.WorkDone {
			if !strings.Contains(w.Message, "Released in v0.0.1") {
				t.Errorf("%q", w.Message)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("item at %s/%s: %s", w.Stage, w.State, w.Message)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// merged makes a module's spec, built without a work item, whose job merged
// as commit.
func (e *env) merged(t *testing.T, title, commit string) int64 {
	t.Helper()
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	agent, err := e.st.Agent(ctx, "module_to_specs")
	must(err)
	run, err := e.st.StartRun(ctx, 1, agent, 0, agent.ActorID, "p")
	must(err)
	must(e.st.ApplySpecs(ctx, 1, run, agent.ActorID, store.Module{Key: "m", Title: "M"}, []store.Spec{{Title: title, BodyMD: "x"}}, nil, "r", 0, 0))
	specs, err := e.st.ModuleSpecs(ctx, 1, "m")
	must(err)
	spec := specs[len(specs)-1].ID
	must(e.st.DecideSpec(ctx, 1, spec, store.SpecApprove, "", 0, e.wigy.ID))
	job, err := e.st.CreateJob(ctx, 1, spec, e.repoID, e.wigy.ID)
	must(err)
	must(e.st.BeginStep(ctx, job))
	must(e.st.UpdateJob(ctx, job, store.JobFields{"merge_commit": commit, "test_status": "passed"}))
	if _, err = e.st.EndStep(ctx, job, e.wigy.ID, store.StepEnd{Status: store.JobDone, Stage: "done"}); err != nil {
		t.Fatal(err)
	}
	return job
}

func TestReleaseSpecsWithoutWorkItem(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	toRelease := func(want int) {
		t.Helper()
		if c, err := e.st.ProjectCounts(ctx, 1); err != nil || c.ToRelease != want {
			t.Errorf("sidebar counts %d to release, want %d (%v)", c.ToRelease, want, err)
		}
	}
	// On their own, specs release on the newest of their merges.
	e.merged(t, "One", e.commits[0])
	e.merged(t, "Two", e.commits[1])
	toRelease(2)
	p, err := e.r.Plan(ctx, 1)
	if err != nil || p.Problem != "" || p.Commit != e.commits[1] || len(p.Specs) != 2 || !p.Specs[0].Tested || p.Version.String() != "v0.1.0" {
		t.Fatalf("plan %+v %v", p, err)
	}
	id, err := e.r.Release(ctx, 1, "", e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rel, _ := e.st.Release(ctx, 1, id); rel.Status != store.ReleaseDone || tgit(t, e.origin, "rev-list", "-n", "1", "v0.1.0") != e.commits[1] {
		t.Fatalf("%+v", rel)
	}
	if specs, err := e.st.ReleaseSpecs(ctx, id); err != nil || len(specs) != 2 || specs[0].Title != "One" {
		t.Errorf("shipped %+v %v", specs, err)
	}
	toRelease(0)
	if p, _ := e.r.Plan(ctx, 1); len(p.Specs) != 0 || len(p.Other) != 1 || p.Other[0].SHA != e.commits[2] {
		t.Errorf("after the release: %+v", p)
	}

	// A work item decides the commit; a spec merged after it waits.
	e.merged(t, "Three", e.commits[2])
	e.waiting(t, store.WorkBug, "Fix", e.commits[1])
	p, _ = e.r.Plan(ctx, 1)
	if p.Commit != e.commits[1] || len(p.Items) != 1 || len(p.Specs) != 0 || len(p.LaterSpecs) != 1 || p.Version.String() != "v0.1.1" {
		t.Fatalf("plan with an item %+v", p)
	}
}

// Commits no job made (pull requests people merged themselves) ship with
// a release, and on their own only when a person releases them.
func TestReleaseOtherCommits(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	job := e.merged(t, "One", e.commits[1])
	if _, err := e.r.Release(ctx, 1, "", e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	tgit(t, e.local, "commit", "--quiet", "--allow-empty", "-m", "Fix the image (#3790)")
	tgit(t, e.local, "-c", "user.email=shipwerk@localhost", "commit", "--quiet", "--allow-empty", "-m", "Changelog for v0.1.0")
	tgit(t, e.local, "push", "--quiet", "origin", "HEAD:main")
	head := tgit(t, e.local, "rev-parse", "HEAD")
	p, err := e.r.Plan(ctx, 1)
	if err != nil || p.Problem != "" || p.Commit != head || len(p.Other) != 2 || p.Other[0].Subject != "c" ||
		p.Other[1].Subject != "Fix the image (#3790)" || p.Version.String() != "v0.1.1" {
		t.Fatalf("plan %+v %v", p, err)
	}
	// A job's merge isn't another commit.
	e.st.UpdateJob(ctx, job, store.JobFields{"merge_commit": e.commits[2]})
	if p, _ = e.r.Plan(ctx, 1); len(p.Other) != 1 {
		t.Fatalf("job's merge listed: %+v", p.Other)
	}

	if err := e.st.SetProjectCheckpoint(ctx, 1, "release_live", "auto", e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	if id, err := e.r.ReleaseIfDue(ctx, 1, e.wigy.ID); err != nil || id != 0 {
		t.Fatalf("released other commits automatically: %d %v", id, err)
	}
	id, err := e.r.Release(ctx, 1, "", e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	rel, _ := e.st.Release(ctx, 1, id)
	if rel.Status != store.ReleaseDone || rel.Commit != head || !strings.HasSuffix(rel.Notes, "### Other changes\n\n- Fix the image (#3790)\n") {
		t.Fatalf("%+v", rel)
	}
	if p, _ := e.r.Plan(ctx, 1); p.Problem == "" {
		t.Errorf("released commits still waiting: %+v", p)
	}
}
