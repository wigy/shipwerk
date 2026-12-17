package orchestrator

import (
	"context"
	"fmt"
	"os"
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
	return o.mergeIn(ctx, s, target, pr.BaseRef, fmt.Sprintf("Pull request #%d", pr.Number),
		fmt.Sprintf("Merged %s (%s) into the branch without conflicts; testing and reviewing it again.", pr.BaseRef, short(target)))
}

// mergeIn merges target (the head of baseRef) into the job's branch in its
// worktree. A clean merge goes back to test with cleanMsg; conflicts go to
// the coding agent, at most MaxConflictRounds times. subject names what
// conflicts in messages ("Pull request #3", "The branch").
func (o *Orchestrator) mergeIn(ctx context.Context, s *step, target, baseRef, subject, cleanMsg string) outcome {
	j := s.j
	_, mergeErr := git(ctx, j.Worktree, "merge", "--quiet", "--no-edit", target)
	if mergeErr == nil {
		if err := s.recordCode(ctx); err != nil {
			return fail(j, err.Error())
		}
		return back(store.StageTest, cleanMsg)
	}
	files, _ := git(ctx, j.Worktree, "diff", "--name-only", "--diff-filter=U")
	git(context.WithoutCancel(ctx), j.Worktree, "merge", "--abort")
	if files == "" {
		return wait(j, fmt.Sprintf("Merging %s into the branch failed: %v. Resolve it, then retry.", baseRef, mergeErr))
	}
	list := strings.Split(files, "\n")
	if j.ConflictRounds >= MaxConflictRounds {
		return wait(j, fmt.Sprintf("%s conflicts with %s again after %d rounds (%s). Retry to let the coding agent try again, or resolve it on GitHub and retry.",
			subject, baseRef, j.ConflictRounds, strings.Join(list, ", ")))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Your branch conflicts with %s, which got other changes meanwhile. The conflicting files:\n\n", baseRef)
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
	return back(store.StageImplement, fmt.Sprintf("%s conflicts with %s in %s; back to the coding agent (round %d of %d).",
		subject, baseRef, strings.Join(list, ", "), j.ConflictRounds+1, MaxConflictRounds))
}

// catchUp merges the default branch into the job's branch before its head
// is deployed for testing, when the default branch has moved on: QA then
// tests the change as it will merge, with what merged meanwhile (fixes to
// how it is built and deployed, too). ok is false when the branch is up to
// date, or when it can't be checked: then the head is deployed as it is.
func (o *Orchestrator) catchUp(ctx context.Context, s *step) (outcome, bool) {
	j := s.j
	if j.Worktree == "" {
		return outcome{}, false
	}
	if _, err := os.Stat(j.Worktree); err != nil {
		return outcome{}, false
	}
	base := o.base(s)
	if _, err := git(ctx, j.Worktree, "fetch", "--quiet", "origin"); err != nil {
		s.logf("Fetching %s before testing failed, so the head is tested as it is: %s", base, github.Redact(err.Error()))
		return outcome{}, false
	}
	target, err := git(ctx, j.Worktree, "rev-parse", "--verify", "origin/"+base+"^{commit}")
	if err != nil {
		return outcome{}, false
	}
	if _, err := git(ctx, j.Worktree, "merge-base", "--is-ancestor", target, "HEAD"); err == nil {
		return outcome{}, false
	}
	return o.mergeIn(ctx, s, target, base, "The branch",
		fmt.Sprintf("%s got other changes, so they (%s) were merged into the branch before testing, without conflicts; testing and reviewing it again.", base, short(target))), true
}
