package web

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/deploy"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/workflow"
)

// deployEnv has a repository whose agent checkout has a bare origin, and a
// deployer whose ssh is a script that succeeds.
func deployEnv(t *testing.T) (*testEnv, *deploy.Deployer, int64) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	origin, local := filepath.Join(dir, "origin.git"), filepath.Join(dir, "local")
	for _, args := range [][]string{
		{"git", "init", "--quiet", "--bare", "-b", "main", origin},
		{"git", "clone", "--quiet", origin, local},
		{"git", "-C", local, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "--allow-empty", "-m", "one"},
		{"git", "-C", local, "push", "--quiet", "origin", "HEAD:main"},
	} {
		if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	ssh := filepath.Join(dir, "ssh")
	os.WriteFile(ssh, []byte("#!/bin/sh\ncat >/dev/null\necho 'Started app'\n"), 0o755)
	e := workEnv(t)
	d := &deploy.Deployer{Store: e.st, SSH: ssh}
	e.srv.opts.Deployer = d
	if err := e.st.DeleteRepository(ctx, 1, 1); err != nil { // the example one; releases use the first
		t.Fatal(err)
	}
	repoID, err := e.st.AddRepository(ctx, store.Repository{ProjectID: 1, Name: "app", URL: "https://github.com/o/app",
		DefaultBranch: "main", LocalPath: local}, e.actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	return e, d, repoID
}

func TestDeploySettings(t *testing.T) {
	ctx := context.Background()
	e, d, repoID := deployEnv(t)
	form := url.Values{"repository": {strconv.FormatInt(repoID, 10)}, "host": {"deploy@qa"}, "port": {"22"},
		"dir": {"~/app"}, "container": {"Bad Name"}, "action": {"save"}}
	res, body := e.post(t, "/projects/1/deploy/qa", form)
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "container: use lower-case") || !strings.Contains(body, `value="deploy@qa"`) {
		t.Fatalf("invalid target: %d", res.StatusCode)
	}
	form.Set("container", "app")
	if res, _ := e.post(t, "/projects/1/deploy/qa", form); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", res.StatusCode)
	}
	if tg, err := e.st.TestTarget(ctx, 1); err != nil || tg.Env != store.EnvQA || tg.Container != "app" {
		t.Fatalf("%+v %v", tg, err)
	}
	if body := get(t, e.ts.URL+"/projects/1/settings"); !strings.Contains(body, `id="deploy-qa"`) || !strings.Contains(body, "Deploy now") {
		t.Error("settings lack the QA target")
	}
	res, _ = e.post(t, "/projects/1/deploy/qa/run", url.Values{})
	if res.StatusCode != http.StatusSeeOther || !strings.HasPrefix(res.Header.Get("Location"), "/projects/1/deployments/") {
		t.Fatalf("deploy now: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	d.Wait()
	if body := get(t, e.ts.URL+res.Header.Get("Location")); !strings.Contains(body, "Started app") || !strings.Contains(body, "pill-deploy-done") {
		t.Errorf("deployment page:\n%s", body)
	}
	const none = `value="none" checked`
	if body := get(t, e.ts.URL+"/projects/1/settings"); !strings.Contains(body, "No QA server") || strings.Contains(body, none) {
		t.Error("No QA server isn't offered, or chosen while there is one")
	}
	// Saving "No QA server" removes it, whatever else the form holds.
	form.Set("kind", "none")
	form.Set("action", "save")
	if res, _ := e.post(t, "/projects/1/deploy/qa", form); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("remove: %d", res.StatusCode)
	}
	if _, err := e.st.TestTarget(ctx, 1); err != store.ErrNotFound {
		t.Errorf("QA target kept: %v", err)
	}
	if body := get(t, e.ts.URL+"/projects/1/settings"); !strings.Contains(body, none) || !strings.Contains(body, `id="deploy-qa" data-kind="none"`) {
		t.Error("No QA server isn't chosen without one")
	}
	if res, _ := e.post(t, "/projects/1/deploy/production", form); res.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("production on no server: %d", res.StatusCode)
	}
	if res, _ := e.post(t, "/projects/1/deploy/dev", form); res.StatusCode != http.StatusNotFound {
		t.Errorf("unknown env: %d", res.StatusCode)
	}
}

func TestWorkItemDeploy(t *testing.T) {
	ctx := context.Background()
	e, d, repoID := deployEnv(t)
	work := workflow.New(e.st)
	work.Register(workflow.StageQA, workflow.QAStage{Store: e.st, Deploy: d})
	e.srv.opts.Work = work
	if err := e.st.SetDeployTarget(ctx, store.DeployTarget{ProjectID: 1, Env: store.EnvProduction, RepositoryID: repoID,
		Host: "h", Dir: "/srv/app", Container: "app"}, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	id, err := work.Create(ctx, store.WorkItem{ProjectID: 1, Type: store.WorkBug, Title: "Crash"}, true, e.actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	w := e.item(t, id)
	if _, err := e.st.AddFollowUpSpec(ctx, w, store.Spec{Title: "Fix", BodyMD: "b", TestMD: "1. Open **/x**"}, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	work.Tick(ctx)
	e.act(t, id, workflow.EvSucceed, "") // specs
	work.Tick(ctx)
	e.act(t, id, workflow.EvSucceed, "") // coding
	work.Tick(ctx)
	path := "/projects/1/work/" + strconv.FormatInt(id, 10)
	body := get(t, e.ts.URL+path)
	for _, want := range []string{"Manual testing", "Production (h)", "Deploy to Production (h)", "Open <strong>/x</strong>", "Report qa done"} {
		if !strings.Contains(body, want) {
			t.Errorf("item page lacks %q", want)
		}
	}
	if res, _ := e.post(t, path+"/deploy", url.Values{}); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("deploy: %d", res.StatusCode)
	}
	d.Wait()
	work.Tick(ctx)
	work.Tick(ctx)
	if w := e.item(t, id); !strings.Contains(w.Message, "Deployed") {
		t.Fatalf("%s %q", w.State, w.Message)
	}
	if res, body := e.post(t, path+"/deploy", url.Values{}); res.StatusCode != http.StatusConflict || !strings.Contains(body, "wait for a deployment now") {
		t.Errorf("second deploy: %d", res.StatusCode)
	}
}

func TestLocalTargetSettings(t *testing.T) {
	ctx := context.Background()
	e, _, repoID := deployEnv(t)
	e.srv.opts.LocalLLMBaseURL = "http://127.0.0.1:8080/local-llm"
	if body := get(t, e.ts.URL+"/projects/1/settings"); !strings.Contains(body, `id="deploy-qa" data-kind="none"`) {
		t.Error("without a QA target the form doesn't say so")
	}
	form := url.Values{"kind": {"local"}, "repository": {strconv.FormatInt(repoID, 10)}, "dir": {"~/qa"},
		"build_cmd": {"go build -o app ."}, "start_cmd": {"./app -addr 127.0.0.1:8080"}, "url": {"http://127.0.0.1:8080"}, "action": {"save"}}
	if res, body := e.post(t, "/projects/1/deploy/qa", form); res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "port 8080 is this Shipwerk") {
		t.Fatalf("own port: %d", res.StatusCode)
	}
	form.Set("start_cmd", "./app -addr 127.0.0.1:8081")
	form.Set("url", "http://127.0.0.1:8081")
	if res, _ := e.post(t, "/projects/1/deploy/qa", form); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", res.StatusCode)
	}
	tg, err := e.st.DeployTarget(ctx, 1, store.EnvQA)
	if err != nil || !tg.Local() || tg.StartCmd != "./app -addr 127.0.0.1:8081" || !filepath.IsAbs(tg.Dir) || tg.Label() != "QA (this machine)" {
		t.Fatalf("%+v %v", tg, err)
	}
}

// A production server over SSH may push its image to a registry and run
// scripts before and after deploying.
func TestDeployImageAndScriptSettings(t *testing.T) {
	ctx := context.Background()
	e, _, repoID := deployEnv(t)
	form := url.Values{"repository": {strconv.FormatInt(repoID, 10)}, "kind": {"ssh"}, "host": {"deploy@prod"}, "port": {"22"},
		"dir": {"~/app"}, "container": {"app"}, "image": {"MyOrg/App:latest"}, "pre_script": {"echo 'before'\r\n"},
		"post_script": {"echo after"}, "action": {"save"}}
	if res, body := e.post(t, "/projects/1/deploy/production", form); res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "image: a registry repository") {
		t.Fatalf("bad image: %d", res.StatusCode)
	}
	form.Set("image", "myorg/app")
	if res, _ := e.post(t, "/projects/1/deploy/production", form); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", res.StatusCode)
	}
	tg, err := e.st.DeployTarget(ctx, 1, store.EnvProduction)
	if err != nil || tg.Image != "myorg/app" || tg.PreScript != "echo 'before'" || tg.PostScript != "echo after" {
		t.Fatalf("%+v %v", tg, err)
	}
	body := get(t, e.ts.URL+"/projects/1/settings")
	for _, want := range []string{`name="image" value="myorg/app"`, "echo &#39;before&#39;</textarea>", "SHIPWERK_APP_VERSION"} {
		if !strings.Contains(body, want) {
			t.Errorf("settings lack %q", want)
		}
	}
	// Other kinds keep none.
	form.Set("kind", "local")
	form.Set("dir", "/tmp/app-local")
	form.Set("start_cmd", "./app")
	form.Set("url", "http://127.0.0.1:18081")
	if res, _ := e.post(t, "/projects/1/deploy/production", form); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("local: %d", res.StatusCode)
	}
	if tg, _ := e.st.DeployTarget(ctx, 1, store.EnvProduction); tg.Image != "" || tg.PreScript != "" {
		t.Errorf("local target kept %+v", tg)
	}
}
