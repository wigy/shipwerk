package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/workflow"
)

// Every link on the main pages must resolve (catches template path mistakes).
func TestPageLinksResolve(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SeedExample(context.Background()); err != nil { // the example project
		t.Fatal(err)
	}
	defer st.Close()
	actor, _ := st.ActorByName(ctx, "wigy")
	srv, err := New(st, actor, Options{Work: workflow.New(st)})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	href := regexp.MustCompile(`href="(/[^"#]*)"`)
	for _, page := range []string{"/", "/projects/1", "/projects/1/planning", "/projects/1/planning/questions", "/settings",
		"/projects/1/docs/vision", "/projects/1/milestones", "/projects/1/milestones/1", "/projects/1/decisions", "/projects/1/decisions/1",
		"/projects/1/settings", "/projects/1/specs", "/projects/1/workflows", "/settings/checkpoints", "/projects/1/jobs", "/overview", "/projects/1/work", "/projects/1/work/new", "/projects/1/telemetry"} {
		body := get(t, ts.URL+page)
		for _, m := range href.FindAllStringSubmatch(body, -1) {
			if res, err := http.Get(ts.URL + m[1]); err != nil || res.StatusCode != 200 {
				t.Errorf("%s links to %s: %v %v", page, m[1], res.Status, err)
			}
		}
	}
}

func get(t *testing.T, url string) string {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("GET %s: %s", url, res.Status)
	}
	b, _ := io.ReadAll(res.Body)
	return string(b)
}

// A new database has no project; the wizard makes one and sets up its
// repository, deployment and level of human involvement.
func TestNewProjectWizard(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	actor, _ := st.ActorByName(ctx, "wigy")
	srv, err := New(st, actor, Options{Work: workflow.New(st)})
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
	contains := func(body, want string) {
		t.Helper()
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}

	contains(get(t, ts.URL+"/"), `href="/projects/new"`)
	contains(get(t, ts.URL+"/projects/new"), `action="/projects"`)

	// 1. Name.
	if code, _, body := post("/projects", url.Values{"name": {""}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("no name: %d", code)
	} else {
		contains(body, "give the project a name")
	}
	code, loc, _ := post("/projects", url.Values{"name": {"Webshop"}, "description": {"Sells things"}})
	if code != http.StatusSeeOther || loc != "/projects/1/setup/repository" {
		t.Fatalf("create: %d %s", code, loc)
	}
	if code, _, body := post("/projects", url.Values{"name": {"webshop"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("duplicate: %d", code)
	} else {
		contains(body, "exists already")
	}

	// 2. Repository.
	contains(get(t, ts.URL+loc), "Skip for now")
	if code, _, body := post("/projects/1/repositories", url.Values{"back": {"setup"}, "name": {"shop"}, "url": {""}, "default_branch": {"main"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("bad repository: %d", code)
	} else {
		contains(body, "Set up Webshop")
	}
	code, loc, _ = post("/projects/1/repositories", url.Values{"back": {"setup"}, "name": {"shop"},
		"url": {"https://github.com/example/shop"}, "default_branch": {"main"}, "test_cmd": {"npm test"}})
	if code != http.StatusSeeOther || loc != "/projects/1/setup/repository" {
		t.Fatalf("repository: %d %s", code, loc)
	}
	contains(get(t, ts.URL+loc), "github.com/example/shop")
	if repos, _ := st.Repositories(ctx, 1); len(repos) != 1 || repos[0].TestCmd != "npm test" {
		t.Fatalf("repositories: %+v", repos)
	}

	// 3. Deployment.
	body := get(t, ts.URL+"/projects/1/setup/deployment")
	contains(body, `name="back" value="setup"`)
	if code, _, body := post("/projects/1/deploy/qa", url.Values{"back": {"setup"}, "action": {"save"}, "kind": {"local"},
		"repository": {"1"}, "dir": {"/srv/shop-qa"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("bad target: %d", code)
	} else {
		contains(body, "start command")
		contains(body, "Set up Webshop")
	}
	code, loc, _ = post("/projects/1/deploy/qa", url.Values{"back": {"setup"}, "action": {"save"}, "kind": {"local"},
		"repository": {"1"}, "dir": {"/srv/shop-qa"}, "start_cmd": {"./shop"}, "url": {"http://127.0.0.1:8099"}})
	if code != http.StatusSeeOther || loc != "/projects/1/setup/deployment#deploy-qa" {
		t.Fatalf("target: %d %s", code, loc)
	}
	if _, err := st.DeployTarget(ctx, 1, store.EnvQA); err != nil {
		t.Fatal(err)
	}

	// 4. Human involvement.
	body = get(t, ts.URL+"/projects/1/setup/involvement")
	contains(body, `value="balanced" required checked`)
	contains(body, `name="tests" value="unit" required checked`)
	if code, _, _ := post("/projects/1/setup/involvement", url.Values{"preset": {"reckless"}, "tests": {"unit"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown level: %d", code)
	}
	if code, _, body := post("/projects/1/setup/involvement", url.Values{"preset": {"autonomous"}, "tests": {"none"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("autonomous without tests: %d", code)
	} else {
		contains(body, "choose unit tests or more")
	}
	if c, _ := st.ProjectCheckpoint(ctx, 1, "merge_pr"); c.IsAuto() {
		t.Error("a refused choice was partly applied")
	}
	code, loc, _ = post("/projects/1/setup/involvement", url.Values{"preset": {"autonomous"}, "tests": {"integration"}})
	if code != http.StatusSeeOther || loc != "/projects/1/docs/vision" {
		t.Fatalf("involvement: %d %s", code, loc)
	}
	if c, _ := st.ProjectCheckpoint(ctx, 1, "merge_pr"); !c.IsAuto() {
		t.Error("autonomous didn't make merging automatic")
	}
	if c, _ := st.ProjectCheckpoint(ctx, 1, "release_live"); c.IsAuto() {
		t.Error("autonomous releases on its own")
	}
	if c, _ := st.ProjectCheckpoint(ctx, 1, "automated_tests"); c.Mode != "integration" {
		t.Errorf("test level: %s", c.Mode)
	}
	body = get(t, ts.URL+"/projects/1/setup/involvement")
	contains(body, `value="autonomous" required checked`)
	contains(body, `name="tests" value="integration" required checked`)
	get(t, ts.URL+loc)

	// Without an import the wizard opens again at the repository.
	body = get(t, ts.URL+"/projects/1/setup")
	contains(body, "Add another repository")
	contains(body, `href="/projects/1/setup/involvement"`)

	// The settings page still saves to itself.
	code, loc, _ = post("/projects/1/deploy/qa", url.Values{"action": {"remove"}})
	if code != http.StatusSeeOther || loc != "/projects/1/settings#deploy-qa" {
		t.Fatalf("settings: %d %s", code, loc)
	}
	for _, page := range []string{"/projects/new", "/projects/1/setup/repository", "/projects/1/setup/deployment", "/projects/1/setup/involvement"} {
		for _, m := range regexp.MustCompile(`href="(/[^"#]*)"`).FindAllStringSubmatch(get(t, ts.URL+page), -1) {
			if res, err := http.Get(ts.URL + m[1]); err != nil || res.StatusCode != 200 {
				t.Errorf("%s links to %s: %v", page, m[1], err)
			}
		}
	}
	if res, _ := http.Get(ts.URL + "/projects/1/setup/other"); res.StatusCode != http.StatusNotFound {
		t.Errorf("unknown step: %s", res.Status)
	}
}

// Agents' models are chosen from a list; a model saved before stays
// selectable.
func TestAgentModelList(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, Options{})
	save := func(model string) string {
		_, body := e.post(t, "/settings/agents/coder", url.Values{"provider": {"claude-code"}, "model": {model},
			"max_parallel": {"1"}, "system_prompt": {"p"}})
		return body
	}
	save("claude-haiku-5-5")
	if a, _ := e.st.Agent(ctx, "coder"); a.Model != "claude-haiku-5-5" {
		t.Fatalf("model %q", a.Model)
	}
	if body := save("gpt-9"); !strings.Contains(body, "choose one of the listed models") {
		t.Error("an unlisted model was saved")
	}
	if err := e.st.UpdateAgent(ctx, "coder", "claude-code", "claude-old-1", "p", 1, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	res, err := http.Get(e.ts.URL + "/settings")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	page := string(b)
	for _, want := range []string{`<select name="model" required>`, `value="claude-opus-5-5"`, `value="claude-old-1" selected>claude-old-1 (not in the list)`} {
		if !strings.Contains(page, want) {
			t.Errorf("settings lack %q", want)
		}
	}
	save("claude-old-1") // kept as it is
	if a, _ := e.st.Agent(ctx, "coder"); a.Model != "claude-old-1" {
		t.Errorf("model %q", a.Model)
	}
}
