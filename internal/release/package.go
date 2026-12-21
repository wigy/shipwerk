package release

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"strings"
)

// A version in package.json may have a suffix (1.2.0-beta.1), which a
// release version has not.
var packageVersionRE = regexp.MustCompile(`^(\d{1,6}\.\d{1,6}\.\d{1,6})([-+].*)?$`)

// packageVersion is the version the code gives itself in package.json at
// ref: the root file's, or without one the highest of its workspaces'. file
// is where it stands; empty if there is none. Unreadable files count as
// having no version.
func packageVersion(ctx context.Context, dir, ref string) (v Version, file string) {
	read := func(name string) (version string, workspaces json.RawMessage) {
		out, err := git(ctx, dir, "show", ref+":"+name)
		if err != nil {
			return "", nil
		}
		var p struct {
			Version    any             `json:"version"`
			Workspaces json.RawMessage `json:"workspaces"`
		}
		if json.Unmarshal([]byte(out), &p) != nil {
			return "", nil
		}
		version, _ = p.Version.(string)
		return version, p.Workspaces
	}
	parse := func(s string) (Version, bool) {
		m := packageVersionRE.FindStringSubmatch(strings.TrimSpace(s))
		if m == nil {
			return Version{}, false
		}
		v, err := ParseVersion(m[1])
		return v, err == nil
	}

	root, workspaces := read("package.json")
	if v, ok := parse(root); ok {
		return v, "package.json"
	}
	patterns := workspacePatterns(workspaces)
	if len(patterns) == 0 {
		return Version{}, ""
	}
	files, err := git(ctx, dir, "ls-tree", "-r", "--name-only", ref)
	if err != nil {
		return Version{}, ""
	}
	for _, name := range strings.Split(files, "\n") {
		if path.Base(name) != "package.json" || !inWorkspace(patterns, path.Dir(name)) {
			continue
		}
		s, _ := read(name)
		if got, ok := parse(s); ok && (file == "" || v.Less(got)) {
			v, file = got, name
		}
	}
	return v, file
}

// workspacePatterns reads package.json's workspaces: a list of folders, or
// an object with the list as packages.
func workspacePatterns(raw json.RawMessage) []string {
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		return list
	}
	var obj struct {
		Packages []string `json:"packages"`
	}
	json.Unmarshal(raw, &obj)
	return obj.Packages
}

func inWorkspace(patterns []string, dir string) bool {
	in := false
	for _, p := range patterns {
		p, not := strings.CutPrefix(p, "!")
		p = path.Clean(p)
		ok, _ := path.Match(p, dir)
		if prefix, deep := strings.CutSuffix(p, "/**"); deep && strings.HasPrefix(dir, prefix+"/") {
			ok = true
		}
		if ok {
			in = !not
		}
	}
	return in
}
