package release

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

// A project may keep a changelog (store.ReleaseSettings.Changelog): each
// release adds its notes as a section at the top, "## X.Y.Z — date",
// committed by Shipwerk on the release's commit, which the tag then points
// at. When the default branch has moved past that commit, the section is
// committed on top of the branch instead, and the tag stays on the
// release's commit.

// Notes are a release's changelog entry: what it ships, as features and
// fixes.
func Notes(v Version, date time.Time, items []Item, specs []store.ReleaseSpec, other []Commit) string {
	var features, fixes, others []string
	for _, c := range other {
		others = append(others, c.Subject)
	}
	for _, sp := range specs {
		line := sp.Title
		if sp.Module != "" {
			line = "**" + sp.Module + "**: " + sp.Title
		}
		if sp.Upkeep {
			fixes = append(fixes, line)
			continue
		}
		features = append(features, line)
	}
	for _, it := range items {
		if it.Type == store.WorkBug {
			fixes = append(fixes, it.Title)
		} else {
			features = append(features, it.Title)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## %d.%d.%d — %s\n", v.Major, v.Minor, v.Patch, date.Format("2006-01-02"))
	for _, sec := range []struct {
		name  string
		lines []string
	}{{"Features", features}, {"Fixes", fixes}, {"Other changes", others}} {
		if len(sec.lines) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n### %s\n\n", sec.name)
		for _, l := range sec.lines {
			fmt.Fprintf(&b, "- %s\n", strings.Join(strings.Fields(l), " "))
		}
	}
	return b.String()
}

// shipwerkEmail is the address of Shipwerk's own commits.
const shipwerkEmail = "shipwerk@localhost"

// insertEntry puts entry above the first section of a changelog (after its
// title and introduction). It changes nothing when the version has a
// section already.
func insertEntry(old, entry string) (string, bool) {
	head, _, _ := strings.Cut(entry, "\n")
	ver, _, _ := strings.Cut(strings.TrimPrefix(head, "## "), " ")
	lines := strings.SplitAfter(old, "\n")
	at := -1
	for i, l := range lines {
		if rest, ok := strings.CutPrefix(strings.TrimRight(l, "\r\n"), "## "); ok {
			v, _, _ := strings.Cut(strings.Trim(rest, "[]"), " ")
			if strings.TrimPrefix(strings.Trim(v, "[]"), "v") == ver {
				return old, false
			}
			if at < 0 {
				at = i
			}
		}
	}
	entry = strings.TrimRight(entry, "\n") + "\n"
	switch {
	case strings.TrimSpace(old) == "":
		return "# Changelog\n\n" + entry, true
	case at < 0:
		return strings.TrimRight(old, "\n") + "\n\n" + entry, true
	}
	return strings.Join(lines[:at], "") + entry + "\n" + strings.Join(lines[at:], ""), true
}

// commitChangelog adds entry to the changelog at file and pushes it to the
// default branch: on base when the branch is still there (onBase), else on
// top of the branch. It returns the commit that has the entry, which is
// base itself when base already has it.
func commitChangelog(ctx context.Context, repo store.Repository, file, entry, version, base string) (commit string, onBase bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	dir := repo.LocalPath
	for attempt := 0; attempt < 3; attempt++ {
		if _, err := git(ctx, dir, "fetch", "--quiet", "origin"); err != nil {
			return "", false, err
		}
		head, err := git(ctx, dir, "rev-parse", "--verify", "refs/remotes/origin/"+repo.DefaultBranch+"^{commit}")
		if err != nil {
			return "", false, err
		}
		parent := head
		if head == base {
			parent = base
		}
		old, _ := git(ctx, dir, "cat-file", "-p", parent+":"+file) // none yet: ""
		text, changed := insertEntry(old+"\n", entry)
		if !changed {
			return parent, parent == base, nil
		}
		c, err := commitFile(ctx, dir, parent, file, text, "Changelog for "+version)
		if err != nil {
			return "", false, err
		}
		if _, err := git(ctx, dir, "push", "--quiet", "origin", c+":refs/heads/"+repo.DefaultBranch); err != nil {
			if ctx.Err() != nil {
				return "", false, err
			}
			continue // others pushed meanwhile
		}
		return c, parent == base, nil
	}
	return "", false, fmt.Errorf("pushing the changelog to %s was refused 3 times", repo.DefaultBranch)
}

// commitFile makes a commit on parent that sets file to text, without
// touching the checkout's index, files or branches.
func commitFile(ctx context.Context, dir, parent, file, text, msg string) (string, error) {
	tmp, err := os.MkdirTemp("", "shipwerk-changelog-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	index := "GIT_INDEX_FILE=" + filepath.Join(tmp, "index")
	blob, err := gitIn(ctx, dir, text, nil, "hash-object", "-w", "--stdin")
	if err != nil {
		return "", err
	}
	if _, err := gitIn(ctx, dir, "", []string{index}, "read-tree", parent); err != nil {
		return "", err
	}
	if _, err := gitIn(ctx, dir, "", []string{index}, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+file); err != nil {
		return "", err
	}
	tree, err := gitIn(ctx, dir, "", []string{index}, "write-tree")
	if err != nil {
		return "", err
	}
	return gitIn(ctx, dir, msg+"\n", nil, "-c", "user.name=Shipwerk", "-c", "user.email="+shipwerkEmail, "commit-tree", tree, "-p", parent)
}
