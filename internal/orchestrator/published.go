package orchestrator

import (
	"context"
	"fmt"

	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/store"
)

// People also work on a job's pull request on GitHub: they update its
// branch or merge it while the job still has commits it hasn't pushed.

// afterMerge continues a job whose pull request was merged on GitHub before
// the job's latest commits were pushed. When the default branch has all of
// the job's work, the job is done. Otherwise the default branch is merged
// into the job's branch, and what remains gets a pull request of its own:
// ok is false once the branch is ready to be pushed for it.
func (o *Orchestrator) afterMerge(ctx context.Context, s *step, pr github.PR) (outcome, bool) {
	j := s.j
	if _, err := git(ctx, j.Worktree, "fetch", "--quiet", "origin"); err != nil {
		return transient(j, "fetching "+o.base(s), fmt.Errorf("%s", github.Redact(err.Error()))), true
	}
	target, err := git(ctx, j.Worktree, "rev-parse", "--verify", "origin/"+o.base(s)+"^{commit}")
	if err != nil {
		return fail(j, err.Error()), true
	}
	want, err := git(ctx, j.Worktree, "rev-parse", target+"^{tree}")
	if err != nil {
		return fail(j, err.Error()), true
	}
	// Nothing is left when merging the branch wouldn't change the default
	// branch (an error here is a conflict, so something is).
	if tree, err := git(ctx, j.Worktree, "merge-tree", "--write-tree", target, "HEAD"); err == nil && tree == want {
		if err := s.update(ctx, store.JobFields{"merge_commit": pr.MergeCommitSHA}); err != nil {
			return fail(j, err.Error()), true
		}
		s.cleanup(ctx)
		return done(fmt.Sprintf("Pull request #%d was merged on GitHub.", pr.Number)), true
	}
	if _, err := git(ctx, j.Worktree, "merge-base", "--is-ancestor", target, "HEAD"); err != nil {
		return o.mergeIn(ctx, s, target, o.base(s), "The branch",
			fmt.Sprintf("Pull request #%d was merged on GitHub before the latest commits were pushed. Merged %s (%s) into the branch; the rest is tested and reviewed again and gets a new pull request.",
				pr.Number, o.base(s), short(target))), true
	}
	s.logf("Pull request #%d was merged without the latest commits; they get a new one", pr.Number)
	if err := s.update(ctx, store.JobFields{"pr_number": 0, "pr_url": "", "pr_state": ""}); err != nil {
		return fail(j, err.Error()), true
	}
	return outcome{}, false
}

// takeRemote merges commits others added to the job's branch on GitHub into
// the worktree, after a push was refused because of them. A branch that no
// longer has what the job pushed was rewritten, and one that conflicts
// needs a choice: both are left to a person.
func (o *Orchestrator) takeRemote(ctx context.Context, s *step, refused string) outcome {
	j := s.j
	byHand := wait(j, "Push rejected: the branch changed on the remote. Check it, then retry. ("+refused+")")
	if j.CIHead == "" {
		return byHand // the job never pushed it
	}
	// The default branch too: it may have been merged into the branch.
	if _, err := git(ctx, j.Worktree, "fetch", "--quiet", "origin"); err != nil {
		return transient(j, "fetching the changed branch", fmt.Errorf("%s", github.Redact(err.Error())))
	}
	if _, err := git(ctx, j.Worktree, "fetch", "--quiet", "origin", "refs/heads/"+j.Branch); err != nil {
		return transient(j, "fetching the changed branch", fmt.Errorf("%s", github.Redact(err.Error())))
	}
	remote, err := git(ctx, j.Worktree, "rev-parse", "FETCH_HEAD")
	if err != nil {
		return fail(j, err.Error())
	}
	if _, err := git(ctx, j.Worktree, "merge-base", "--is-ancestor", j.CIHead, remote); err != nil {
		return byHand
	}
	if _, err := git(ctx, j.Worktree, "merge", "--quiet", "--no-edit", remote); err != nil {
		git(context.WithoutCancel(ctx), j.Worktree, "merge", "--abort")
		return wait(j, fmt.Sprintf("The branch got other commits on GitHub (%s) that conflict with the job's own. Resolve it, then retry.", short(remote)))
	}
	if err := s.recordCode(ctx); err != nil {
		return fail(j, err.Error())
	}
	return back(store.StageTest, fmt.Sprintf("The branch got other commits on GitHub (%s), so they were merged with the job's own; testing and reviewing it again.", short(remote)))
}
