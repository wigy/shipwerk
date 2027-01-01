package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/gitfetch"
	"github.com/wigy/shipwerk/internal/store"
)

// step is one stage step of a job, with what stages share.
type step struct {
	o    *Orchestrator
	j    store.Job
	repo store.Repository
}

// load finds the job's repository and makes sure it is cloned. A non-empty outcome ends the step.
func (s *step) load(ctx context.Context) outcome {
	repo, err := s.o.store.Repository(context.WithoutCancel(ctx), s.j.ProjectID, s.j.RepositoryID)
	if err != nil {
		return fail(s.j, "repository: "+err.Error())
	}
	if s.o.Checkouts != nil {
		name := repo.Name
		if repo, err = s.o.Checkouts.Ensure(ctx, s.j.ProjectID, s.j.RepositoryID); err != nil {
			return wait(s.j, "Cloning repository "+name+" failed: "+err.Error()+". Check its URL in the project settings and Shipwerk's access to it, then retry.")
		}
	}
	if repo.LocalPath == "" {
		return wait(s.j, "Repository "+repo.Name+" isn't cloned yet. Retry.")
	}
	s.repo = repo
	return outcome{}
}

func (s *step) logf(format string, args ...any) {
	s.o.store.AppendJobLog(context.Background(), s.j.ID,
		s.o.Now().UTC().Format("15:04:05")+" "+fmt.Sprintf(format, args...)+"\n")
}

// update sets job fields and keeps s.j in step for the fields it reads.
func (s *step) update(ctx context.Context, f store.JobFields) error {
	if err := s.o.store.UpdateJob(context.WithoutCancel(ctx), s.j.ID, f); err != nil {
		return err
	}
	j, err := s.o.store.JobByID(context.WithoutCancel(ctx), s.j.ID)
	if err == nil {
		s.j = j
	}
	return err
}

// git runs git in dir.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitfetch.Retry(ctx, args, func() (string, error) { return runGit(ctx, dir, args...) })
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

func (s *step) checkout() string { return s.repo.LocalPath }

// worktree makes sure the job's worktree exists on its branch: the first
// time from the default branch, later from the branch (e.g. after the
// worktree was removed). It leaves no uncommitted changes behind, so an
// attempt interrupted by a restart starts clean.
func (s *step) worktree(ctx context.Context) error {
	j := s.j
	if j.Worktree != "" {
		if _, err := os.Stat(j.Worktree); err == nil {
			if _, err := git(ctx, j.Worktree, "rev-parse", "--verify", "HEAD"); err == nil {
				return s.clean(ctx)
			}
		}
	}
	co := s.checkout()
	wt := j.Worktree
	if wt == "" {
		wt = filepath.Join(s.o.WorktreeRoot, fmt.Sprintf("p%d-%s", j.ProjectID, s.repo.Name), fmt.Sprintf("job-%d", j.ID))
	}
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		return err
	}
	if orphaned(wt) {
		s.logf("The checkout of %s was made anew; replacing the worktree that belonged to the old one", s.repo.Name)
		if err := os.RemoveAll(wt); err != nil {
			return err
		}
	}
	git(ctx, co, "worktree", "prune")
	if j.Branch != "" {
		if _, err := git(ctx, co, "rev-parse", "--verify", "--quiet", "refs/heads/"+j.Branch); err == nil {
			if _, err := git(ctx, co, "worktree", "add", "--quiet", wt, j.Branch); err != nil {
				return err
			}
			s.logf("Worktree %s on existing branch %s", wt, j.Branch)
			return s.o.store.SetJobWorkspace(ctx, j.ID, j.Branch, wt, j.BaseCommit)
		}
	}
	s.logf("Fetching %s in %s", s.repo.URL, co)
	if _, err := git(ctx, co, "fetch", "--quiet", "origin"); err != nil {
		s.logf("Fetch failed, using the local %s: %v", s.repo.DefaultBranch, err)
	}
	if j.Branch != "" { // pushed from a checkout that is gone
		if _, err := git(ctx, co, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+j.Branch); err == nil {
			if _, err := git(ctx, co, "worktree", "add", "--quiet", "--no-track", "-b", j.Branch, wt, "origin/"+j.Branch); err != nil {
				return err
			}
			s.logf("Worktree %s on the pushed branch %s", wt, j.Branch)
			return s.o.store.SetJobWorkspace(ctx, j.ID, j.Branch, wt, j.BaseCommit)
		}
		if j.HeadCommit != "" && j.Stage != store.StageImplement {
			return errors.New("the job's commits were never pushed and are gone with the old checkout; cancel the job and start coding again")
		}
	}
	baseRef := "origin/" + s.repo.DefaultBranch
	if _, err := git(ctx, co, "rev-parse", "--verify", "--quiet", baseRef+"^{commit}"); err != nil {
		baseRef = s.repo.DefaultBranch
	}
	base, err := git(ctx, co, "rev-parse", "--verify", baseRef+"^{commit}")
	if err != nil {
		return fmt.Errorf("no base commit: %w", err)
	}
	branch := BranchName(j.ID, j.SpecTitle)
	if _, err := git(ctx, co, "worktree", "add", "--quiet", "-b", branch, wt, base); err != nil {
		return err
	}
	if err := s.o.store.SetJobWorkspace(ctx, j.ID, branch, wt, base); err != nil {
		return err
	}
	s.j.Branch, s.j.Worktree, s.j.BaseCommit = branch, wt, base
	s.logf("Worktree %s on branch %s from %s (%s)", wt, branch, baseRef, short(base))
	return nil
}

// orphaned reports whether wt is a worktree whose checkout is gone: its .git
// file names a directory that doesn't exist.
func orphaned(wt string) bool {
	b, err := os.ReadFile(filepath.Join(wt, ".git"))
	if err != nil {
		return false
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
	if !ok || !filepath.IsAbs(dir) {
		return false
	}
	_, err = os.Stat(dir)
	return errors.Is(err, os.ErrNotExist)
}

// clean drops uncommitted changes in the worktree.
func (s *step) clean(ctx context.Context) error {
	if status, err := git(ctx, s.j.Worktree, "status", "--porcelain"); err != nil || status == "" {
		return err
	}
	s.logf("Discarding uncommitted changes left by an interrupted attempt")
	if _, err := git(ctx, s.j.Worktree, "reset", "--quiet", "--hard", "HEAD"); err != nil {
		return err
	}
	_, err := git(ctx, s.j.Worktree, "clean", "-fdq")
	return err
}

// head is the worktree's current commit.
func (s *step) head(ctx context.Context) (string, error) {
	return git(ctx, s.j.Worktree, "rev-parse", "HEAD")
}

// recordCode stores the branch's head, commit count and diffstat against the
// base. Once the default branch was merged into the branch, the base is the
// commit merged, so others' changes aren't taken for the job's own.
func (s *step) recordCode(ctx context.Context) error {
	head, err := s.head(ctx)
	if err != nil {
		return err
	}
	base := s.j.BaseCommit
	if mb, err := git(ctx, s.j.Worktree, "merge-base", "origin/"+s.repo.DefaultBranch, "HEAD"); err == nil && mb != "" && mb != head {
		base = mb
	}
	f := store.JobFields{"head_commit": head, "base_commit": base}
	if n, err := git(ctx, s.j.Worktree, "rev-list", "--count", base+"..HEAD"); err == nil {
		f["commits"], _ = strconv.Atoi(n)
	}
	f["diffstat"], _ = git(ctx, s.j.Worktree, "diff", "--stat", base, "HEAD")
	return s.update(ctx, f)
}

// syncFromRemote moves the worktree to the remote branch's head (after
// changes made on GitHub) and records it.
func (s *step) syncFromRemote(ctx context.Context) error {
	// The default branch too: it may have been merged into the branch.
	if _, err := git(ctx, s.j.Worktree, "fetch", "--quiet", "origin"); err != nil {
		return err
	}
	if _, err := git(ctx, s.j.Worktree, "fetch", "--quiet", "origin", s.j.Branch); err != nil {
		return err
	}
	if _, err := git(ctx, s.j.Worktree, "reset", "--quiet", "--hard", "FETCH_HEAD"); err != nil {
		return err
	}
	return s.recordCode(ctx)
}

// cleanup removes the job's worktree and local branch after a merge. Errors
// are logged, never fatal.
func (s *step) cleanup(ctx context.Context) {
	co := s.checkout()
	if s.j.Worktree != "" {
		if _, err := git(ctx, co, "worktree", "remove", "--force", s.j.Worktree); err != nil {
			s.logf("Cleanup: %v", err)
		}
	}
	if s.j.Branch != "" {
		if _, err := git(ctx, co, "branch", "-D", s.j.Branch); err != nil {
			s.logf("Cleanup: %v", err)
		}
	}
}

func short(sha string) string { return sha[:min(12, len(sha))] }

// since is how long ago an ISO timestamp was (0 if unset).
func (s *step) since(ts string) time.Duration {
	t, ok := parseTime(ts)
	if !ok {
		return 0
	}
	return s.o.Now().Sub(t)
}
