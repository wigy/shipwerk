package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/checkout"
	"github.com/wigy/shipwerk/internal/github"
)

// Adding a repository clones it; a failure shows on its card with a button
// to try again, and a corrected URL clones by itself.
func TestRepositoryCheckout(t *testing.T) {
	e := newEnv(t, Options{})
	tmp := t.TempDir()
	e.srv.checkouts = &checkout.Checkouts{Store: e.st, Dir: filepath.Join(tmp, "repos")}
	good := filepath.Join(tmp, "good")
	if out, err := exec.Command("git", "init", "-q", "-b", "main", good).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	form := url.Values{"name": {"app"}, "url": {"file://" + filepath.Join(tmp, "bad")}, "default_branch": {"main"}, "local_path": {"/etc"}}
	if res, body := e.post(t, "/projects/1/repositories", form); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("add: %d %s", res.StatusCode, body)
	}
	const status = "/projects/1/repositories/2/checkout"
	await := func(want string) string {
		t.Helper()
		var page string
		for range 500 {
			if page = get(t, e.ts.URL+status); strings.Contains(page, want) {
				return page
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("no %q in %s", want, page)
		return ""
	}
	if page := await("Cloning failed"); !strings.Contains(page, "Try again") {
		t.Errorf("no retry: %s", page)
	}
	for _, page := range []string{"/projects/1/settings", "/projects/1/setup/repository"} {
		if p := get(t, e.ts.URL+page); !strings.Contains(p, `data-live-url="`+status) || !strings.Contains(p, "Cloning failed") || strings.Contains(p, "local_path") {
			t.Errorf("%s doesn't show the state, or asks for a folder", page)
		}
	}
	if res, _ := e.post(t, status, nil); res.StatusCode != http.StatusSeeOther {
		t.Errorf("try again: %d", res.StatusCode)
	}
	form.Set("url", "file://"+good)
	req, _ := http.NewRequest("PUT", e.ts.URL+"/projects/1/repositories/2", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusNoContent {
		t.Fatalf("save: %v %v", res, err)
	}
	res.Body.Close()
	await("✓ Cloned")
	if r, _ := e.st.Repository(t.Context(), 1, 2); r.LocalPath != filepath.Join(tmp, "repos", "p1-app") {
		t.Errorf("cloned to %s", r.LocalPath)
	}
}

// Neither adding a repository nor changing one takes a branch it lacks.
func TestRepositoryBranch(t *testing.T) {
	e := newEnv(t, Options{})
	tmp := t.TempDir()
	e.srv.checkouts = &checkout.Checkouts{Store: e.st, Dir: filepath.Join(tmp, "repos")}
	repo := filepath.Join(tmp, "app")
	for _, args := range [][]string{{"init", "-q", "-b", "master", repo},
		{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	form := url.Values{"name": {"app"}, "url": {"file://" + repo}, "default_branch": {"main"}}
	for _, back := range []string{"", "setup"} {
		form.Set("back", back)
		if res, body := e.post(t, "/projects/1/repositories", form); res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "its default branch is &#34;master&#34;") {
			t.Errorf("add (back=%q): %d", back, res.StatusCode)
		}
	}
	form.Set("default_branch", "master")
	if res, _ := e.post(t, "/projects/1/repositories", form); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("add: %d", res.StatusCode)
	}
	save := func(branch string) int {
		form.Set("default_branch", branch)
		req, _ := http.NewRequest("PUT", e.ts.URL+"/projects/1/repositories/2", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if code := save("main"); code != http.StatusUnprocessableEntity {
		t.Errorf("save main: %d", code)
	}
	if code := save("master"); code != http.StatusNoContent {
		t.Errorf("save master: %d", code)
	}
	if r, _ := e.st.Repository(t.Context(), 1, 2); r.DefaultBranch != "master" {
		t.Errorf("branch %s", r.DefaultBranch)
	}
	// Let the background clone end before the folder goes.
	if _, err := e.srv.checkouts.Ensure(t.Context(), 1, 2); err != nil {
		t.Error(err)
	}
}

type fakeCreator struct {
	made   []string
	refuse error
}

func (f *fakeCreator) CreateRepo(ctx context.Context, r github.Repo, private bool) error {
	if f.refuse != nil {
		return f.refuse
	}
	f.made = append(f.made, fmt.Sprintf("%s private=%v", r, private))
	return nil
}

// A GitHub repository the clone didn't find can be created, private or
// public as the person chooses; a failure shows on the card.
func TestCreateRepository(t *testing.T) {
	gh := &fakeCreator{}
	e := newEnv(t, Options{Repos: gh})
	ctx := t.Context()
	const status, create = "/projects/1/repositories/1/checkout", "/projects/1/repositories/1/create"
	if p := get(t, e.ts.URL+status); strings.Contains(p, "Create private") {
		t.Errorf("offered before a clone failed: %s", p)
	}
	e.st.SetCheckout(ctx, 1, "", "git clone: exit status 128: remote: Repository not found.\nfatal: repository 'https://github.com/wigy/shipwerk/' not found")
	for _, page := range []string{status, "/projects/1/settings", "/projects/1/setup/repository"} {
		if p := get(t, e.ts.URL+page); !strings.Contains(p, "Create private repository") || !strings.Contains(p, "Create public repository") {
			t.Errorf("%s doesn't offer creating", page)
		}
	}
	if res, _ := e.post(t, create, nil); res.StatusCode != http.StatusBadRequest {
		t.Errorf("no visibility: %d", res.StatusCode)
	}
	if res, _ := e.post(t, create, url.Values{"visibility": {"public"}}); res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/projects/1/settings#repositories" {
		t.Errorf("create: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	if res, _ := e.post(t, create, url.Values{"visibility": {"private"}, "back": {"setup"}}); res.Header.Get("Location") != "/projects/1/setup/repository" {
		t.Errorf("from the wizard back to %s", res.Header.Get("Location"))
	}
	if got := strings.Join(gh.made, "; "); got != "wigy/shipwerk private=false; wigy/shipwerk private=true" {
		t.Errorf("created %s", got)
	}

	gh.refuse = errors.New("GitHub API: name already exists on this account (HTTP 422)")
	e.post(t, create, url.Values{"visibility": {"private"}})
	if p := get(t, e.ts.URL+status); !strings.Contains(p, "Creating the repository on GitHub failed: GitHub API: name already exists") ||
		strings.Contains(p, "Cloning failed") || !strings.Contains(p, "Create private repository") {
		t.Errorf("failure: %s", p)
	}

	// Other failures and other hosts offer nothing.
	e.st.SetCheckout(ctx, 1, "", "git clone: Permission denied (publickey)")
	if p := get(t, e.ts.URL+status); strings.Contains(p, "Create private") {
		t.Errorf("offered for another failure: %s", p)
	}
	e.st.SetCheckout(ctx, 1, "", "fatal: repository not found")
	r, _ := e.st.Repository(ctx, 1, 1)
	r.URL = "https://gitlab.com/wigy/shipwerk"
	if err := e.st.UpdateRepository(ctx, r, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	if p := get(t, e.ts.URL+status); strings.Contains(p, "Create private") {
		t.Errorf("offered off GitHub: %s", p)
	}
	if res, _ := e.post(t, create, url.Values{"visibility": {"private"}}); res.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("created off GitHub: %d", res.StatusCode)
	}
}

func TestSaveMaxJobs(t *testing.T) {
	e := newEnv(t, Options{})
	if p := get(t, e.ts.URL+"/projects/1/settings"); !strings.Contains(p, `name="max_jobs"`) || !strings.Contains(p, `value="1"`) {
		t.Fatal("settings page lacks Jobs at a time")
	}
	put := func(v string) int {
		req, _ := http.NewRequest(http.MethodPut, e.ts.URL+"/projects/1/settings/jobs", strings.NewReader("max_jobs="+v))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if c := put("3"); c != 200 {
		t.Fatalf("save: %d", c)
	}
	if n, _ := e.st.MaxJobs(t.Context(), 1); n != 3 {
		t.Errorf("stored %d", n)
	}
	if put("x") != http.StatusUnprocessableEntity || put("11") != http.StatusUnprocessableEntity {
		t.Error("bad values accepted")
	}
}
