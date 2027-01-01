// Package checkout keeps the agent checkouts: Shipwerk's own clone of each
// repository, which job worktrees, copies of the code for agents,
// deployments and release tags are made from. Nobody sets them up: whatever
// needs a repository's code calls Ensure.
package checkout

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wigy/shipwerk/internal/gitfetch"
	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/store"
)

// timeout bounds one clone or fetch.
const timeout = 10 * time.Minute

// urlKey is the checkout's Git setting with the repository URL it was made
// from or last followed. It is compared instead of origin's URL, which may
// be written differently (ssh or https).
const urlKey = "shipwerk.url"

// Checkouts makes and keeps agent checkouts. A nil one makes none: Ensure
// then only accepts a repository that has a checkout.
type Checkouts struct {
	Store *store.Store
	// Dir is where repositories are cloned; default
	// ~/.local/share/shipwerk/repos.
	Dir string

	mu    sync.Mutex
	locks map[int64]chan struct{} // per repository, held while its checkout is worked on
	busy  map[int64]int           // background runs per repository
}

// States of a checkout, for people.
const (
	OK      = "ok"
	Cloning = "cloning"
	Failed  = "failed"
	Missing = "missing" // not cloned yet, or the folder is gone
)

// State tells how r's checkout is.
func (c *Checkouts) State(r store.Repository) string {
	if c != nil {
		c.mu.Lock()
		busy := c.busy[r.ID] > 0
		c.mu.Unlock()
		if busy {
			return Cloning
		}
	}
	switch {
	case r.CheckoutError != "":
		return Failed
	case !exists(r.LocalPath):
		return Missing
	}
	return OK
}

// Start runs Ensure in the background; its outcome is stored with the
// repository.
func (c *Checkouts) Start(projectID, repoID int64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.busy == nil {
		c.busy = map[int64]int{}
	}
	c.busy[repoID]++
	c.mu.Unlock()
	go func() {
		defer func() {
			c.mu.Lock()
			c.busy[repoID]--
			c.mu.Unlock()
		}()
		if _, err := c.Ensure(context.Background(), projectID, repoID); err != nil {
			log.Printf("checkout of repository %d (project %d): %v", repoID, projectID, err)
		}
	}()
}

// lock waits for the repository's turn; the caller calls the returned
// function when done.
func (c *Checkouts) lock(ctx context.Context, repoID int64) (func(), error) {
	c.mu.Lock()
	if c.locks == nil {
		c.locks = map[int64]chan struct{}{}
	}
	l := c.locks[repoID]
	if l == nil {
		l = make(chan struct{}, 1)
		c.locks[repoID] = l
	}
	c.mu.Unlock()
	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Ensure returns the repository with a usable checkout: it clones it the
// first time and when the folder is gone, and follows a changed URL. A
// failure is stored with the repository, except a cancellation.
func (c *Checkouts) Ensure(ctx context.Context, projectID, repoID int64) (store.Repository, error) {
	if c == nil {
		return store.Repository{}, errors.New("this server can't clone repositories")
	}
	unlock, err := c.lock(ctx, repoID)
	if err != nil {
		return store.Repository{}, err
	}
	defer unlock()
	r, err := c.Store.Repository(ctx, projectID, repoID)
	if err != nil {
		return r, err
	}
	path, err := c.ensure(ctx, r)
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	msg := ""
	if err != nil {
		path, msg = r.LocalPath, github.Redact(err.Error())
		err = errors.New(msg)
	}
	if path != r.LocalPath || msg != r.CheckoutError {
		if serr := c.Store.SetCheckout(ctx, r.ID, path, msg); serr != nil {
			return r, serr
		}
		r.LocalPath, r.CheckoutError = path, msg
	}
	return r, err
}

func (c *Checkouts) ensure(ctx context.Context, r store.Repository) (string, error) {
	if usable(ctx, r.LocalPath) {
		c.Adopt(ctx, r)
		return r.LocalPath, follow(ctx, r.LocalPath, r.URL)
	}
	path, err := c.path(ctx, r)
	if err != nil {
		return "", err
	}
	if usable(ctx, path) { // left by a repository removed from the project, say
		return path, follow(ctx, path, r.URL)
	}
	if entries, err := os.ReadDir(path); err == nil && len(entries) > 0 {
		return "", fmt.Errorf("%s exists and is not a Git checkout", path)
	}
	return path, clone(ctx, r.URL, path)
}

// path is where r is cloned: p<project>-<name>, with the id added when a
// renamed repository still uses that folder.
func (c *Checkouts) path(ctx context.Context, r store.Repository) (string, error) {
	dir := c.Dir
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".local", "share", "shipwerk", "repos")
	}
	path := filepath.Join(dir, fmt.Sprintf("p%d-%s", r.ProjectID, r.Name))
	repos, err := c.Store.Repositories(ctx, r.ProjectID)
	if err != nil {
		return "", err
	}
	for _, o := range repos {
		if o.ID != r.ID && o.LocalPath == path {
			return fmt.Sprintf("%s-%d", path, r.ID), nil
		}
	}
	return path, nil
}

// Adopt notes r's URL in a checkout that has none noted (one made by a
// person or an older version), so that a later change is seen. Call it
// before changing a repository's URL.
func (c *Checkouts) Adopt(ctx context.Context, r store.Repository) {
	if c == nil || !exists(r.LocalPath) {
		return
	}
	if _, err := git(ctx, r.LocalPath, "config", "--get", urlKey); err != nil {
		git(ctx, r.LocalPath, "config", urlKey, r.URL)
	}
}

// follow points the checkout at url if it was made from another one. It
// fetches from there first, so a wrong URL changes nothing.
func follow(ctx context.Context, path, url string) error {
	noted, err := git(ctx, path, "config", "--get", urlKey)
	if err != nil {
		noted, _ = git(ctx, path, "config", "--get", "remote.origin.url")
	}
	if noted != url {
		if _, err := git(ctx, path, "fetch", "--quiet", "--prune", "--", url, "+refs/heads/*:refs/remotes/origin/*"); err != nil {
			return fmt.Errorf("fetching from the new URL: %w", err)
		}
		if _, err := git(ctx, path, "remote", "set-url", "origin", url); err != nil {
			return err
		}
	}
	if noted != url || err != nil {
		_, err := git(ctx, path, "config", urlKey, url)
		return err
	}
	return nil
}

// exists reports whether path is the root of a Git checkout (.git is a
// directory, or a file for a linked worktree).
func exists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(path, ".git"))
	return err == nil
}

func usable(ctx context.Context, path string) bool {
	if !exists(path) {
		return false
	}
	_, err := git(ctx, path, "rev-parse", "--git-dir")
	return err == nil
}

// clone clones url into path through a temporary sibling, so an interrupted
// clone leaves no half checkout behind.
func clone(ctx context.Context, url, path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(dir, "."+filepath.Base(path)+".clone-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if _, err := git(ctx, dir, "clone", "--quiet", "--", url, tmp); err != nil {
		return err
	}
	if _, err := git(ctx, tmp, "config", urlKey, url); err != nil {
		return err
	}
	os.Remove(path) // an empty directory, if any
	return os.Rename(tmp, path)
}

// Remote is what a repository's server says about its branches.
type Remote struct {
	Default  string // the branch HEAD points to; empty when it has none
	Branches []string
}

// lookTimeout bounds asking a remote for its branches: a person waits.
const lookTimeout = 30 * time.Second

// Look asks the repository at url for its branches, without cloning it.
func (c *Checkouts) Look(ctx context.Context, url string) (Remote, error) {
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	out, err := git(ctx, os.TempDir(), "ls-remote", "--symref", "--", url, "HEAD", "refs/heads/*")
	if ctx.Err() == context.DeadlineExceeded {
		return Remote{}, errors.New("it didn't answer in time")
	}
	if err != nil {
		return Remote{}, errors.New(github.Redact(err.Error()))
	}
	var r Remote
	for _, line := range strings.Split(out, "\n") {
		left, ref, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok {
			continue // a warning from ssh, say
		}
		if target, ok := strings.CutPrefix(left, "ref: refs/heads/"); ok && ref == "HEAD" {
			r.Default = target
		} else if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
			r.Branches = append(r.Branches, name)
		}
	}
	if !slices.Contains(r.Branches, r.Default) {
		r.Default = "" // HEAD points to a branch that doesn't exist
	}
	return r, nil
}

// Check refuses (store.ValidationError) a branch the repository doesn't
// have, naming the one it uses. An empty repository has no branch to be
// wrong about.
func (r Remote) Check(branch string) error {
	if len(r.Branches) == 0 || slices.Contains(r.Branches, branch) {
		return nil
	}
	msg := fmt.Sprintf("default branch: the repository has no branch %q", branch)
	if r.Default != "" {
		msg += fmt.Sprintf("; its default branch is %q", r.Default)
	}
	return store.ValidationError(msg)
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitfetch.Retry(ctx, args, func() (string, error) { return runGit(ctx, dir, args...) })
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	// Fail instead of asking for a password, in a terminal or a window.
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=")
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}
