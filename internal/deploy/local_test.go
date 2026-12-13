package deploy

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

// TestMain lets the test binary serve as the deployed server:
// DEPLOY_TEST_SERVER=1 answers APP_VERSION on PORT.
func TestMain(m *testing.M) {
	if os.Getenv("DEPLOY_TEST_SERVER") == "1" {
		http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, os.Getenv("APP_VERSION"))
		}))
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func freePort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}

func TestLocalDeploy(t *testing.T) {
	ctx := context.Background()
	e := setup(t, "")
	dir := filepath.Join(t.TempDir(), "qa")
	port := freePort(t)
	self, _ := os.Executable()
	tg := store.DeployTarget{ProjectID: 1, Env: store.EnvQA, Kind: store.TargetLocal, RepositoryID: e.repoID, Dir: dir,
		BuildCmd: "echo built > ../built.txt; env | grep ^OTEL_ | sort > ../otel.txt", StartCmd: "DEPLOY_TEST_SERVER=1 " + self, URL: "http://127.0.0.1:" + port}
	if err := e.st.SetDeployTarget(ctx, tg, 1); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopLocal(dir, &logWriter{st: e.st}) })
	e.d.HealthTimeout = 10 * time.Second
	e.d.TelemetryURL, e.d.LocalTelemetryURL = "https://shipwerk.example.com", "http://127.0.0.1:8080"
	deployOnce := func(ver string) store.Deployment {
		t.Helper()
		id, err := e.d.Deploy(ctx, Request{ProjectID: 1, Env: store.EnvQA, Version: ver, ActorID: 1})
		if err != nil {
			t.Fatal(err)
		}
		e.d.Wait()
		dep, _ := e.st.Deployment(ctx, 1, id)
		if dep.Status != store.DeployDone || dep.Host != "this machine" {
			t.Fatalf("%+v", dep)
		}
		return dep
	}
	get := func() string {
		res, err := http.Get(tg.URL)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}
	deployOnce("v0.1.0")
	if got := get(); got != "v0.1.0" {
		t.Fatalf("server says %q", got)
	}
	if head := strings.TrimSpace(gitOut(t, filepath.Join(dir, "src"), "rev-parse", "HEAD")); head != e.head {
		t.Errorf("checked out %s", head)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "built.txt")); string(b) != "built\n" {
		t.Error("build command didn't run")
	}
	// An app on this machine sends telemetry to Shipwerk's local address.
	if b, _ := os.ReadFile(filepath.Join(dir, "otel.txt")); !strings.Contains(string(b), "OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:8080/otlp\n") ||
		!strings.Contains(string(b), "service.version=v0.1.0,deployment.environment.name=qa") {
		t.Errorf("telemetry settings:\n%s", b)
	}
	pid1, _ := os.ReadFile(filepath.Join(dir, "server.pid"))

	// A new deployment replaces the running server.
	dep := deployOnce("v0.2.0")
	if got := get(); got != "v0.2.0" {
		t.Fatalf("after redeploy the server says %q", got)
	}
	pid2, _ := os.ReadFile(filepath.Join(dir, "server.pid"))
	old, _ := strconv.Atoi(strings.TrimSpace(string(pid1)))
	if string(pid1) == string(pid2) || alive(old) {
		t.Errorf("old server %d still runs", old)
	}
	if !strings.Contains(dep.Log, "Stopping the running server") {
		t.Errorf("log:\n%s", dep.Log)
	}
}

func TestLocalServerExits(t *testing.T) {
	ctx := context.Background()
	e := setup(t, "")
	dir := filepath.Join(t.TempDir(), "qa")
	if err := e.st.SetDeployTarget(ctx, store.DeployTarget{ProjectID: 1, Env: store.EnvQA, Kind: store.TargetLocal,
		RepositoryID: e.repoID, Dir: dir, StartCmd: "echo cannot open database; exit 1",
		URL: "http://127.0.0.1:" + freePort(t)}, 1); err != nil {
		t.Fatal(err)
	}
	id, err := e.d.Start(ctx, 1, store.EnvQA, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	e.d.Wait()
	dep, _ := e.st.Deployment(ctx, 1, id)
	if dep.Status != store.DeployFailed || !strings.Contains(dep.Error, "the server exited") || !strings.Contains(dep.Log, "cannot open database") {
		t.Fatalf("%+v", dep)
	}
}

func TestLocalValidation(t *testing.T) {
	ok := store.DeployTarget{Env: store.EnvQA, Kind: store.TargetLocal, RepositoryID: 1, Dir: "~/qa", StartCmd: "./app", URL: "http://127.0.0.1:8081"}
	if err := ok.Validate(); err != nil || !filepath.IsAbs(ok.Dir) {
		t.Fatalf("%v %s", err, ok.Dir)
	}
	for name, change := range map[string]func(*store.DeployTarget){
		"relative dir": func(t *store.DeployTarget) { t.Dir = "qa" },
		"no start":     func(t *store.DeployTarget) { t.StartCmd = "" },
		"no url":       func(t *store.DeployTarget) { t.URL = "" },
		"two lines":    func(t *store.DeployTarget) { t.BuildCmd = "make\nrm -rf /" },
		"unknown kind": func(t *store.DeployTarget) { t.Kind = "k8s" },
	} {
		tg := ok
		change(&tg)
		if err := tg.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return run(t, dir, append([]string{"git"}, args...)...)
}
