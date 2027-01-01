package agentkit

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/gitfetch"
	"github.com/wigy/shipwerk/internal/store"
)

// Code is a read-only copy of a project's repositories for one agent run:
// the default branch of each repository with an agent checkout, as
// exported by git archive (no .git, so only what is merged).
type Code struct {
	Dir   string   // the agent's working directory
	Notes []string // one line per repository, for the prompt
	// Repos is where each exported repository is, by name.
	Repos map[string]string
}

// Remove deletes the copy.
func (c Code) Remove() { os.RemoveAll(c.Dir) }

// Snapshot exports the repositories' default branches into a new temporary
// directory: one repository goes in the directory itself (so its CLAUDE.md
// applies), several in a folder each. A repository that can't be exported
// is noted and skipped; the run goes on without its code.
func Snapshot(ctx context.Context, repos []store.Repository) (Code, error) {
	dir, err := os.MkdirTemp("", "shipwerk-code-")
	if err != nil {
		return Code{}, err
	}
	c := Code{Dir: dir, Repos: map[string]string{}}
	for _, r := range repos {
		target, where := dir, "the working directory"
		if len(repos) > 1 {
			target, where = filepath.Join(dir, r.Name), "./"+r.Name
		}
		commit, note, err := export(ctx, r, target)
		if err != nil {
			c.Notes = append(c.Notes, fmt.Sprintf("- %s: no code available (%s)", r.Name, err))
			continue
		}
		c.Repos[r.Name] = target
		line := fmt.Sprintf("- %s: %s at commit %s, in %s; ", r.Name, r.DefaultBranch, commit, where)
		if cmd := strings.TrimSpace(r.TestCmd); cmd != "" {
			line += fmt.Sprintf("its test command is `%s`", cmd)
		} else {
			line += "no test command is set in Shipwerk"
		}
		if note != "" {
			line += " (" + note + ")"
		}
		c.Notes = append(c.Notes, line)
	}
	return c, nil
}

// export writes the default branch of r's agent checkout into target and
// returns the commit, with a note when it may be out of date.
func export(ctx context.Context, r store.Repository, target string) (commit, note string, err error) {
	if r.CheckoutError != "" {
		return "", "", errors.New("cloning it failed: " + r.CheckoutError)
	}
	if r.LocalPath == "" {
		return "", "", errors.New("the repository isn't cloned yet")
	}
	if _, err := Git(ctx, r.LocalPath, "rev-parse", "--git-dir"); err != nil {
		return "", "", errors.New("the agent checkout is not a Git checkout")
	}
	fctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	_, ferr := Git(fctx, r.LocalPath, "fetch", "--quiet", "origin")
	cancel()
	if ferr != nil {
		note = "fetching failed, so this is the last fetched state"
	}
	commit, err = Git(ctx, r.LocalPath, "rev-parse", "--verify", "--quiet", "origin/"+r.DefaultBranch+"^{commit}")
	if err != nil {
		return "", "", fmt.Errorf("no branch origin/%s in the agent checkout", r.DefaultBranch)
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return "", "", err
	}
	cmd := exec.CommandContext(ctx, "git", "-C", r.LocalPath, "archive", "--format=tar", commit)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", "", err
	}
	if err := cmd.Start(); err != nil {
		return "", "", err
	}
	xerr := untar(out, target)
	io.Copy(io.Discard, out)
	if err := cmd.Wait(); err != nil {
		return "", "", fmt.Errorf("git archive: %v", err)
	}
	if xerr != nil {
		return "", "", xerr
	}
	return commit[:12], note, nil
}

// untar writes the archive's directories and regular files under dir;
// anything else (links) and any path leaving dir is skipped.
func untar(r io.Reader, dir string) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(h.Name)
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			continue
		}
		path := filepath.Join(dir, name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(path, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		}
	}
}

// Git runs git in dir and returns its trimmed output.
func Git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitfetch.Retry(ctx, args, func() (string, error) { return runGit(ctx, dir, args...) })
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}
