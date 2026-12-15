package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/store"
)

// MaxConflictRounds is how many times a job's merge conflicts go to the
// coding agent before a person decides (Retry allows as many again).
const MaxConflictRounds = 3

// resolveConflict brings a conflicting pull request up to date with the
// default branch. Git merges what it can by itself; real conflicts go to
// the coding agent. Either way the result is new code: it is tested and
// reviewed again.
func (o *Orchestrator) resolveConflict(ctx context.Context, s *step, pr github.PR) outcome {
	j := s.j
	if _, err := git(ctx, j.Worktree, "fetch", "--quiet", "origin"); err != nil {
		return transient(j, "fetching "+pr.BaseRef, fmt.Errorf("%s", github.Redact(err.Error())))
	}
	target, err := git(ctx, j.Worktree, "rev-parse", "--verify", "origin/"+o.base(s)+"^{commit}")
	if err != nil {
		return fail(j, err.Error())
	}
	if _, err := git(ctx, j.Worktree, "merge-base", "--is-ancestor", target, "HEAD"); err == nil {
		// The branch has all of it: GitHub's answer is out of date.
		if j.Attempts+1 >= MaxTransient {
			return wait(j, fmt.Sprintf("GitHub says pull request #%d conflicts with %s, but the branch contains it already. Check it on GitHub, then retry.", pr.Number, pr.BaseRef))
		}
		l := later(j, 10*time.Second, fmt.Sprintf("GitHub says pull request #%d conflicts with %s; checking again", pr.Number, pr.BaseRef))
		l.attempts = j.Attempts + 1
		return l
	}
	_, mergeErr := git(ctx, j.Worktree, "merge", "--quiet", "--no-edit", target)
	if mergeErr == nil {
		if err := s.recordCode(ctx); err != nil {
			return fail(j, err.Error())
		}
		return back(store.StageTest, fmt.Sprintf("Merged %s (%s) into the branch without conflicts; testing and reviewing it again.", pr.BaseRef, short(target)))
	}
	files, _ := git(ctx, j.Worktree, "diff", "--name-only", "--diff-filter=U")
	git(context.WithoutCancel(ctx), j.Worktree, "merge", "--abort")
	if files == "" {
		return wait(j, fmt.Sprintf("Merging %s into the branch failed: %v. Resolve it, then retry.", pr.BaseRef, mergeErr))
	}
	list := strings.Split(files, "\n")
	if j.ConflictRounds >= MaxConflictRounds {
		return wait(j, fmt.Sprintf("Pull request #%d conflicts with %s again after %d rounds (%s). Retry to let the coding agent try again, or resolve it on GitHub and retry.",
			pr.Number, pr.BaseRef, j.ConflictRounds, strings.Join(list, ", ")))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Your branch conflicts with %s, which got other changes meanwhile. The conflicting files:\n\n", pr.BaseRef)
	for _, f := range list {
		fmt.Fprintf(&b, "- %s\n", f)
	}
	fmt.Fprintf(&b, "\nRun `git merge %s` in the worktree (the commit is there already), resolve every conflict and commit the merge. Merge, don't rebase. "+
		"Keep the behaviour of both sides: read `git log %s..%s` to see what the other changes are for, and never drop them to make yours fit. "+
		"Both sides may also have added the same thing (a build file, a CI workflow, a helper): then keep one that serves both. "+
		"Run all the tests afterwards; code that merged without a conflict can still be broken.\n", target, j.BaseCommit, target)
	if err := o.store.AddFeedback(context.WithoutCancel(ctx), j.ID, feedbackConflict, b.String()); err != nil {
		return fail(j, err.Error())
	}
	if err := s.update(ctx, store.JobFields{"conflict_rounds": j.ConflictRounds + 1}); err != nil {
		return fail(j, err.Error())
	}
	return back(store.StageImplement, fmt.Sprintf("Pull request #%d conflicts with %s in %s; back to the coding agent (round %d of %d).",
		pr.Number, pr.BaseRef, strings.Join(list, ", "), j.ConflictRounds+1, MaxConflictRounds))
}
