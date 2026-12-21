package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/checkout"
	"github.com/wigy/shipwerk/internal/importer"
	"github.com/wigy/shipwerk/internal/store"
)

// Importing a project: its name and repository, then the import agent's
// analysis, then the same steps as a new project.
func TestImportWizard(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	upstream := filepath.Join(tmp, "shop.git")
	for _, args := range [][]string{{"init", "-q", "-b", "master", upstream}, {"-C", upstream, "commit", "-q", "--allow-empty", "-m", "first"}} {
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	st, err := store.Open(ctx, filepath.Join(tmp, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	actor, _ := st.ActorByName(ctx, "wigy")
	reply := `{"vision": {"source": "sketched", "markdown": "A sketch: a shop."},
		"modules": [{"key": "cart", "title": "Cart", "summary": "Holds items.", "status": "complete"}],
		"test_commands": {"shop": "make test"}, "questions": [{"question": "Who buys?"}]}`
	srv, err := New(st, actor, Options{SpecRunner: specAgent(reply), Checkouts: &checkout.Checkouts{Store: st, Dir: filepath.Join(tmp, "repos")}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	post := func(path string, form url.Values) (int, string, string) {
		t.Helper()
		res, err := client.PostForm(ts.URL+path, form)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, res.Header.Get("Location"), string(b)
	}
	contains := func(body string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("page lacks %q", want)
			}
		}
	}

	contains(get(t, ts.URL+"/"), `href="/projects/import"`)
	contains(get(t, ts.URL+"/projects/import"), `action="/projects/import"`, "Name and repository", "Code analysis")

	// A bad URL creates nothing.
	if code, _, body := post("/projects/import", url.Values{"name": {"Shop"}, "url": {"nope"}, "default_branch": {"main"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("bad URL: %d", code)
	} else {
		contains(body, "URL: expected")
	}
	// So do a repository that isn't there, one without commits and a
	// branch it doesn't have; the refusal names the right branch.
	if out, err := exec.Command("git", "init", "-q", filepath.Join(tmp, "empty")).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	for _, c := range []struct{ url, branch, want string }{
		{"file://" + filepath.Join(tmp, "none"), "", "the repository can&#39;t be read"},
		{"file://" + filepath.Join(tmp, "empty"), "", "the repository is empty"},
		{"file://" + upstream, "main", "its default branch is &#34;master&#34;"},
	} {
		code, _, body := post("/projects/import", url.Values{"name": {"Shop"}, "url": {c.url}, "default_branch": {c.branch}})
		if code != http.StatusUnprocessableEntity {
			t.Errorf("%s %s: %d", c.url, c.branch, code)
		}
		contains(body, c.want, `value="`+c.url+`"`)
	}
	if ps, _ := st.Projects(ctx); len(ps) != 0 {
		t.Fatalf("projects: %+v", ps)
	}

	code, loc, _ := post("/projects/import", url.Values{"name": {"Shop"}, "url": {"file://" + upstream}, "default_branch": {""}})
	if code != http.StatusSeeOther || loc != "/projects/1/setup/analysis" {
		t.Fatalf("import: %d %s", code, loc)
	}
	// The URL names the repository, which tells its branch. When the branch
	// goes wrong later the analysis fails; with it fixed, Try again imports.
	var run store.Run
	wait := func() {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			runs, _ := st.AgentRuns(ctx, 1, importer.AgentKey, 1)
			if len(runs) > 0 && runs[0].Status != "running" {
				run = runs[0]
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("the import did not end")
			}
		}
	}
	wait()
	repos, _ := st.Repositories(ctx, 1)
	if len(repos) != 1 || repos[0].Name != "shop" || repos[0].DefaultBranch != "master" || run.Status != "done" {
		t.Fatalf("repos %+v, run %s %s", repos, run.Status, run.Error)
	}
	repos[0].DefaultBranch = "gone"
	if err := st.UpdateRepository(ctx, repos[0], actor.ID); err != nil {
		t.Fatal(err)
	}
	post("/projects/1/import/runs", nil)
	wait()
	if run.Status != "failed" || !strings.Contains(run.Error, "no branch origin/gone") {
		t.Fatalf("without the branch: %s %s", run.Status, run.Error)
	}
	contains(get(t, ts.URL+"/projects/1/setup/analysis"), "The analysis failed", "Try again", "Repository settings")

	repos[0].DefaultBranch = "master"
	if err := st.UpdateRepository(ctx, repos[0], actor.ID); err != nil {
		t.Fatal(err)
	}
	if code, loc, _ := post("/projects/1/import/runs", nil); code != http.StatusSeeOther || loc != "/projects/1/setup/analysis" {
		t.Fatalf("retry: %d %s", code, loc)
	}
	wait()
	if run.Status != "done" {
		t.Fatalf("run: %s %s", run.Status, run.Error)
	}
	// Both analyses that succeeded asked their question.
	contains(get(t, ts.URL+"/projects/1/setup/analysis"), "sketched one from the code", "1 modules: 1 complete", "Cart",
		"tests <code>make test</code>", "asked 2 questions:", `href="/projects/1/setup/deployment"`)
	// The later steps follow the import's steps.
	contains(get(t, ts.URL+"/projects/1/setup/involvement"), "Code analysis")
	// The project's pages lead back to the wizard, which opens at the
	// analysis and links to every later step.
	for _, page := range []string{"/projects/1", "/projects/1/settings"} {
		contains(get(t, ts.URL+page), `href="/projects/1/setup"`)
	}
	contains(get(t, ts.URL+"/projects/1/setup"), "The import agent has read the code", `href="/projects/1/setup/involvement"`)
}
