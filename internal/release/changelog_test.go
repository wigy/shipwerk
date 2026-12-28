package release

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

func TestNotesAndInsert(t *testing.T) {
	date := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	notes := Notes(Version{0, 290, 0}, date,
		[]Item{{WorkItem: store.WorkItem{Type: store.WorkBug, Title: "Crash on   login"}}, {WorkItem: store.WorkItem{Type: store.WorkFeature, Title: "Tournaments"}}},
		[]store.ReleaseSpec{{Title: "Smoke-test self-play", Module: "AI simulation"}, {Title: "Update a library", Module: "Audit", Upkeep: true}}, []Commit{{SHA: "abc", Subject: "Build from Dockerfile (#3790)"}})
	want := "## 0.290.0 — 2026-12-22\n\n### Features\n\n- **AI simulation**: Smoke-test self-play\n- Tournaments\n\n### Fixes\n\n- **Audit**: Update a library\n- Crash on login\n\n### Other changes\n\n- Build from Dockerfile (#3790)\n"
	if notes != want {
		t.Fatalf("notes:\n%s\nwant:\n%s", notes, want)
	}
	for name, c := range map[string]struct{ old, want string }{
		"new file":      {"", "# Changelog\n\n" + notes},
		"title, intro":  {"# Changelog\n\nAll changes.\n\n## 0.289.0 — 2026-12-21\n\n- x\n", "# Changelog\n\nAll changes.\n\n" + notes + "\n## 0.289.0 — 2026-12-21\n\n- x\n"},
		"no sections":   {"# Changes\n", "# Changes\n\n" + notes},
		"already there": {"# Changelog\n\n## [v0.290.0] - 2026-12-22\n", "# Changelog\n\n## [v0.290.0] - 2026-12-22\n"},
	} {
		got, changed := insertEntry(c.old, notes)
		if got != c.want || changed != (c.old != c.want) {
			t.Errorf("%s: %v\n%s\nwant:\n%s", name, changed, got, c.want)
		}
	}
}

// The release's changelog entry is committed on its commit, which the tag
// then points at; when the branch moved on, on top of the branch.
func TestReleaseChangelog(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	if err := e.st.SetProjectReleaseSettings(ctx, 1, store.ReleaseSettings{Changelog: "CHANGELOG.md"}); err != nil {
		t.Fatal(err)
	}
	e.merged(t, "One", e.commits[2]) // the branch's head
	id, err := e.r.Release(ctx, 1, "", e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	rel, _ := e.st.Release(ctx, 1, id)
	head := tgit(t, e.origin, "rev-parse", "main")
	if rel.Status != store.ReleaseDone || rel.Commit != head || tgit(t, e.origin, "rev-parse", "main^") != e.commits[2] ||
		tgit(t, e.origin, "rev-list", "-n", "1", "v0.1.0") != head {
		t.Fatalf("release %+v, main %s", rel, head)
	}
	if log := tgit(t, e.origin, "show", "main:CHANGELOG.md"); !strings.HasPrefix(log, "# Changelog\n\n## 0.1.0 — ") || !strings.Contains(log, "- **M**: One") {
		t.Errorf("CHANGELOG.md:\n%s", log)
	}
	if !strings.Contains(rel.Notes, "**M**: One") {
		t.Errorf("notes %q", rel.Notes)
	}
	if err := e.r.Retry(ctx, 1, id, e.wigy.ID); err == nil {
		t.Error("retried a release that is done")
	}

	// The branch moved past the next release's commit.
	tgit(t, e.local, "fetch", "--quiet", "origin")
	tgit(t, e.local, "checkout", "--quiet", "origin/main")
	tgit(t, e.local, "commit", "--quiet", "--allow-empty", "-m", "two")
	two := tgit(t, e.local, "rev-parse", "HEAD")
	tgit(t, e.local, "commit", "--quiet", "--allow-empty", "-m", "later")
	tgit(t, e.local, "push", "--quiet", "origin", "HEAD:main")
	later := tgit(t, e.local, "rev-parse", "HEAD")
	e.merged(t, "Two", two)
	id, err = e.r.Release(ctx, 1, "", e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	rel, _ = e.st.Release(ctx, 1, id)
	if rel.Status != store.ReleaseDone || rel.Commit != two || tgit(t, e.origin, "rev-list", "-n", "1", "v0.2.0") != two ||
		tgit(t, e.origin, "rev-parse", "main^") != later {
		t.Fatalf("release %+v", rel)
	}
	if log := tgit(t, e.origin, "show", "main:CHANGELOG.md"); !strings.HasPrefix(log, "# Changelog\n\n## 0.2.0 — ") || !strings.Contains(log, "## 0.1.0") {
		t.Errorf("CHANGELOG.md:\n%s", log)
	}
}

// Automatic releases happen at the project's release times, one at a time.
func TestAutoRelease(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) // a Tuesday
	e.r.Now = func() time.Time { return now }
	e.merged(t, "One", e.commits[1])
	due := func(want string) {
		t.Helper()
		if why, err := e.r.Due(ctx, 1); err != nil || !strings.Contains(why, want) || (want == "") != (why == "") {
			t.Fatalf("due: %q %v, want %q", why, err, want)
		}
	}
	due("made by a person")
	if id, err := e.r.ReleaseIfDue(ctx, 1, e.wigy.ID); id != 0 || err != nil {
		t.Fatalf("released by hand-only rules: %d %v", id, err)
	}
	e.st.SetCheckpoint(ctx, "release_live", "auto", e.wigy.ID)
	if err := e.st.SetProjectReleaseSettings(ctx, 1, store.ReleaseSettings{Days: "135", From: "22:00", To: "02:00", TZ: "Europe/Helsinki"}); err != nil {
		t.Fatal(err)
	}
	due("automatic releases happen Mon, Wed, Fri 22:00–02:00 (Europe/Helsinki)")
	now = time.Date(2026, 12, 23, 21, 30, 0, 0, time.UTC) // Wednesday 23:30 in Helsinki
	due("")
	id, err := e.r.ReleaseIfDue(ctx, 1, e.wigy.ID)
	if err != nil || id == 0 {
		t.Fatalf("%d %v", id, err)
	}
	if id, err := e.r.ReleaseIfDue(ctx, 1, e.wigy.ID); id != 0 || err != nil {
		t.Errorf("released again with nothing waiting: %d %v", id, err)
	}
	// A failed release holds the next one until a person retries it.
	e.st.SetReleaseError(ctx, id, "push refused")
	e.merged(t, "Two", e.commits[2])
	due("failed: retry it")
	e.st.SetReleaseError(ctx, id, "")
	e.st.StopProject(ctx, 1, e.wigy.ID)
	due("stopped")
}
