package visionfile

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/manifest"
	"github.com/wigy/shipwerk/internal/store"
)

func run(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// setup makes a bare origin with one commit and an agent checkout of it.
func setup(t *testing.T) (origin string, repo store.Repository) {
	t.Helper()
	tmp := t.TempDir()
	origin, local := filepath.Join(tmp, "origin.git"), filepath.Join(tmp, "local")
	run(t, "init", "-q", "--bare", "-b", "main", origin)
	run(t, "clone", "-q", origin, local)
	run(t, "-C", local, "checkout", "-q", "-B", "main")
	if err := os.WriteFile(filepath.Join(local, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, "-C", local, "add", ".")
	run(t, "-C", local, "commit", "-qm", "first")
	run(t, "-C", local, "push", "-q", "origin", "main")
	return origin, store.Repository{Name: "app", DefaultBranch: "main", LocalPath: local}
}

func TestPublish(t *testing.T) {
	ctx := context.Background()
	origin, repo := setup(t)
	head := run(t, "-C", repo.LocalPath, "rev-parse", "HEAD")
	meta := manifest.Meta{Name: "App", TestCmd: "go test ./..."}
	publish := func(vision, want string) {
		t.Helper()
		note, err := Publish(ctx, repo, vision, meta)
		if err != nil || !strings.Contains(note, want) {
			t.Fatalf("note %q, err %v, want %q", note, err, want)
		}
	}
	publish("# Vision\n\nÄ shop.", "VISION.md and shipwerk.yml were committed to app (main) and pushed")
	if got := run(t, "-C", origin, "show", "main:VISION.md"); got != "# Vision\n\nÄ shop." {
		t.Errorf("file %q", got)
	}
	publish("# Vision\n\nÄ shop.\n", "up to date")

	// Someone else pushes; the next vision goes on top of their commit.
	other := filepath.Join(t.TempDir(), "other")
	run(t, "clone", "-q", origin, other)
	run(t, "-C", other, "commit", "-q", "--allow-empty", "-m", "theirs")
	run(t, "-C", other, "push", "-q", "origin", "main")
	publish("# Vision 2", "VISION.md was committed")
	if got := run(t, "-C", origin, "log", "--format=%an %s", "main"); got != "Shipwerk Update VISION.md\nt theirs\nShipwerk Add VISION.md and shipwerk.yml\nt first" {
		t.Errorf("log:\n%s", got)
	}
	if got := run(t, "-C", origin, "ls-tree", "--name-only", "main"); got != "VISION.md\nmain.go\nshipwerk.yml" {
		t.Errorf("files:\n%s", got)
	}
	// The checkout itself didn't change.
	if st := run(t, "-C", repo.LocalPath, "status", "--porcelain"); st != "" || run(t, "-C", repo.LocalPath, "rev-parse", "HEAD") != head {
		t.Errorf("checkout changed: %q", st)
	}
}

// In an empty repository the vision is the first commit.
func TestPublishToEmptyRepository(t *testing.T) {
	tmp := t.TempDir()
	origin, local := filepath.Join(tmp, "origin.git"), filepath.Join(tmp, "local")
	run(t, "init", "-q", "--bare", "-b", "main", origin)
	run(t, "clone", "-q", origin, local)
	repo := store.Repository{Name: "app", DefaultBranch: "main", LocalPath: local}
	for _, vision := range []string{"# One", "# Two"} {
		if note, err := Publish(context.Background(), repo, vision, manifest.Meta{Name: "App"}); err != nil || !strings.Contains(note, "pushed") {
			t.Fatalf("%q %v", note, err)
		}
	}
	if got := run(t, "-C", origin, "log", "--format=%s", "main"); got != "Update VISION.md\nAdd VISION.md and shipwerk.yml" {
		t.Errorf("log:\n%s", got)
	}
	if got := run(t, "-C", origin, "show", "main:VISION.md"); got != "# Two" {
		t.Errorf("file %q", got)
	}
}

func TestPublishProblems(t *testing.T) {
	ctx := context.Background()
	origin, repo := setup(t)
	wrong := repo
	wrong.DefaultBranch = "trunk"
	if _, err := Publish(ctx, wrong, "v", manifest.Meta{}); err == nil || !strings.Contains(err.Error(), "no branch trunk") {
		t.Errorf("missing branch: %v", err)
	}
	hook := filepath.Join(origin, "hooks", "pre-receive")
	os.MkdirAll(filepath.Dir(hook), 0o755)
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho protected branch >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(ctx, repo, "v", manifest.Meta{}); err == nil || !strings.Contains(err.Error(), "protected branch") {
		t.Errorf("refused push: %v", err)
	}
}

const icon = "<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 64 64'><rect width='64' height='64' fill='red'/></svg>"

// push commits a file as a person would.
func push(t *testing.T, origin, name, content string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "person")
	run(t, "clone", "-q", origin, dir)
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, "-C", dir, "add", ".")
	run(t, "-C", dir, "commit", "-qm", name)
	run(t, "-C", dir, "push", "-q", "origin", "main")
}

// The manifest's old name goes, and its service section stays.
func TestPublishRenamesOldManifest(t *testing.T) {
	origin, repo := setup(t)
	push(t, origin, "qa-runner.yml", "# ours\nversion: 1\nservice:\n  port: 8080\n")
	if _, err := Publish(context.Background(), repo, "v", manifest.Meta{Name: "App", Icon: icon}); err != nil {
		t.Fatal(err)
	}
	if got := run(t, "-C", origin, "ls-tree", "--name-only", "main"); got != "VISION.md\nmain.go\nshipwerk.yml" {
		t.Errorf("files:\n%s", got)
	}
	got := run(t, "-C", origin, "show", "main:shipwerk.yml")
	if !strings.HasPrefix(got, "# ours\n") || !strings.Contains(got, "port: 8080") || !strings.Contains(got, "viewBox") {
		t.Errorf("manifest:\n%s", got)
	}
}

// A manifest nobody can read is left alone, and the vision still gets there.
func TestPublishBrokenManifest(t *testing.T) {
	origin, repo := setup(t)
	push(t, origin, "shipwerk.yml", "a: [\n")
	note, err := Publish(context.Background(), repo, "v", manifest.Meta{Name: "App"})
	if err != nil || !strings.Contains(note, "VISION.md was committed") || !strings.Contains(note, "shipwerk.yml wasn't updated") {
		t.Errorf("%q %v", note, err)
	}
	if got := run(t, "-C", origin, "show", "main:shipwerk.yml"); got != "a: [" {
		t.Errorf("manifest: %q", got)
	}
}

// What people put in shipwerk.yml reaches the project, without touching the
// checkout's remote-tracking branch.
func TestSync(t *testing.T) {
	ctx := context.Background()
	origin, repo := setup(t)
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SeedExample(ctx); err != nil {
		t.Fatal(err)
	}
	repos, _ := st.Repositories(ctx, 1)
	s := &Syncer{Store: st, ActorID: 1}
	if err := s.Project(ctx, 1); err != nil {
		t.Errorf("not cloned: %v", err)
	}
	if err := st.SetCheckout(ctx, repos[0].ID, repo.LocalPath, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Project(ctx, 1); err != nil {
		t.Errorf("no manifest: %v", err)
	}
	before := run(t, "-C", repo.LocalPath, "rev-parse", "origin/main")
	data, _ := manifest.Update(nil, manifest.Meta{Icon: icon, TestCmd: "make test"})
	push(t, origin, "shipwerk.yml", string(data))
	s.All(ctx)
	if p, _ := st.Project(ctx, 1); p.Icon != icon {
		t.Errorf("icon %q, failed %v", p.Icon, s.failed)
	}
	if after := run(t, "-C", repo.LocalPath, "rev-parse", "origin/main"); after != before {
		t.Error("origin/main moved")
	}
	if got, _ := st.Repositories(ctx, 1); repos[0].TestCmd == "" && got[0].TestCmd != "make test" {
		t.Errorf("test command %q", got[0].TestCmd)
	}
}
