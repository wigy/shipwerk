// Package release makes releases: it decides the next version, tags the
// commit that passed QA in the repository and deploys the tag to
// production.
//
// Versions are semver, vMAJOR.MINOR.PATCH. The major number is the count of
// the project's milestones marked done, so completing a milestone makes the
// next release a major one; otherwise a release with a feature bumps the
// minor number and a release of fixes only the patch number. The bump is on
// the last release, or on the version in the code's package.json when that
// is higher (the project was versioned before, or elsewhere). Commits made
// outside Shipwerk count as features by their branch or title. Builds
// deployed before their release (to QA) are release candidates,
// vX.Y.Z-rc.N+commit, numbered by the deployments since the last release.
//
// A release is a batch: it ships every work item waiting in the release
// stage whose tested commit it contains, and the specs that merged without a
// work item (a module's), which were tested in their jobs before merging.
package release

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wigy/shipwerk/internal/checkout"
	"github.com/wigy/shipwerk/internal/deploy"
	"github.com/wigy/shipwerk/internal/gitfetch"
	"github.com/wigy/shipwerk/internal/store"
)

// Version is a release version.
type Version struct{ Major, Minor, Patch int }

func (v Version) String() string { return fmt.Sprintf("v%d.%d.%d", v.Major, v.Minor, v.Patch) }

// Less orders versions.
func (v Version) Less(o Version) bool {
	if v.Major != o.Major {
		return v.Major < o.Major
	}
	if v.Minor != o.Minor {
		return v.Minor < o.Minor
	}
	return v.Patch < o.Patch
}

var versionRE = regexp.MustCompile(`^v?(\d{1,6})\.(\d{1,6})\.(\d{1,6})$`)

// ParseVersion reads vX.Y.Z (the v is optional).
func ParseVersion(s string) (Version, error) {
	m := versionRE.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return Version{}, store.ValidationError("a version looks like v1.2.3")
	}
	var v Version
	v.Major, _ = strconv.Atoi(m[1])
	v.Minor, _ = strconv.Atoi(m[2])
	v.Patch, _ = strconv.Atoi(m[3])
	return v, nil
}

// Next is the version after last for a release with the given content:
// done is the number of done milestones.
func Next(last Version, done int, feature bool, milestones []string) (Version, string) {
	switch {
	case done > last.Major:
		reason := "a milestone was completed"
		if n := done - last.Major; n <= len(milestones) && n > 0 {
			reason = "milestone " + strings.Join(milestones[len(milestones)-n:], ", ") + " completed"
		}
		return Version{Major: done}, reason
	case feature:
		return Version{last.Major, last.Minor + 1, 0}, "new features"
	}
	return Version{last.Major, last.Minor, last.Patch + 1}, "fixes only"
}

// Item is a work item and the commit that shows its change.
type Item struct {
	store.WorkItem
	Commit string // the commit it passed QA on, or its last merge; empty if unknown
	Tested bool   // Commit is the QA-tested one
	New    bool   // of Plan.Untested: a merge of it isn't in the last release
}

// Plan is what releasing now would do.
type Plan struct {
	Last *store.Release
	// After is what Version follows when that isn't Last: the version in
	// AfterFile, a package.json.
	After, AfterFile string
	Version          Version
	Reason           string
	Repo             store.Repository
	Target           *store.DeployTarget // production; nil: tag only
	Commit           string
	Items            []Item // shipped
	Later            []Item // waiting to be released, but not contained in Commit
	// Specs are those merged without a work item that Commit contains, and
	// LaterSpecs those it doesn't.
	Specs, LaterSpecs []store.ReleaseSpec
	// Untested are items not through QA whose merged changes Commit
	// already contains.
	Untested []Item
	// Other are the commits since the last release that no job made, such
	// as pull requests people merged themselves: on their own they are
	// released by a person, or automatically when the project's release
	// settings say so (outside.go).
	Other   []Commit
	Problem string // why there can't be a release now
}

// Commit is one of a release's other commits.
type Commit struct {
	SHA, Subject string
	Feature      bool // it adds a feature, by its branch or title (feature.go)
}

func addsFeature(cs []Commit) bool {
	return slices.ContainsFunc(cs, func(c Commit) bool { return c.Feature })
}

// Releaser makes releases.
type Releaser struct {
	Store  *store.Store
	Deploy *deploy.Deployer
	// Checkouts makes the repository's checkout (nil: it must have one).
	Checkouts *checkout.Checkouts
	// Now is the clock (nil: time.Now).
	Now func() time.Time
	// CI tells whether commits made outside Shipwerk may be released
	// automatically (nil: they never are).
	CI CI

	mu      sync.Mutex
	outside map[int64]outsideWait // by project
}

func (r *Releaser) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Plan works out the next release of a project.
func (r *Releaser) Plan(ctx context.Context, projectID int64) (Plan, error) {
	var p Plan
	last, err := r.Store.LatestRelease(ctx, projectID)
	switch {
	case err == nil:
		p.Last = &last
	case !errors.Is(err, store.ErrNotFound):
		return p, err
	}
	if p.Repo, p.Target, err = r.repository(ctx, projectID); errors.Is(err, store.ErrNotFound) {
		p.Problem = "The project has no repository to tag; add one in the project settings."
		return p, nil
	} else if err != nil {
		return p, err
	}
	if r.Checkouts != nil {
		// The plan is shown on a page, which doesn't wait for a clone.
		repo, err := r.Store.Repository(ctx, projectID, p.Repo.ID)
		if err != nil {
			return p, err
		}
		p.Repo = repo
		switch state := r.Checkouts.State(repo); state {
		case checkout.Failed:
			p.Problem = "Cloning repository " + repo.Name + " failed: " + repo.CheckoutError
			return p, nil
		case checkout.Cloning, checkout.Missing:
			if state == checkout.Missing {
				r.Checkouts.Start(projectID, repo.ID)
			}
			p.Problem = "Repository " + repo.Name + " is being cloned. Try again in a moment."
			return p, nil
		}
	}
	if p.Repo.LocalPath == "" {
		p.Problem = "Repository " + p.Repo.Name + " isn't cloned yet."
		return p, nil
	}
	head, err := deploy.Head(ctx, p.Repo.LocalPath, p.Repo.DefaultBranch)
	if err != nil {
		p.Problem = "Can't read the default branch: " + err.Error()
		return p, nil
	}

	waiting, err := r.waiting(ctx, projectID)
	if err != nil {
		return p, err
	}
	specs, err := r.Store.UnreleasedSpecs(ctx, projectID, p.Repo.ID)
	if err != nil {
		return p, err
	}
	merged := map[string]bool{} // spec merges on the default branch
	newest := ""
	if len(specs) > 0 {
		out, err := git(ctx, p.Repo.LocalPath, "rev-list", "--topo-order", head)
		if err != nil {
			return p, err
		}
		on := map[string]bool{}
		for _, sp := range specs {
			on[sp.Commit] = true
		}
		for _, c := range strings.Fields(out) { // newest first
			if on[c] {
				merged[c] = true
				if newest == "" {
					newest = c
				}
			}
		}
	}
	if len(waiting) == 0 && newest == "" && p.Last != nil {
		p.Commit = head // other commits alone: the branch as it is
	}
	// The release commit: the newest commit an item passed QA on (main is
	// linear, so it contains the others), or the branch head when none was
	// tested. Without items it is the newest merge of a spec. Specs never
	// move an items' release further: that could ship items still in QA when
	// releases are automatic.
	for _, it := range waiting {
		if it.Commit == "" {
			continue
		}
		if p.Commit == "" {
			p.Commit = it.Commit
			continue
		}
		if newer, err := isAncestor(ctx, p.Repo.LocalPath, p.Commit, it.Commit); err != nil {
			return p, err
		} else if newer {
			p.Commit = it.Commit
		}
	}
	if p.Commit == "" && len(waiting) == 0 {
		p.Commit = newest
	}
	if p.Commit == "" {
		p.Commit = head
	}
	feature := false
	for _, sp := range specs {
		in := merged[sp.Commit]
		if in {
			if in, err = isAncestor(ctx, p.Repo.LocalPath, sp.Commit, p.Commit); err != nil {
				return p, err
			}
		}
		if in {
			p.Specs = append(p.Specs, sp)
			feature = feature || !sp.Upkeep // a module's spec adds to the product
		} else {
			p.LaterSpecs = append(p.LaterSpecs, sp)
		}
	}
	for _, it := range waiting {
		in := it.Commit == ""
		if !in {
			if in, err = isAncestor(ctx, p.Repo.LocalPath, it.Commit, p.Commit); err != nil {
				return p, err
			}
		}
		if !in {
			p.Later = append(p.Later, it)
			continue
		}
		p.Items = append(p.Items, it)
		feature = feature || it.Type == store.WorkFeature
	}
	released := ""
	if p.Last != nil {
		released = p.Last.Commit
	}
	if p.Untested, err = r.untested(ctx, projectID, p.Repo.LocalPath, released, p.Commit); err != nil {
		return p, err
	}
	for _, it := range p.Untested { // ready or not, users get the feature now
		feature = feature || it.New && it.Type == store.WorkFeature
	}
	if p.Last != nil {
		if p.Other, err = r.other(ctx, projectID, p.Repo.LocalPath, p.Last.Commit, p.Commit); err != nil {
			return p, err
		}
		feature = feature || addsFeature(p.Other)
	}
	if len(p.Items)+len(p.Specs)+len(p.Other) == 0 && len(p.Later)+len(p.LaterSpecs) == 0 {
		p.Problem = "Nothing waits to be released: no work item is in the release stage, and no spec or other commit has merged since the last release."
		return p, nil
	}

	base := Version{}
	if p.Last != nil {
		base = Version{p.Last.Major, p.Last.Minor, p.Last.Patch}
	}
	// Of the branch's head: the release commit may be older than the latest
	// version there.
	if v, file := packageVersion(ctx, p.Repo.LocalPath, head); base.Less(v) {
		base, p.After, p.AfterFile = v, v.String(), file
	}
	done, err := r.doneMilestones(ctx, projectID)
	if err != nil {
		return p, err
	}
	p.Version, p.Reason = Next(base, len(done), feature, done)
	return p, nil
}

// changelogCommit is the subject of Shipwerk's changelog commits. Their
// author doesn't tell them: Git's environment may set another.
var changelogCommit = regexp.MustCompile(`^Changelog for v\d+\.\d+\.\d+$`)

// other lists the commits after from up to to that no job merged, but
// Shipwerk's own changelog commits, oldest first.
func (r *Releaser) other(ctx context.Context, projectID int64, dir, from, to string) ([]Commit, error) {
	jobs, err := r.Store.MergeCommits(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if _, err := git(ctx, dir, "cat-file", "-e", from+"^{commit}"); err != nil {
		return nil, nil // not in this repository (it changed): nothing to tell
	}
	out, err := git(ctx, dir, "log", "--reverse", "--first-parent", "--format=%H%x1f%s%x1f%b%x1e", from+".."+to)
	if err != nil {
		return nil, err
	}
	var cs []Commit
	for _, l := range strings.Split(out, "\x1e") {
		f := strings.SplitN(strings.TrimSpace(l), "\x1f", 3)
		if len(f) < 3 || jobs[f[0]] || changelogCommit.MatchString(f[1]) {
			continue
		}
		cs = append(cs, Commit{SHA: f[0], Subject: f[1], Feature: isFeature(f[1], f[2])})
	}
	return cs, nil
}

// repository is the one releases are tagged in: the production server's,
// else the project's first. ErrNotFound if there is none.
func (r *Releaser) repository(ctx context.Context, projectID int64) (store.Repository, *store.DeployTarget, error) {
	t, err := r.Store.DeployTarget(ctx, projectID, store.EnvProduction)
	if err == nil {
		return store.Repository{ID: t.RepositoryID, Name: t.RepoName, URL: t.RepoURL, ProjectID: projectID, DefaultBranch: t.Branch, LocalPath: t.LocalPath}, &t, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return store.Repository{}, nil, err
	}
	repos, err := r.Store.Repositories(ctx, projectID)
	if err != nil {
		return store.Repository{}, nil, err
	}
	if len(repos) == 0 {
		return store.Repository{}, nil, store.ErrNotFound
	}
	return repos[0], nil, nil
}

// waiting are the items in the release stage that wait for a release.
func (r *Releaser) waiting(ctx context.Context, projectID int64) ([]Item, error) {
	items, err := r.Store.WorkItems(ctx, projectID, store.WorkFilter{Stage: "release", State: store.WorkRunning})
	if err != nil {
		return nil, err
	}
	var out []Item
	for _, w := range items {
		if w.Paused {
			continue
		}
		run, active, err := r.Store.ActiveWorkRun(ctx, w.ID)
		if err != nil {
			return nil, err
		}
		if !active {
			continue
		}
		if _, err := r.Store.ItemRelease(ctx, w.ID, run.StartedAt); err == nil {
			continue // already in a release (retry that one)
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		it, err := r.item(ctx, w)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, nil
}

func (r *Releaser) item(ctx context.Context, w store.WorkItem) (Item, error) {
	it := Item{WorkItem: w}
	tested, err := r.Store.ItemTestedCommit(ctx, w.ID)
	if err != nil {
		return it, err
	}
	if tested != "" {
		it.Commit, it.Tested = tested, true
		return it, nil
	}
	merges, err := r.Store.ItemMergeCommits(ctx, w.ID)
	if len(merges) > 0 {
		it.Commit = merges[0]
	}
	return it, err
}

// untested are active items before the release stage whose merged changes
// commit contains; those with a merge the last release (released, "" for
// none) doesn't contain are New.
func (r *Releaser) untested(ctx context.Context, projectID int64, dir, released, commit string) ([]Item, error) {
	if released != "" {
		if _, err := git(ctx, dir, "cat-file", "-e", released+"^{commit}"); err != nil {
			released = "" // not in this repository (it changed)
		}
	}
	items, err := r.Store.WorkItems(ctx, projectID, store.WorkFilter{})
	if err != nil {
		return nil, err
	}
	var out []Item
	for _, w := range items {
		if w.Stage == "release" || w.State == store.WorkDone || w.State == store.WorkCancelled {
			continue
		}
		merges, err := r.Store.ItemMergeCommits(ctx, w.ID)
		if err != nil {
			return nil, err
		}
		it := Item{WorkItem: w}
		for _, m := range merges {
			in, err := isAncestor(ctx, dir, m, commit)
			if err != nil {
				return nil, err
			}
			if !in {
				continue
			}
			if it.Commit == "" {
				it.Commit = m
			}
			old := false
			if released != "" {
				if old, err = isAncestor(ctx, dir, m, released); err != nil {
					return nil, err
				}
			}
			it.New = it.New || !old
		}
		if it.Commit != "" {
			out = append(out, it)
		}
	}
	return out, nil
}

func (r *Releaser) doneMilestones(ctx context.Context, projectID int64) ([]string, error) {
	ms, err := r.Store.Items(ctx, store.Milestones, projectID)
	if err != nil {
		return nil, err
	}
	var done []string
	for _, m := range ms {
		if m.Status == "done" {
			done = append(done, m.Title)
		}
	}
	return done, nil
}

// Release makes the planned release, or with version a release of that
// version (it must be newer than the last), and returns its id. Tagging
// and deployment failures are recorded on the release; retry with Retry.
func (r *Releaser) Release(ctx context.Context, projectID int64, version string, actorID int64) (int64, error) {
	p, err := r.Plan(ctx, projectID)
	if err != nil {
		return 0, err
	}
	return r.release(ctx, projectID, p, version, actorID)
}

// release makes the release p plans.
func (r *Releaser) release(ctx context.Context, projectID int64, p Plan, version string, actorID int64) (int64, error) {
	var err error
	if p.Problem != "" {
		return 0, store.ValidationError(p.Problem)
	}
	v, reason := p.Version, p.Reason
	if version != "" {
		if v, err = ParseVersion(version); err != nil {
			return 0, err
		}
		reason = "chosen by a person"
		if p.Last != nil && !(Version{p.Last.Major, p.Last.Minor, p.Last.Patch}).Less(v) {
			return 0, store.ValidationError("the version must be newer than " + p.Last.Version)
		}
	}
	var ids, jobs []int64
	for _, it := range p.Items {
		ids = append(ids, it.ID)
	}
	for _, sp := range p.Specs {
		jobs = append(jobs, sp.JobID)
	}
	settings, err := r.Store.ProjectReleaseSettings(ctx, projectID)
	if err != nil {
		return 0, err
	}
	date := r.now()
	if loc, err := settings.Location(); err == nil {
		date = date.In(loc)
	}
	id, err := r.Store.CreateRelease(ctx, store.Release{ProjectID: projectID, Version: v.String(), Major: v.Major, Minor: v.Minor,
		Patch: v.Patch, Repository: p.Repo.Name, Commit: p.Commit, Reason: reason, Notes: Notes(v, date, p.Items, p.Specs, p.Other)}, ids, jobs, actorID)
	if err != nil {
		return 0, err
	}
	return id, r.ship(ctx, projectID, id, actorID)
}

// Retry tags and deploys a failed release again.
func (r *Releaser) Retry(ctx context.Context, projectID, id, actorID int64) error {
	rel, err := r.Store.Release(ctx, projectID, id)
	if err != nil {
		return err
	}
	if rel.Status != store.ReleaseFailed {
		return store.ValidationError("only a failed release can be retried")
	}
	if err := r.Store.SetReleaseError(ctx, id, ""); err != nil {
		return err
	}
	return r.ship(ctx, projectID, id, actorID)
}

// ship tags the release's commit, pushes the tag and starts the production
// deployment. Failures are recorded on the release.
func (r *Releaser) ship(ctx context.Context, projectID, id, actorID int64) error {
	rel, err := r.Store.Release(ctx, projectID, id)
	if err != nil {
		return err
	}
	fail := func(msg string) error { return r.Store.SetReleaseError(context.WithoutCancel(ctx), id, msg) }
	p, err := r.Plan(ctx, projectID)
	if err != nil {
		return err
	}
	if p.Repo.LocalPath == "" || p.Commit == "" && p.Problem != "" {
		return fail(p.Problem)
	}
	settings, err := r.Store.ProjectReleaseSettings(ctx, projectID)
	if err != nil {
		return err
	}
	if settings.Changelog != "" && rel.Notes != "" {
		c, onBase, err := commitChangelog(ctx, p.Repo, settings.Changelog, rel.Notes, rel.Version, rel.Commit)
		if err != nil {
			return fail("committing the changelog: " + err.Error())
		}
		if onBase && c != rel.Commit { // the tag and the deployment include it
			if err := r.Store.SetReleaseCommit(ctx, id, c); err != nil {
				return err
			}
			rel.Commit = c
		}
	}
	if err := tag(ctx, p.Repo.LocalPath, rel.Version, rel.Commit); err != nil {
		return fail(err.Error())
	}
	if p.Target == nil {
		return nil // tag only: no production server
	}
	dep, err := r.Deploy.Deploy(ctx, deploy.Request{ProjectID: projectID, Env: store.EnvProduction, Commit: rel.Commit,
		Version: rel.Version, ActorID: actorID})
	if err != nil {
		return fail("deploying: " + err.Error())
	}
	return r.Store.SetReleaseDeployment(ctx, id, dep)
}

// BuildVersion names a build of commit: its release version when it was
// released, else the next release's candidate vX.Y.Z-rc.N+commit.
func (r *Releaser) BuildVersion(ctx context.Context, projectID int64, commit string) (string, error) {
	if rel, err := r.Store.CommitRelease(ctx, projectID, commit); err == nil {
		return rel.Version, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	base, since, released := Version{}, "", ""
	if last, err := r.Store.LatestRelease(ctx, projectID); err == nil {
		base, since, released = Version{last.Major, last.Minor, last.Patch}, last.CreatedAt, last.Commit
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	feature := false
	if repo, _, err := r.repository(ctx, projectID); err == nil && repo.LocalPath != "" {
		if v, _ := packageVersion(ctx, repo.LocalPath, "origin/"+repo.DefaultBranch); base.Less(v) {
			base = v
		}
		if released != "" {
			other, err := r.other(ctx, projectID, repo.LocalPath, released, "origin/"+repo.DefaultBranch)
			if err != nil {
				return "", err
			}
			feature = addsFeature(other)
		}
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	done, err := r.doneMilestones(ctx, projectID)
	if err != nil {
		return "", err
	}
	items, err := r.Store.WorkItems(ctx, projectID, store.WorkFilter{})
	if err != nil {
		return "", err
	}
	for _, w := range items {
		if w.Type == store.WorkFeature && (w.Stage == "qa" || w.Stage == "release") && w.State != store.WorkDone && w.State != store.WorkCancelled {
			feature = true
		}
	}
	repos, err := r.Store.Repositories(ctx, projectID)
	if err != nil {
		return "", err
	}
	for _, repo := range repos {
		specs, err := r.Store.UnreleasedSpecs(ctx, projectID, repo.ID)
		if err != nil {
			return "", err
		}
		feature = feature || slices.ContainsFunc(specs, func(sp store.ReleaseSpec) bool { return !sp.Upkeep })
	}
	next, _ := Next(base, len(done), feature, done)
	n := 0
	for _, env := range store.Envs {
		c, err := r.Store.CountDeploymentsSince(ctx, projectID, env, since)
		if err != nil {
			return "", err
		}
		n += c
	}
	return fmt.Sprintf("%s-rc.%d+%s", next, n+1, commit[:7]), nil
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitIn(ctx, dir, "", nil, args...)
}

// gitIn runs git with stdin and extra environment.
func gitIn(ctx context.Context, dir, stdin string, env []string, args ...string) (string, error) {
	return gitfetch.Retry(ctx, args, func() (string, error) { return runGit(ctx, dir, stdin, env, args...) })
}

func runGit(ctx context.Context, dir, stdin string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), env...)
	cmd.Stdin = strings.NewReader(stdin)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// isAncestor reports whether a is b or one of its ancestors.
func isAncestor(ctx context.Context, dir, a, b string) (bool, error) {
	if a == b {
		return true, nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "merge-base", "--is-ancestor", a, b)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return false, nil
	}
	return false, fmt.Errorf("comparing %.12s and %.12s: %v: %s", a, b, err, strings.TrimSpace(errb.String()))
}

// tag tags commit as version (annotated) and pushes the tag. An existing
// tag on the same commit is fine; on another commit it is an error.
func tag(ctx context.Context, dir, version, commit string) error {
	if cur, err := git(ctx, dir, "rev-list", "-n", "1", "refs/tags/"+version); err == nil {
		if cur != commit {
			return fmt.Errorf("tag %s already exists on %.12s", version, cur)
		}
	} else if _, err := git(ctx, dir, "-c", "user.name=Shipwerk", "-c", "user.email=shipwerk@localhost",
		"tag", "-a", version, "-m", "Release "+version, commit); err != nil {
		return err
	}
	if _, err := git(ctx, dir, "push", "--quiet", "origin", "refs/tags/"+version); err != nil {
		return err
	}
	return nil
}
