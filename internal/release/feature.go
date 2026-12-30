package release

import (
	"regexp"
	"strings"
)

// Commits made outside Shipwerk have no work item that tells a feature from
// a fix, so what people wrote does: the merged branch's prefix (feat/…),
// else a conventional commit type (feat: …), else a title that starts by
// adding something ("Add …"). Anything else counts as a fix.

var (
	mergedPR     = regexp.MustCompile(`^Merge pull request #\d+ from [^/\s]+/(\S+)`)
	mergedBranch = regexp.MustCompile(`^Merge (?:remote-tracking )?branch '(?:origin/)?([^']+)'`)
	commitType   = regexp.MustCompile(`^([A-Za-z]+)(?:\([^)]*\))?!?:\s`)
	adds         = regexp.MustCompile(`(?i)^(?:add|adds|added|implement|implements|implemented|introduce|introduces|introduced)\s`)
	// addsUpkeep are additions nobody using the product sees.
	addsUpkeep = regexp.MustCompile(`(?i)^\w+\s+(?:(?:a|an|the|some|more|missing|new|unit|integration|regression)\s+)*(?:tests?|docs|documentation|comments?|readme|changelog|ci|lint|linter)\b`)
)

// changeType reads a branch prefix or commit type; known is false for words
// that aren't one.
func changeType(s string) (feature, known bool) {
	switch strings.ToLower(s) {
	case "feat", "feature", "features":
		return true, true
	case "fix", "bugfix", "hotfix", "bug", "chore", "refactor", "docs", "doc", "test", "tests", "perf", "ci", "build", "style", "revert", "deps", "dependabot", "renovate":
		return false, true
	}
	return false, false
}

// isFeature tells whether a commit made outside Shipwerk adds a feature.
func isFeature(subject, body string) bool {
	title := subject
	m := mergedPR.FindStringSubmatch(subject)
	if m == nil {
		m = mergedBranch.FindStringSubmatch(subject)
	}
	if m != nil {
		if prefix, _, ok := strings.Cut(m[1], "/"); ok {
			if feature, known := changeType(prefix); known {
				return feature
			}
		}
		// GitHub puts the pull request's title in the body.
		title, _, _ = strings.Cut(strings.TrimSpace(body), "\n")
	}
	if m := commitType.FindStringSubmatch(title); m != nil {
		if feature, known := changeType(m[1]); known {
			return feature
		}
	}
	return adds.MatchString(title) && !addsUpkeep.MatchString(title)
}
