package release

import (
	"context"
	"slices"
	"strings"

	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/manifest"
	"github.com/wigy/shipwerk/internal/store"
)

// CI reads GitHub Actions results (github.Client has more).
type CI interface {
	WorkflowRuns(ctx context.Context, r github.Repo, sha string) ([]github.WorkflowRun, error)
}

// outsideWait is why commits made outside Shipwerk weren't released when
// last looked at, as of a commit.
type outsideWait struct{ commit, why string }

// OnlyOther reports whether the plan ships nothing but commits made outside
// Shipwerk.
func (p Plan) OnlyOther() bool {
	return p.Problem == "" && len(p.Items)+len(p.Specs) == 0 && len(p.Other) > 0
}

// OutsideWaits tells why the commits made outside Shipwerk up to commit
// weren't released automatically when last looked at; "" when not looked at
// yet.
func (r *Releaser) OutsideWaits(projectID int64, commit string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if w := r.outside[projectID]; w.commit == commit {
		return w.why
	}
	return ""
}

func (r *Releaser) setOutside(projectID int64, commit, why string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.outside == nil {
		r.outside = map[int64]outsideWait{}
	}
	if w := (outsideWait{commit, why}); r.outside[projectID] != w {
		r.outside[projectID] = w
		r.Store.Touch() // the Releases page shows it
	}
}

// outsideHeld tells why a plan of only commits made outside Shipwerk can't
// be released automatically, or "" when it can: they change more than
// Shipwerk's own files, contain nothing of a work item still on its way,
// and CI passed on exactly the commit to release.
func (r *Releaser) outsideHeld(ctx context.Context, projectID int64, p Plan, changelog string) (string, error) {
	dir := p.Repo.LocalPath
	// By files rather than author: Git's environment may give Shipwerk's
	// commits another one, and releasing its changelog commits would never end.
	out, err := git(ctx, dir, "-c", "core.quotePath=false", "diff", "--name-only", "--no-renames", p.Last.Commit, p.Commit)
	if err != nil {
		return "", err
	}
	own := []string{"", "VISION.md", manifest.FileName, manifest.OldFileName, changelog}
	if !slices.ContainsFunc(strings.Split(out, "\n"), func(f string) bool { return !slices.Contains(own, f) }) {
		return "they change only files Shipwerk keeps", nil
	}
	items, err := r.Store.WorkItems(ctx, projectID, store.WorkFilter{})
	if err != nil {
		return "", err
	}
	for _, w := range items {
		if w.State == store.WorkDone || w.State == store.WorkCancelled {
			continue
		}
		merges, err := r.Store.ItemMergeCommits(ctx, w.ID)
		if err != nil {
			return "", err
		}
		for _, m := range merges {
			if in, err := isAncestor(ctx, dir, m, p.Commit); err != nil {
				return "", err
			} else if !in {
				continue
			}
			if released, err := isAncestor(ctx, dir, m, p.Last.Commit); err != nil {
				return "", err
			} else if !released {
				return "the branch also has changes of “" + w.Title + "”, which isn't ready to be released", nil
			}
		}
	}
	repo, ok := github.ParseRepo(p.Repo.URL)
	if !ok || r.CI == nil {
		return "CI results can only be read from GitHub", nil
	}
	runs, err := r.CI.WorkflowRuns(ctx, repo, p.Commit)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "reading CI results failed: " + github.Redact(err.Error()), nil
	}
	on := " on " + p.Commit[:12]
	switch github.Aggregate(runs) {
	case github.CIPassed:
		return "", nil
	case github.CIPending:
		return "CI is running" + on, nil
	case github.CIApproval:
		return "a workflow run waits for approval on GitHub" + on, nil
	case github.CIFailed:
		return "CI failed" + on, nil
	}
	return "no CI has run" + on, nil
}
