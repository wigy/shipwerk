package checkout

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

func run(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// remote makes a repository with one commit and returns its URL and commit.
func remote(t *testing.T, dir string) (url, commit string) {
	run(t, "init", "-q", "-b", "main", dir)
	run(t, "-C", dir, "commit", "-q", "--allow-empty", "-m", filepath.Base(dir))
	return "file://" + dir, run(t, "-C", dir, "rev-parse", "HEAD")
}

func setup(t *testing.T) (*Checkouts, string) {
	t.Helper()
	tmp := t.TempDir()
	st, err := store.Open(context.Background(), filepath.Join(tmp, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.SeedExample(context.Background()); err != nil {
		t.Fatal(err)
	}
	return &Checkouts{Store: st, Dir: filepath.Join(tmp, "repos")}, tmp
}

func add(t *testing.T, c *Checkouts, name, url string) store.Repository {
	t.Helper()
	id, err := c.Store.AddRepository(context.Background(), store.Repository{ProjectID: 1, Name: name, URL: url, DefaultBranch: "main"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := c.Store.Repository(context.Background(), 1, id)
	return r
}

func TestEnsure(t *testing.T) {
	ctx := context.Background()
	c, tmp := setup(t)
	one, oneHead := remote(t, filepath.Join(tmp, "one"))
	two, twoHead := remote(t, filepath.Join(tmp, "two"))
	r := add(t, c, "app", one)
	if s := c.State(r); s != Missing {
		t.Errorf("new: %s", s)
	}

	// Callers at the same time share one clone.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Ensure(ctx, 1, r.ID); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	r, _ = c.Store.Repository(ctx, 1, r.ID)
	if r.LocalPath != filepath.Join(c.Dir, "p1-app") || c.State(r) != OK || run(t, "-C", r.LocalPath, "rev-parse", "origin/main") != oneHead {
		t.Fatalf("cloned: %+v", r)
	}

	// The folder disappears: cloned again.
	os.RemoveAll(r.LocalPath)
	if c.State(r) != Missing {
		t.Error("a missing folder isn't seen")
	}
	if r, _ = c.Ensure(ctx, 1, r.ID); c.State(r) != OK {
		t.Fatalf("not cloned again: %+v", r)
	}

	// A wrong URL is an error and leaves the checkout; a right one is followed.
	r.URL = "file://" + filepath.Join(tmp, "missing")
	c.Store.UpdateRepository(ctx, r, 1)
	r, err := c.Ensure(ctx, 1, r.ID)
	if err == nil || c.State(r) != Failed || run(t, "-C", r.LocalPath, "remote", "get-url", "origin") != one {
		t.Fatalf("wrong URL: %v %+v", err, r)
	}
	r.URL = two
	c.Store.UpdateRepository(ctx, r, 1)
	r, err = c.Ensure(ctx, 1, r.ID)
	if err != nil || c.State(r) != OK || run(t, "-C", r.LocalPath, "remote", "get-url", "origin") != two || run(t, "-C", r.LocalPath, "rev-parse", "origin/main") != twoHead {
		t.Fatalf("new URL: %v %+v", err, r)
	}

	// A new repository with the old name of a renamed one gets its own folder.
	r.Name = "renamed"
	c.Store.UpdateRepository(ctx, r, 1)
	other := add(t, c, "app", one)
	if other, err = c.Ensure(ctx, 1, other.ID); err != nil || other.LocalPath == r.LocalPath {
		t.Fatalf("shared folder: %v %+v", err, other)
	}
	if left, _ := filepath.Glob(filepath.Join(c.Dir, ".*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// A checkout made by hand keeps its origin, however that is written, until
// the repository's URL changes.
func TestAdopt(t *testing.T) {
	ctx := context.Background()
	c, tmp := setup(t)
	one, _ := remote(t, filepath.Join(tmp, "one"))
	two, _ := remote(t, filepath.Join(tmp, "two"))
	local := filepath.Join(tmp, "mine")
	run(t, "clone", "-q", one, local)
	r := add(t, c, "app", "https://example.invalid/o/one")
	c.Store.SetCheckout(ctx, r.ID, local, "")
	r, err := c.Ensure(ctx, 1, r.ID)
	if err != nil || r.LocalPath != local || run(t, "-C", local, "remote", "get-url", "origin") != one {
		t.Fatalf("adopted: %v %+v", err, r)
	}
	r.URL = two
	c.Store.UpdateRepository(ctx, r, 1)
	if _, err = c.Ensure(ctx, 1, r.ID); err != nil || run(t, "-C", local, "remote", "get-url", "origin") != two {
		t.Fatalf("followed: %v", err)
	}
}

func TestStartFailure(t *testing.T) {
	ctx := context.Background()
	c, tmp := setup(t)
	r := add(t, c, "app", "file://"+filepath.Join(tmp, "app"))
	c.Start(1, r.ID)
	for i := 0; c.State(r) != Failed; i++ {
		if i == 500 {
			t.Fatal("no failure")
		}
		time.Sleep(10 * time.Millisecond)
		r, _ = c.Store.Repository(ctx, 1, r.ID)
	}
	// Once it exists, trying again clears the error.
	remote(t, filepath.Join(tmp, "app"))
	if r, err := c.Ensure(ctx, 1, r.ID); err != nil || r.CheckoutError != "" || c.State(r) != OK {
		t.Fatalf("after the fix: %v %+v", err, r)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	os.RemoveAll(c.Dir)
	if _, err := c.Ensure(cancelled, 1, r.ID); err == nil {
		t.Error("a cancelled run succeeded")
	}
	if r, _ = c.Store.Repository(ctx, 1, r.ID); r.CheckoutError != "" {
		t.Errorf("a cancellation was stored: %s", r.CheckoutError)
	}
	var none *Checkouts
	none.Start(1, r.ID)
	if _, err := none.Ensure(ctx, 1, r.ID); err == nil {
		t.Error("nil Checkouts cloned")
	}
}
