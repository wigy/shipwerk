package release

import (
	"context"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

func TestIsFeature(t *testing.T) {
	for _, c := range []struct {
		subject, body string
		want          bool
	}{
		{"Merge pull request #3876 from wigy/feat/admin-requests", "Show requests on the admin's tab", true},
		{"Merge pull request #3870 from wigy/feature/admin-account-reset", "Admin: reset a player's stats", true},
		{"Merge pull request #3869 from wigy/fix/nenya", "Add a choice", false}, // the branch decides
		{"Merge pull request #3884 from wigy/chore/remove-pipeline", "Remove the pipeline", false},
		{"Merge pull request #9 from wigy/top-up", "Add a route that tops up accounts\n\nMore.", true},
		{"Merge pull request #9 from wigy/top-up", "", false},
		{"Merge branch 'feature/x'", "", true},
		{"Merge branch 'main' into x", "", false},
		{"feat(ui)!: new board", "", true},
		{"fix: add a missing check", "", false},
		{"Add puzzle mode (#12)", "", true},
		{"Add regression tests for login", "", false},
		{"Add a missing test", "", false},
		{"Address review comments", "", false},
		{"Fix the image (#3790)", "", false},
	} {
		if got := isFeature(c.subject, c.body); got != c.want {
			t.Errorf("%q %q: %v", c.subject, c.body, got)
		}
	}
}

// A feature merged outside Shipwerk bumps the minor number, also of
// release candidates and next to a fix.
func TestOtherFeatureBumpsMinor(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	e.merged(t, "One", e.commits[2])
	if _, err := e.r.Release(ctx, 1, "", e.wigy.ID); err != nil { // v0.1.0
		t.Fatal(err)
	}
	commit := func(args ...string) string {
		tgit(t, e.local, append([]string{"commit", "--quiet", "--allow-empty"}, args...)...)
		tgit(t, e.local, "push", "--quiet", "origin", "HEAD:main")
		return tgit(t, e.local, "rev-parse", "HEAD")
	}
	check := func(head, version, reason string) {
		t.Helper()
		p, err := e.r.Plan(ctx, 1)
		if err != nil || p.Version.String() != version || p.Reason != reason {
			t.Errorf("plan %s (%s) %v, want %s (%s)", p.Version, p.Reason, err, version, reason)
		}
		if v, err := e.r.BuildVersion(ctx, 1, head); err != nil || !strings.HasPrefix(v, version+"-rc.") {
			t.Errorf("build %s %v, want %s", v, err, version)
		}
	}
	check(commit("-m", "Fix the image"), "v0.1.1", "fixes only")
	check(commit("-m", "Merge pull request #2 from wigy/feat/reset", "-m", "Let the admin reset accounts"), "v0.2.0", "new features")
	check(commit("-m", "Fix a typo"), "v0.2.0", "new features")
}

// A feature that reaches users before its item is through QA bumps the
// minor number of the release that first contains it, and only that one.
func TestUntestedFeatureBumpsMinor(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	e.waiting(t, store.WorkBug, "First", e.commits[0])
	if _, err := e.r.Release(ctx, 1, "", e.wigy.ID); err != nil { // v0.0.1
		t.Fatal(err)
	}
	id, err := e.work.Create(ctx, store.WorkItem{ProjectID: 1, Type: store.WorkFeature, Title: "Certify"}, false, e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.itemMerged(t, id, e.commits[1])
	e.waiting(t, store.WorkBug, "Second", e.commits[2])
	p, err := e.r.Plan(ctx, 1)
	if err != nil || len(p.Items) != 1 || len(p.Untested) != 1 || p.Version.String() != "v0.1.0" || p.Reason != "new features" {
		t.Fatalf("plan %+v %v", p, err)
	}
	if _, err := e.r.Release(ctx, 1, "", e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	tgit(t, e.local, "commit", "--quiet", "--allow-empty", "-m", "Fix a typo")
	tgit(t, e.local, "push", "--quiet", "origin", "HEAD:main")
	if p, err := e.r.Plan(ctx, 1); err != nil || len(p.Untested) != 1 || p.Version.String() != "v0.1.1" {
		t.Errorf("after its release: %+v %v", p, err)
	}
}
