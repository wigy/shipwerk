package visionfile

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
	publish := func(vision, want string) {
		t.Helper()
		note, err := Publish(ctx, repo, vision)
		if err != nil || !strings.Contains(note, want) {
			t.Fatalf("note %q, err %v, want %q", note, err, want)
		}
	}
	publish("# Vision\n\nÄ shop.", "committed to app (main) and pushed")
	if got := run(t, "-C", origin, "show", "main:VISION.md"); got != "# Vision\n\nÄ shop." {
		t.Errorf("file %q", got)
	}
	publish("# Vision\n\nÄ shop.\n", "up to date")

	// Someone else pushes; the next vision goes on top of their commit.
	other := filepath.Join(t.TempDir(), "other")
	run(t, "clone", "-q", origin, other)
	run(t, "-C", other, "commit", "-q", "--allow-empty", "-m", "theirs")
	run(t, "-C", other, "push", "-q", "origin", "main")
	publish("# Vision 2", "pushed")
	if got := run(t, "-C", origin, "log", "--format=%an %s", "main"); got != "Shipwerk Update VISION.md\nt theirs\nShipwerk Add VISION.md\nt first" {
		t.Errorf("log:\n%s", got)
	}
	if got := run(t, "-C", origin, "ls-tree", "--name-only", "main"); got != "VISION.md\nmain.go" {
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
		if note, err := Publish(context.Background(), repo, vision); err != nil || !strings.Contains(note, "pushed") {
			t.Fatalf("%q %v", note, err)
		}
	}
	if got := run(t, "-C", origin, "log", "--format=%s", "main"); got != "Update VISION.md\nAdd VISION.md" {
		t.Errorf("log:\n%s", got)
	}
	if got := run(t, "-C", origin, "show", "main:VISION.md"); got != "# Two" {
		t.Errorf("file %q", got)
	}
}

func TestChoose(t *testing.T) {
	a, b := store.Repository{Name: "a"}, store.Repository{Name: "b", LocalPath: "/b"}
	if _, ok := Choose(nil); ok {
		t.Error("chose from nothing")
	}
	if r, ok := Choose([]store.Repository{a, b}); !ok || r.Name != "b" {
		t.Errorf("with a checkout: %+v", r)
	}
	if r, ok := Choose([]store.Repository{a}); !ok || r.Name != "a" {
		t.Errorf("without: %+v", r)
	}
}

func TestPublishProblems(t *testing.T) {
	ctx := context.Background()
	origin, repo := setup(t)
	wrong := repo
	wrong.DefaultBranch = "trunk"
	if _, err := Publish(ctx, wrong, "v"); err == nil || !strings.Contains(err.Error(), "no branch trunk") {
		t.Errorf("missing branch: %v", err)
	}
	hook := filepath.Join(origin, "hooks", "pre-receive")
	os.MkdirAll(filepath.Dir(hook), 0o755)
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho protected branch >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(ctx, repo, "v"); err == nil || !strings.Contains(err.Error(), "protected branch") {
		t.Errorf("refused push: %v", err)
	}
}
