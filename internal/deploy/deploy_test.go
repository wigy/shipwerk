package deploy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// env is a store with project 1, a repository whose agent checkout has a
// bare origin, and a fake ssh that saves the script and runs fakeBody.
type env struct {
	st     *store.Store
	d      *Deployer
	head   string
	script string // where the fake ssh saves its stdin
	repoID int64
}

func setup(t *testing.T, fakeBody string) *env {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SeedExample(context.Background()); err != nil { // the example project
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	origin, local := filepath.Join(dir, "origin.git"), filepath.Join(dir, "local")
	run(t, dir, "git", "init", "--quiet", "--bare", "-b", "main", origin)
	run(t, dir, "git", "clone", "--quiet", origin, local)
	run(t, local, "git", "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "--allow-empty", "-m", "one")
	run(t, local, "git", "push", "--quiet", "origin", "HEAD:main")
	head := run(t, local, "git", "rev-parse", "HEAD")
	repoID, err := st.AddRepository(ctx, store.Repository{ProjectID: 1, Name: "app", URL: "https://github.com/org/app",
		DefaultBranch: "main", LocalPath: local}, 1)
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "script")
	ssh := filepath.Join(dir, "ssh")
	// Rollbacks find nothing to roll back, as after a failure before the
	// running container was replaced; the call after the app answers does
	// nothing; the deployment's own script is recorded.
	os.WriteFile(ssh, []byte("#!/bin/sh\nin=$(cat)\ncase \"$in\" in *'Rolled back:'*) exit 10;; *'docker run'*) ;; *) exit 0;; esac\n"+
		"echo \"$@\" > "+script+".args\nprintf '%s\\n' \"$in\" > "+script+"\n"+fakeBody+"\n"), 0o755)
	return &env{st: st, d: &Deployer{Store: st, SSH: ssh, HealthEvery: 10 * time.Millisecond, HealthTimeout: time.Second},
		head: head, script: script, repoID: repoID}
}

func (e *env) target(t *testing.T, env, url string) {
	t.Helper()
	if err := e.st.SetDeployTarget(context.Background(), store.DeployTarget{ProjectID: 1, Env: env, RepositoryID: e.repoID,
		Host: "deploy@qa.example.com", Port: 2222, Dir: "~/apps/app", Container: "app", RunArgs: "-p 8080:8080", URL: url}, 1); err != nil {
		t.Fatal(err)
	}
}

func TestDeploy(t *testing.T) {
	ctx := context.Background()
	answered := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answered++; answered < 3 {
			w.WriteHeader(http.StatusBadGateway) // still starting
		}
	}))
	defer srv.Close()
	e := setup(t, `echo "Started app"`)
	if _, err := e.d.Start(ctx, 1, store.EnvQA, 0, 1); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("no target: %v", err)
	}
	e.target(t, store.EnvQA, srv.URL)
	id, err := e.d.Start(ctx, 1, store.EnvQA, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	e.d.Wait()
	dep, err := e.st.Deployment(ctx, 1, id)
	if err != nil || dep.Status != store.DeployDone || dep.Commit != e.head || dep.Error != "" {
		t.Fatalf("%+v %v", dep, err)
	}
	if !strings.Contains(dep.Log, "Started app") || !strings.Contains(dep.Log, "answers") {
		t.Errorf("log:\n%s", dep.Log)
	}
	script, _ := os.ReadFile(e.script)
	for _, want := range []string{`dir="$HOME"/'apps/app'`, "git checkout --quiet --force --detach " + e.head,
		"git clone --quiet 'https://github.com/org/app'", "docker run -d --name app --restart unless-stopped -p 8080:8080 app:" + e.head[:12]} {
		if !strings.Contains(string(script), want) {
			t.Errorf("script lacks %q:\n%s", want, script)
		}
	}
	if args, _ := os.ReadFile(e.script + ".args"); !strings.Contains(string(args), "-p 2222 -- deploy@qa.example.com bash -s") {
		t.Errorf("ssh args: %s", args)
	}
	// Without a telemetry URL a remote app gets no telemetry settings.
	if strings.Contains(string(script), "OTEL_") || !strings.Contains(dep.Log, "No telemetry settings") {
		t.Errorf("telemetry without a URL:\n%s\n%s", script, dep.Log)
	}
}

func TestDeployFailures(t *testing.T) {
	ctx := context.Background()
	e := setup(t, `echo "docker: no such image" >&2; exit 3`)
	e.target(t, store.EnvProduction, "")
	id, err := e.d.Start(ctx, 1, store.EnvProduction, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	e.d.Wait()
	dep, _ := e.st.Deployment(ctx, 1, id)
	if dep.Status != store.DeployFailed || !strings.Contains(dep.Error, "script failed") || !strings.Contains(dep.Log, "no such image") {
		t.Fatalf("%+v", dep)
	}

	// One deployment per environment at a time.
	slow := setup(t, "exec sleep 5")
	slow.target(t, store.EnvQA, "")
	if _, err := slow.d.Start(ctx, 1, store.EnvQA, 0, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := slow.d.Start(ctx, 1, store.EnvQA, 0, 1); !errors.Is(err, store.ErrDeployRunning) {
		t.Errorf("second deployment: %v", err)
	}
	slow.d.Shutdown()
	deps, _ := slow.st.Deployments(ctx, 1, 5)
	if len(deps) != 1 || deps[0].Status != store.DeployFailed || deps[0].Error != "stopped" {
		t.Fatalf("after shutdown: %+v", deps)
	}
}

func TestTargetValidation(t *testing.T) {
	good := store.DeployTarget{Env: store.EnvQA, RepositoryID: 1, Host: "me@host", Dir: "/srv/app", Container: "app"}
	if err := good.Validate(); err != nil || good.Port != 22 {
		t.Fatalf("%v %d", err, good.Port)
	}
	for name, change := range map[string]func(*store.DeployTarget){
		"option host":  func(t *store.DeployTarget) { t.Host = "-oProxyCommand=x" },
		"spaces":       func(t *store.DeployTarget) { t.Host = "a b" },
		"quote in dir": func(t *store.DeployTarget) { t.Dir = "/srv/'x" },
		"container":    func(t *store.DeployTarget) { t.Container = "App;rm" },
		"url":          func(t *store.DeployTarget) { t.URL = "ftp://x" },
		"args newline": func(t *store.DeployTarget) { t.RunArgs = "-p 1:1\nrm -rf /" },
		"env":          func(t *store.DeployTarget) { t.Env = "dev" },
	} {
		tg := good
		change(&tg)
		if err := tg.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestVersionedDeploy(t *testing.T) {
	ctx := context.Background()
	e := setup(t, "true")
	e.target(t, store.EnvQA, "")
	e.d.Version = func(ctx context.Context, projectID int64, commit string) (string, error) {
		return "v1.3.0-rc.2+" + commit[:7], nil
	}
	e.d.TelemetryURL = "https://shipwerk.example.com/"
	id, err := e.d.Start(ctx, 1, store.EnvQA, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	e.d.Wait()
	dep, _ := e.st.Deployment(ctx, 1, id)
	want := "v1.3.0-rc.2+" + e.head[:7]
	if dep.Version != want || !strings.Contains(dep.Log, "Deploying app "+want) {
		t.Fatalf("%+v", dep)
	}
	script, _ := os.ReadFile(e.script)
	token, err := e.st.TelemetryToken(ctx, 1) // the first deployment made it
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"--build-arg VERSION='" + want + "'", "-e APP_VERSION='" + want + "'",
		"app:v1.3.0-rc.2-" + e.head[:7], "-t app:latest",
		"-e 'OTEL_EXPORTER_OTLP_ENDPOINT=https://shipwerk.example.com/otlp'",
		"-e 'OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer%20" + token.Token + "'",
		"-e 'OTEL_RESOURCE_ATTRIBUTES=service.version=" + want + ",deployment.environment.name=qa'",
		"-e 'OTEL_SERVICE_NAME=app'", "-e 'OTEL_METRICS_EXPORTER=none' -p 8080:8080"} {
		if !strings.Contains(string(script), s) {
			t.Errorf("script lacks %q:\n%s", s, script)
		}
	}
	// Without business events the app exports no logs; keeping nothing, it
	// gets no telemetry settings.
	deployScript := func() (string, store.Deployment) {
		t.Helper()
		id, err := e.d.Start(ctx, 1, store.EnvQA, 0, 1)
		if err != nil {
			t.Fatal(err)
		}
		e.d.Wait()
		dep, _ := e.st.Deployment(ctx, 1, id)
		b, _ := os.ReadFile(e.script)
		return string(b), dep
	}
	e.st.SetTelemetryKinds(ctx, 1, store.TelemetryKinds{HTTP: true, DB: true}, 1)
	if s, _ := deployScript(); !strings.Contains(s, "-e 'OTEL_LOGS_EXPORTER=none'") || !strings.Contains(s, "OTEL_EXPORTER_OTLP_ENDPOINT") {
		t.Errorf("without events:\n%s", s)
	}
	e.st.SetTelemetryKinds(ctx, 1, store.TelemetryKinds{}, 1)
	if s, dep := deployScript(); strings.Contains(s, "OTEL_") || !strings.Contains(dep.Log, "keeps no telemetry") {
		t.Errorf("keeping nothing:\n%s\n%s", s, dep.Log)
	}
	// An explicit commit and version, as a release deploys.
	if _, err := e.d.Deploy(ctx, Request{ProjectID: 1, Env: store.EnvQA, Commit: e.head, Version: "v1.3.0; rm -rf /", ActorID: 1}); err == nil {
		t.Error("bad version accepted")
	}
	if _, err := e.d.Deploy(ctx, Request{ProjectID: 1, Env: store.EnvQA, Commit: "main", Version: "v1.3.0", ActorID: 1}); err == nil {
		t.Error("branch name accepted as commit")
	}
}

// An image for a registry is pushed, and the target's scripts run before
// the build and after the app answers.
func TestDeployImageAndScripts(t *testing.T) {
	ctx := context.Background()
	e := setup(t, "")
	calls := filepath.Join(t.TempDir(), "calls")
	ssh := filepath.Join(t.TempDir(), "ssh")
	os.WriteFile(ssh, []byte("#!/bin/sh\ncat >> "+calls+"\necho '#----' >> "+calls+"\n"), 0o755)
	e.d.SSH = ssh
	if err := e.st.SetDeployTarget(ctx, store.DeployTarget{ProjectID: 1, Env: store.EnvProduction, RepositoryID: e.repoID, Host: "h",
		Dir: "/srv/app", Container: "app", Image: "myorg/app", PreScript: "echo before\r\n", PostScript: "echo after"}, 1); err != nil {
		t.Fatal(err)
	}
	deploy := func(ver string) []string {
		t.Helper()
		os.Remove(calls)
		id, err := e.d.Deploy(ctx, Request{ProjectID: 1, Env: store.EnvProduction, Commit: e.head, Version: ver, ActorID: 1})
		if err != nil {
			t.Fatal(err)
		}
		e.d.Wait()
		if dep := e.deployment(t, id); dep.Status != store.DeployDone {
			t.Fatalf("%s: %+v", ver, dep)
		}
		b, _ := os.ReadFile(calls)
		return strings.Split(strings.TrimSuffix(string(b), "#----\n"), "#----\n")
	}
	got := deploy("v1.2.0")
	if len(got) != 2 {
		t.Fatalf("%d ssh calls:\n%s", len(got), got)
	}
	main, post := got[0], got[1]
	pre := strings.Index(main, "Running the pre-deploy script")
	for _, want := range []string{"docker build --build-arg VERSION='v1.2.0' -t myorg/app:v1.2.0 -t myorg/app:latest .",
		"docker push myorg/app:v1.2.0", "docker push myorg/app:latest", "--restart unless-stopped -e APP_VERSION='v1.2.0' myorg/app:v1.2.0",
		"export SHIPWERK_IMAGE='myorg/app:v1.2.0'"} {
		if !strings.Contains(main, want) {
			t.Errorf("script lacks %q:\n%s", want, main)
		}
	}
	if pre < 0 || pre > strings.Index(main, "docker build") || strings.Contains(main, "post-deploy") {
		t.Errorf("pre-deploy script misplaced:\n%s", main)
	}
	if !strings.Contains(post, "Running the post-deploy script") || !strings.Contains(post, "docker rm -f app-previous") ||
		strings.Contains(post, "docker run") || strings.Contains(post, "docker build") {
		t.Errorf("post call:\n%s", post)
	}
	// A candidate build is pushed under its own tag only.
	if main := deploy("v1.3.0-rc.1+abc1234")[0]; strings.Contains(main, "push myorg/app:latest") || !strings.Contains(main, "push myorg/app:v1.3.0-rc.1-abc1234") {
		t.Errorf("a candidate pushed as latest:\n%s", main)
	}

	// The scripts really run, with what they know, and their failure stops the rest.
	run := func(script string) (string, error) {
		out, err := exec.Command("bash", "-c", "set -euo pipefail\nexport SHIPWERK_APP_VERSION=v9\n"+hook("pre-deploy", script)+"echo rest\n").CombinedOutput()
		return string(out), err
	}
	if out, err := run("echo \"it's $SHIPWERK_APP_VERSION\"\ncat <<EOF\nheredoc\nEOF"); err != nil || !strings.Contains(out, "it's v9") || !strings.Contains(out, "heredoc") || !strings.Contains(out, "rest") {
		t.Errorf("%v\n%s", err, out)
	}
	if out, err := run("false\necho unreachable"); err == nil || strings.Contains(out, "unreachable") || strings.Contains(out, "rest") || !strings.Contains(out, "pre-deploy script failed") {
		t.Errorf("a failing script: %v\n%s", err, out)
	}
}

// A new container that doesn't answer is replaced by the one it replaced.
func TestDeployRollback(t *testing.T) {
	ctx := context.Background()
	e := setup(t, "")
	calls := filepath.Join(t.TempDir(), "calls")
	ssh := filepath.Join(t.TempDir(), "ssh")
	os.WriteFile(ssh, []byte("#!/bin/sh\ncat >> "+calls+"\necho '#----' >> "+calls+"\n"), 0o755)
	e.d.SSH, e.d.HealthTimeout = ssh, 50*time.Millisecond
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer down.Close()
	e.target(t, store.EnvProduction, down.URL)
	id, err := e.d.Start(ctx, 1, store.EnvProduction, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	e.d.Wait()
	dep := e.deployment(t, id)
	if dep.Status != store.DeployFailed || !strings.HasSuffix(dep.Error, "; rolled back to the previous version") {
		t.Fatalf("%+v", dep)
	}
	b, _ := os.ReadFile(calls)
	got := strings.Split(strings.TrimSuffix(string(b), "#----\n"), "#----\n")
	if len(got) != 2 || !strings.Contains(got[1], "docker rename app-previous app") || !strings.Contains(got[1], "docker start app") {
		t.Fatalf("calls:\n%s", b)
	}
	main := got[0]
	keep := strings.Index(main, "docker rename app app-previous")
	if !strings.HasPrefix(strings.SplitN(main, "docker rm -f app-previous", 2)[0], "set -euo pipefail") || keep < 0 ||
		keep < strings.Index(main, "docker build") || keep > strings.Index(main, "docker run") || strings.Contains(main, "docker rm -f app >") {
		t.Errorf("script:\n%s", main)
	}

	// The rollback script really swaps the containers back, and does nothing
	// when none was kept.
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n[ \"$1 $2\" != 'container inspect' ] || [ -n \"$KEPT\" ]\n"), 0o755)
	run := func(kept string) (int, string) {
		os.Remove(log)
		cmd := exec.Command("bash", "-c", RollbackScript(store.DeployTarget{Container: "app"}))
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "KEPT="+kept)
		out, _ := cmd.CombinedOutput()
		l, _ := os.ReadFile(log)
		return cmd.ProcessState.ExitCode(), string(out) + string(l)
	}
	if code, out := run("1"); code != 0 || !strings.Contains(out, "rename app-previous app\nstart app") {
		t.Errorf("rollback: %d\n%s", code, out)
	}
	if code, out := run(""); code != nothingToRollBack || strings.Contains(out, "rename") {
		t.Errorf("nothing kept: %d\n%s", code, out)
	}
}

// Only production gets the requests API, and only while the project takes
// requests.
func TestRequestsEnv(t *testing.T) {
	ctx := context.Background()
	e := setup(t, "true")
	e.d.TelemetryURL = "https://shipwerk.example.com/"
	prod := store.DeployTarget{ProjectID: 1, Env: store.EnvProduction, Kind: store.TargetSSH}
	if env, err := e.d.requestsEnv(ctx, prod); err != nil || env != nil {
		t.Errorf("off: %v, %v", env, err)
	}
	if err := e.st.ReplaceRequestToken(ctx, 1, 1); err != nil {
		t.Fatal(err)
	}
	set, _ := e.st.ProjectRequestSettings(ctx, 1)
	env, err := e.d.requestsEnv(ctx, prod)
	if err != nil || strings.Join(env, " ") != "SHIPWERK_API_URL=https://shipwerk.example.com/api/v1 SHIPWERK_API_TOKEN="+string(set.Token) {
		t.Errorf("on: %v, %v", env, err)
	}
	qa := prod
	qa.Env = store.EnvQA
	if env, _ := e.d.requestsEnv(ctx, qa); env != nil {
		t.Errorf("qa: %v", env)
	}
}
