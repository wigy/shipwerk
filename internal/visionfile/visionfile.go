// Package visionfile publishes a project's vision to its repository: after
// planning, the vision is committed as VISION.md in the root of the default
// branch and pushed.
package visionfile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/store"
)

// Name is the file's path in the repository.
const Name = "VISION.md"

const (
	timeout  = 3 * time.Minute // for everything, retries included
	attempts = 3               // when others push at the same time
)

// Choose picks the repository that gets the vision: the first with an agent
// checkout, else the first. ok is false without repositories.
func Choose(repos []store.Repository) (r store.Repository, ok bool) {
	for _, r := range repos {
		if r.LocalPath != "" {
			return r, true
		}
	}
	if len(repos) == 0 {
		return r, false
	}
	return repos[0], true
}

// Publish commits the vision as VISION.md on top of repo's default branch
// and pushes it; in an empty repository it is the first commit. The commit
// is made in the agent checkout without touching its index, files or
// branches. It returns what happened, for people. A file that is already up
// to date makes no commit.
func Publish(ctx context.Context, repo store.Repository, vision string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	vision = strings.TrimRight(vision, "\n") + "\n"
	var err error
	for range attempts {
		var commit string
		var pushed bool
		commit, pushed, err = publish(ctx, repo, vision)
		if err == nil && commit == "" {
			return fmt.Sprintf("%s in %s is up to date.", Name, repo.Name), nil
		}
		if err == nil {
			return fmt.Sprintf("%s was committed to %s (%s) and pushed: %.12s.", Name, repo.Name, repo.DefaultBranch, commit), nil
		}
		if !pushed || ctx.Err() != nil {
			break // only a refused push is worth another try
		}
	}
	return "", errors.New(github.Redact(err.Error()))
}

// publish makes and pushes one commit. commit is empty when nothing
// changed; pushing tells whether an error came from the push.
func publish(ctx context.Context, repo store.Repository, vision string) (commit string, pushing bool, err error) {
	g := func(stdin string, env []string, args ...string) (string, error) {
		return git(ctx, repo.LocalPath, stdin, env, args...)
	}
	if _, err := g("", nil, "fetch", "--quiet", "origin"); err != nil {
		return "", false, err
	}
	base, err := g("", nil, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+repo.DefaultBranch+"^{commit}")
	if err != nil {
		heads, err := g("", nil, "ls-remote", "--heads", "origin")
		if err != nil {
			return "", false, err
		}
		if heads != "" {
			return "", false, fmt.Errorf("the repository has no branch %s", repo.DefaultBranch)
		}
		base = "" // an empty repository
	}
	blob, err := g(vision, nil, "hash-object", "-w", "--stdin")
	if err != nil {
		return "", false, err
	}
	msg := "Add " + Name
	if base != "" {
		if old, err := g("", nil, "rev-parse", "--verify", "--quiet", base+":"+Name); err == nil {
			if old == blob {
				return "", false, nil
			}
			msg = "Update " + Name
		}
	}
	tmp, err := os.MkdirTemp("", "shipwerk-vision-")
	if err != nil {
		return "", false, err
	}
	defer os.RemoveAll(tmp)
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}
	parent := []string{}
	if base != "" {
		parent = []string{"-p", base}
		if _, err := g("", index, "read-tree", base); err != nil {
			return "", false, err
		}
	}
	if _, err := g("", index, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+Name); err != nil {
		return "", false, err
	}
	tree, err := g("", index, "write-tree")
	if err != nil {
		return "", false, err
	}
	commit, err = g(msg+"\n\nThe project's vision in Shipwerk, as of its latest planning run.\n", nil,
		append([]string{"-c", "user.name=Shipwerk", "-c", "user.email=shipwerk@localhost", "commit-tree", tree}, parent...)...)
	if err != nil {
		return "", false, err
	}
	if _, err := g("", nil, "push", "--quiet", "origin", commit+":refs/heads/"+repo.DefaultBranch); err != nil {
		return "", true, err
	}
	return commit, true, nil
}

func git(ctx context.Context, dir, stdin string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), env...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.WaitDelay = 5 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		name := args[0]
		if name == "-c" {
			name = "commit-tree"
		}
		return "", fmt.Errorf("git %s: %v: %s", name, err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}
