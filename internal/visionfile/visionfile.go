// Package visionfile publishes a project's vision to its repository: after
// planning, the vision is committed as VISION.md in the root of the default
// branch and pushed, together with the project's manifest, shipwerk.yml. The
// other way, Syncer brings what people change in the manifest to Shipwerk.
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

	"github.com/wigy/shipwerk/internal/gitfetch"
	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/manifest"
	"github.com/wigy/shipwerk/internal/store"
)

// Name is the file's path in the repository.
const Name = "VISION.md"

const (
	timeout  = 3 * time.Minute // for everything, retries included
	attempts = 3               // when others push at the same time
)

// Publish commits the vision as VISION.md, and what Shipwerk knows about the
// project (meta) in shipwerk.yml, on top of repo's default branch and pushes
// it; in an empty repository it is the first commit. A repository that only
// has a qa-runner.yml, the manifest's old name, gets it renamed. The commit
// is made in the agent checkout without touching its index, files or
// branches. It returns what happened, for people. Files that are already up
// to date make no commit; a manifest that can't be read is left alone.
func Publish(ctx context.Context, repo store.Repository, vision string, meta manifest.Meta) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	vision = strings.TrimRight(vision, "\n") + "\n"
	var err error
	for range attempts {
		var c commit
		c, err = publish(ctx, repo, vision, meta)
		if err == nil {
			note := fmt.Sprintf("%s and %s in %s are up to date.", Name, manifest.FileName, repo.Name)
			if c.id != "" {
				was := "was"
				if len(c.files) > 1 {
					was = "were"
				}
				note = fmt.Sprintf("%s %s committed to %s (%s) and pushed: %.12s.", strings.Join(c.files, " and "), was, repo.Name, repo.DefaultBranch, c.id)
			}
			if c.problem != "" {
				note += " " + manifest.FileName + " wasn't updated: " + c.problem + "."
			}
			return github.Redact(note), nil
		}
		if !c.pushing || ctx.Err() != nil {
			break // only a refused push is worth another try
		}
	}
	return "", errors.New(github.Redact(err.Error()))
}

// commit is what publish did.
type commit struct {
	id      string   // empty when nothing changed
	files   []string // the files it changed
	pushing bool     // an error came from the push
	problem string   // why the manifest was left alone
}

// publish makes and pushes one commit.
func publish(ctx context.Context, repo store.Repository, vision string, meta manifest.Meta) (c commit, err error) {
	g := func(stdin string, env []string, args ...string) (string, error) {
		return git(ctx, repo.LocalPath, stdin, env, args...)
	}
	if _, err := g("", nil, "fetch", "--quiet", "origin"); err != nil {
		return c, err
	}
	base, err := g("", nil, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+repo.DefaultBranch+"^{commit}")
	if err != nil {
		heads, err := g("", nil, "ls-remote", "--heads", "origin")
		if err != nil {
			return c, err
		}
		if heads != "" {
			return c, fmt.Errorf("the repository has no branch %s", repo.DefaultBranch)
		}
		base = "" // an empty repository
	}
	tmp, err := os.MkdirTemp("", "shipwerk-vision-")
	if err != nil {
		return c, err
	}
	defer os.RemoveAll(tmp)
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}
	parent := []string{}
	if base != "" {
		parent = []string{"-p", base}
		if _, err := g("", index, "read-tree", base); err != nil {
			return c, err
		}
	}
	verb := "Update"
	put := func(name, content string) error {
		blob, err := g(content, nil, "hash-object", "-w", "--stdin")
		if err != nil {
			return err
		}
		old := ""
		if base != "" {
			old, _ = g("", nil, "rev-parse", "--verify", "--quiet", base+":"+name)
		}
		if old == blob {
			return nil
		}
		if old == "" && len(c.files) == 0 {
			verb = "Add"
		}
		c.files = append(c.files, name)
		_, err = g("", index, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+name)
		return err
	}
	if err := put(Name, vision); err != nil {
		return c, err
	}
	old, from, err := readManifest(ctx, repo.LocalPath, base)
	if err != nil {
		return c, err
	}
	if data, err := manifest.Update([]byte(old), meta); err != nil {
		c.problem = err.Error()
	} else {
		if err := put(manifest.FileName, string(data)); err != nil {
			return c, err
		}
		if from == manifest.OldFileName {
			if _, err := g("", index, "update-index", "--force-remove", manifest.OldFileName); err != nil {
				return c, err
			}
		}
	}
	if len(c.files) == 0 {
		return c, nil
	}
	tree, err := g("", index, "write-tree")
	if err != nil {
		return c, err
	}
	msg := verb + " " + strings.Join(c.files, " and ") + "\n\nThe project's vision and settings in Shipwerk, as of its latest planning run.\n"
	id, err := g(msg, nil,
		append([]string{"-c", "user.name=Shipwerk", "-c", "user.email=shipwerk@localhost", "commit-tree", tree}, parent...)...)
	if err != nil {
		return c, err
	}
	if _, err := g("", nil, "push", "--quiet", "origin", id+":refs/heads/"+repo.DefaultBranch); err != nil {
		c.pushing = true
		return c, err
	}
	c.id = id
	return c, nil
}

// readManifest returns the manifest in a commit and the name it has there;
// both are empty when there is none.
func readManifest(ctx context.Context, dir, commit string) (data, name string, err error) {
	if commit == "" {
		return "", "", nil
	}
	for _, name := range []string{manifest.FileName, manifest.OldFileName} {
		if _, err := git(ctx, dir, "", nil, "rev-parse", "--verify", "--quiet", commit+":"+name); err != nil {
			continue
		}
		data, err := git(ctx, dir, "", nil, "cat-file", "blob", commit+":"+name)
		return data + "\n", name, err
	}
	return "", "", nil
}

func git(ctx context.Context, dir, stdin string, env []string, args ...string) (string, error) {
	return gitfetch.Retry(ctx, args, func() (string, error) { return runGit(ctx, dir, stdin, env, args...) })
}

func runGit(ctx context.Context, dir, stdin string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), env...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.WaitDelay = 5 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		for len(args) > 2 && args[0] == "-c" {
			args = args[2:]
		}
		name := args[0]
		return "", fmt.Errorf("git %s: %v: %s", name, err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}
