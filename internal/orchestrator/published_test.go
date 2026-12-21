package orchestrator

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/store"
)

// onGitHub runs Git commands in a fresh clone of the origin, as a person
// working on GitHub, and returns the last one's output.
func (e env) onGitHub(t *testing.T, cmds ...[]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "github")
	last := ""
	for _, args := range append([][]string{{"clone", "-q", e.origin, dir}}, cmds...) {
		if args[0] != "clone" {
			args = append([]string{"-C", dir}, args...)
		}
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		last = strings.TrimSpace(string(out))
	}
	return last
}

// fixing carries a job to CI and makes CI fail, so that its next step has
// the coding agent add a commit the pull request doesn't have.
func (e env) fixing(t *testing.T) store.Job {
	t.Helper()
	j, _ := e.atMerge(t)
	e.agentModes(t, "coder", "commit", "commit")
	e.gh.setRuns(j.HeadCommit, github.WorkflowRun{ID: 9, Name: "test", Status: "completed", Conclusion: "failure", HeadSHA: j.HeadCommit})
	return j
}

func (e env) markMerged(sha string) {
	e.gh.setPR(1, func(pr *github.PR) { pr.State, pr.Merged, pr.MergeCommitSHA = "closed", true, sha })
}

func (e env) contains(t *testing.T, dir, sha string) {
	t.Helper()
	if _, err := git(context.Background(), dir, "merge-base", "--is-ancestor", sha, "HEAD"); err != nil {
		t.Errorf("%s isn't in the branch: %v", sha, err)
	}
}

// The branch was updated on GitHub while the job made a fix.
func TestPublishTakesCommitsFromGitHub(t *testing.T) {
	e := setup(t)
	j := e.fixing(t)
	e.pushMain(t, "other.txt", "x\n")
	theirs := e.onGitHub(t, []string{"checkout", "-q", j.Branch}, []string{"merge", "-q", "--no-edit", "origin/main"},
		[]string{"push", "-q", "origin", j.Branch}, []string{"rev-parse", "HEAD"})
	old := j.HeadCommit
	j = e.settle(t, j.ID, time.Minute)
	if j.Stage != store.StageCI || j.Status != store.JobQueued || j.HeadCommit == old || j.ReviewedHead != j.HeadCommit || j.PRNumber != 1 {
		t.Fatalf("%s %s %s\n%s", j.Stage, j.Status, j.Reason, e.events(j.ID))
	}
	e.contains(t, j.Worktree, theirs)
	if strings.Contains(j.Diffstat, "other.txt") {
		t.Errorf("main's change counted as the job's:\n%s", j.Diffstat)
	}
}

// A rewritten branch is never merged back together.
func TestPublishLeavesRewrittenBranch(t *testing.T) {
	e := setup(t)
	j := e.fixing(t)
	e.onGitHub(t, []string{"checkout", "-q", j.Branch}, []string{"commit", "-q", "--amend", "-m", "rewritten"},
		[]string{"push", "-q", "--force", "origin", j.Branch})
	j = e.settle(t, j.ID, time.Minute)
	if j.Stage != store.StagePublish || j.Status != store.JobWaiting || !strings.Contains(j.Reason, "Push rejected") {
		t.Fatalf("%s %s %s", j.Stage, j.Status, j.Reason)
	}
}

// The pull request was updated and merged on GitHub while the job made a
// fix: the fix gets a pull request of its own.
func TestPublishAfterMergeOnGitHub(t *testing.T) {
	for _, how := range []string{"merge", "squash"} {
		t.Run(how, func(t *testing.T) {
			e := setup(t)
			j := e.fixing(t)
			e.pushMain(t, "other.txt", "x\n")
			cmds := [][]string{{"checkout", "-q", j.Branch}, {"merge", "-q", "--no-edit", "origin/main"},
				{"push", "-q", "origin", j.Branch}, {"checkout", "-q", "main"}}
			if how == "merge" {
				cmds = append(cmds, []string{"merge", "-q", "--no-ff", "--no-edit", j.Branch})
			} else {
				cmds = append(cmds, []string{"merge", "-q", "--squash", j.Branch}, []string{"commit", "-q", "-m", "squashed"})
			}
			merged := e.onGitHub(t, append(cmds, []string{"push", "-q", "origin", "main"}, []string{"rev-parse", "HEAD"})...)
			e.markMerged(merged)
			j = e.settle(t, j.ID, time.Minute)
			if j.Stage != store.StageCI || j.Status != store.JobQueued || j.PRNumber != 2 || j.PRState != "open" ||
				j.BaseCommit != merged || j.ReviewedHead != j.HeadCommit {
				t.Fatalf("%s %s PR %d %s: %s\n%s", j.Stage, j.Status, j.PRNumber, j.PRState, j.Reason, e.events(j.ID))
			}
			e.passCI(t, j.ID)
			if j = e.settle(t, j.ID, time.Minute); j.Status != store.JobDone || e.gh.called("merge 2 "+j.HeadCommit) != 1 {
				t.Fatalf("%s %s", j.Status, j.Reason)
			}
		})
	}
}

// A merge on GitHub that has all of the job's work ends the job.
func TestPublishNothingLeftAfterMerge(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	j, _ := e.atMerge(t)
	merged := e.onGitHub(t, []string{"merge", "-q", "--squash", "origin/" + j.Branch}, []string{"commit", "-q", "-m", "squashed"},
		[]string{"push", "-q", "origin", "main"}, []string{"rev-parse", "HEAD"})
	e.markMerged(merged)
	// An unreviewed head goes back to review and then through publish.
	if err := e.st.UpdateJob(ctx, j.ID, store.JobFields{"reviewed_head": ""}); err != nil {
		t.Fatal(err)
	}
	j = e.settle(t, j.ID, time.Minute)
	if j.Status != store.JobDone || j.MergeCommit != merged || e.gh.called("create") != 1 {
		t.Fatalf("%s %s %s\n%s", j.Stage, j.Status, j.Reason, e.events(j.ID))
	}
}
