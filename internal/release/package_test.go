package release

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

// files commits files (path to content) on main and pushes them.
func (e *env) files(t *testing.T, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(e.local, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tgit(t, e.local, "add", "-A")
	tgit(t, e.local, "commit", "--quiet", "-m", "files")
	tgit(t, e.local, "push", "--quiet", "origin", "HEAD:main")
	tgit(t, e.local, "fetch", "--quiet", "origin")
}

func TestPackageVersion(t *testing.T) {
	for name, c := range map[string]struct {
		files      map[string]string
		want, file string
	}{
		"none":       {map[string]string{"a.txt": "x"}, "v0.0.0", ""},
		"root":       {map[string]string{"package.json": `{"version":"2.3.4"}`}, "v2.3.4", "package.json"},
		"prerelease": {map[string]string{"package.json": `{"version":"2.3.4-beta.1"}`}, "v2.3.4", "package.json"},
		"broken":     {map[string]string{"package.json": `{"version":`}, "v0.0.0", ""},
		"not semver": {map[string]string{"package.json": `{"version":7}`}, "v0.0.0", ""},
		"workspaces": {map[string]string{"package.json": `{"workspaces":["packages/*"]}`, "packages/a/package.json": `{"version":"0.9.0"}`,
			"packages/b/package.json": `{"version":"0.287.0"}`, "test/fixture/package.json": `{"version":"9.0.0"}`}, "v0.287.0", "packages/b/package.json"},
		"workspaces object": {map[string]string{"package.json": `{"workspaces":{"packages":["./libs/**","!libs/old"]}}`,
			"libs/x/y/package.json": `{"version":"1.1.0"}`, "libs/old/package.json": `{"version":"5.0.0"}`}, "v1.1.0", "libs/x/y/package.json"},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			e.files(t, c.files)
			if v, file := packageVersion(context.Background(), e.local, "origin/main"); v.String() != c.want || file != c.file {
				t.Errorf("%s in %q", v, file)
			}
		})
	}
}

// The next version follows package.json, until a release is higher.
func TestReleaseFollowsPackageJSON(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	e.files(t, map[string]string{"package.json": `{"version":"0.287.0"}`})
	e.waiting(t, store.WorkFeature, "A", e.commits[1]) // before the version was set
	p, err := e.r.Plan(ctx, 1)
	if err != nil || p.Version.String() != "v0.288.0" || p.After != "v0.287.0" || p.AfterFile != "package.json" {
		t.Fatalf("plan %s after %q in %q: %v %s", p.Version, p.After, p.AfterFile, err, p.Problem)
	}
	if v, err := e.r.BuildVersion(ctx, 1, e.commits[1]); err != nil || v != "v0.288.0-rc.2+"+e.commits[1][:7] {
		t.Errorf("candidate %q %v", v, err)
	}
	if _, err := e.r.Release(ctx, 1, "", e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	e.waiting(t, store.WorkBug, "B", e.commits[2])
	if p, _ = e.r.Plan(ctx, 1); p.Version.String() != "v0.288.1" || p.After != "" {
		t.Fatalf("after a release: %s after %q", p.Version, p.After)
	}
}
