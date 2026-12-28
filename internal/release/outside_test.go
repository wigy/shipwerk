package release

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/workflow"
)

type fakeCI struct {
	runs map[string][]github.WorkflowRun
	err  error
}

func (f *fakeCI) WorkflowRuns(ctx context.Context, r github.Repo, sha string) ([]github.WorkflowRun, error) {
	return f.runs[sha], f.err
}

// itemMerged gives a work item a spec whose job merged as commit.
func (e *env) itemMerged(t *testing.T, itemID int64, commit string) {
	t.Helper()
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	w, err := e.st.WorkItem(ctx, 1, itemID)
	must(err)
	spec, err := e.st.AddFollowUpSpec(ctx, w, store.Spec{Title: "Fix", BodyMD: "x"}, e.wigy.ID)
	must(err)
	job, err := e.st.CreateJob(ctx, 1, spec, e.repoID, e.wigy.ID)
	must(err)
	must(e.st.BeginStep(ctx, job))
	must(e.st.UpdateJob(ctx, job, store.JobFields{"merge_commit": commit}))
	_, err = e.st.EndStep(ctx, job, e.wigy.ID, store.StepEnd{Status: store.JobDone, Stage: "done"})
	must(err)
}

// Commits made outside Shipwerk are released automatically only when the
// project says so, and only the commit CI passed on.
func TestReleaseOutsideCommits(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	ci := &fakeCI{runs: map[string][]github.WorkflowRun{}}
	e.r.CI = ci
	e.merged(t, "One", e.commits[2])
	if _, err := e.r.Release(ctx, 1, "", e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetProjectCheckpoint(ctx, 1, "release_live", "auto", e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	settings := store.ReleaseSettings{Changelog: "CHANGELOG.md"}
	set := func() {
		t.Helper()
		if err := e.st.SetProjectReleaseSettings(ctx, 1, settings); err != nil {
			t.Fatal(err)
		}
	}
	set()
	commit := func(file, msg string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(e.local, file), []byte(msg), 0o644); err != nil {
			t.Fatal(err)
		}
		tgit(t, e.local, "add", file)
		tgit(t, e.local, "commit", "--quiet", "-m", msg)
		tgit(t, e.local, "push", "--quiet", "origin", "HEAD:main")
		return tgit(t, e.local, "rev-parse", "HEAD")
	}
	held := func(head, want string) {
		t.Helper()
		if id, err := e.r.ReleaseIfDue(ctx, 1, e.wigy.ID); id != 0 || err != nil {
			t.Fatalf("released: %d %v", id, err)
		}
		if why := e.r.OutsideWaits(1, head); !strings.Contains(why, want) || (why == "") != (want == "") {
			t.Fatalf("waits for %q, want %q", why, want)
		}
	}
	passed := []github.WorkflowRun{{Status: "completed", Conclusion: "success"}}

	head := commit("app.js", "Fix the image (#3790)")
	ci.runs[head] = passed
	held(head, "") // off by default
	settings.Outside = true
	set()

	ci.runs = map[string][]github.WorkflowRun{e.commits[2]: passed} // another commit's doesn't count
	held(head, "no CI has run on "+head[:12])
	ci.runs[head] = []github.WorkflowRun{{Status: "in_progress"}}
	held(head, "CI is running")
	ci.runs[head] = []github.WorkflowRun{{Status: "completed", Conclusion: "failure"}}
	held(head, "CI failed")
	ci.runs[head], ci.err = passed, errors.New("no network")
	held(head, "no network")
	ci.err = nil

	// A work item whose changes are on the branch but not through QA holds them.
	item, err := e.work.Create(ctx, store.WorkItem{ProjectID: 1, Type: store.WorkBug, Title: "Half done"}, true, e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.itemMerged(t, item, commit("half.js", "Half done"))
	head = commit("app.js", "Fix the image again (#3791)")
	ci.runs[head] = passed
	held(head, "Half done")
	w, _ := e.st.WorkItem(ctx, 1, item)
	if err := e.work.Apply(ctx, 1, item, workflow.EvCancel, e.wigy.ID, "", w.Version); err != nil {
		t.Fatal(err)
	}

	id, err := e.r.ReleaseIfDue(ctx, 1, e.wigy.ID)
	if err != nil || id == 0 {
		t.Fatalf("not released: %d %v (%s)", id, err, e.r.OutsideWaits(1, head))
	}
	rel, _ := e.st.Release(ctx, 1, id)
	if parent := tgit(t, e.local, "rev-parse", rel.Commit+"^"); rel.Status != store.ReleaseDone || parent != head {
		t.Fatalf("%+v on %s, want %s", rel, parent, head)
	}

	// Shipwerk's own files never make a release, whoever Git says made them:
	// else each release's changelog could make the next one.
	tgit(t, e.local, "fetch", "--quiet", "origin")
	tgit(t, e.local, "reset", "--quiet", "--hard", "origin/main")
	commit("VISION.md", "Update VISION.md")
	head = commit("CHANGELOG.md", "Changelog for v0.1.1")
	ci.runs[head] = passed
	held(head, "only files Shipwerk keeps")
	if p, err := e.r.Plan(ctx, 1); err != nil || len(p.Other) != 1 || p.Other[0].Subject != "Update VISION.md" {
		t.Errorf("other commits %+v %v", p.Other, err)
	}
}
