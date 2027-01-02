package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

const runnerToken = "shipwerk-token-0123"

// fakeRunner is a QA Runner: a launch goes one step further each time it is
// polled, and deployed apps answer on the same server.
type fakeRunner struct {
	*httptest.Server
	mu       sync.Mutex
	steps    []string // statuses of a launch
	reason   string   // of a failed one
	busy     int      // launches to refuse for lack of room
	launches []map[string]string
	status   map[string]string
	left     map[string][]string
	stopped  []string
	log      string // of every deployment; "" has no such endpoint, as older versions
}

func newFakeRunner(t *testing.T) *fakeRunner {
	f := &fakeRunner{steps: []string{"building", "initializing_data", "running"}, status: map[string]string{}, left: map[string][]string{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeRunner) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(r.URL.Path, "/app/") {
		return
	}
	refuse := func(code int, msg string) {
		w.WriteHeader(code)
		fmt.Fprintf(w, `{"error":{"code":"x","message":%q}}`, msg)
	}
	if r.Header.Get("Authorization") != "Bearer "+runnerToken {
		refuse(401, "missing or invalid bearer token")
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/v1/deployments/")
	if id, ok := strings.CutSuffix(id, "/log"); ok {
		if f.log == "" || f.status[id] == "" {
			refuse(404, "not found")
			return
		}
		from, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		end := min(from+10, len(f.log)) // a little at a time
		json.NewEncoder(w).Encode(map[string]any{"log": f.log[from:end], "next": end})
		return
	}
	switch r.Method {
	case http.MethodPost:
		if f.busy > 0 {
			f.busy--
			refuse(503, "full")
			return
		}
		in := map[string]string{}
		json.NewDecoder(r.Body).Decode(&in)
		f.launches = append(f.launches, in)
		id = fmt.Sprintf("d%d", len(f.launches))
		f.status[id], f.left[id] = "queued", f.steps
	case http.MethodGet:
		if f.status[id] == "" {
			refuse(404, "deployment not found")
			return
		}
		if l := f.left[id]; len(l) > 0 {
			f.status[id], f.left[id] = l[0], l[1:]
		}
	case http.MethodDelete:
		if f.status[id] == "" {
			refuse(404, "deployment not found")
			return
		}
		f.stopped = append(f.stopped, id)
		f.status[id] = "stopped"
	}
	out := map[string]string{"id": id, "status": f.status[id]}
	if out["status"] == "running" {
		out["url"] = f.URL + "/app/" + id
	}
	if out["status"] == "failed" {
		out["failure_reason"] = f.reason
	}
	json.NewEncoder(w).Encode(out)
}

func (f *fakeRunner) set(id, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[id] = status
}

func (f *fakeRunner) stops() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.stopped, " ")
}

func (e *env) runnerTarget(t *testing.T, api string) {
	t.Helper()
	tg := store.DeployTarget{ProjectID: 1, Env: store.EnvQA, Kind: store.TargetRunner, RepositoryID: e.repoID, RunnerAPI: api, RunnerToken: runnerToken}
	if err := e.st.SetDeployTarget(context.Background(), tg, 1); err != nil {
		t.Fatal(err)
	}
}

func (e *env) deployment(t *testing.T, id int64) store.Deployment {
	t.Helper()
	d, err := e.st.Deployment(context.Background(), 1, id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (e *env) deploy(t *testing.T) store.Deployment {
	t.Helper()
	id, err := e.d.Start(context.Background(), 1, store.EnvQA, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	e.d.Wait()
	return e.deployment(t, id)
}

func TestRunnerDeploy(t *testing.T) {
	ctx := context.Background()
	f := newFakeRunner(t)
	e := setup(t, "exit 1")
	e.d.HealthEvery = time.Millisecond
	e.d.Credentials = func(_ context.Context, url string) (string, error) { return "secret for " + url, nil }
	e.runnerTarget(t, f.URL)

	f.busy = 2
	first := e.deploy(t)
	if !first.Up() || first.URL != f.URL+"/app/d1" || first.RunnerID != "d1" {
		t.Fatalf("%+v", first)
	}
	if l := f.launches[0]; l["repo"] != "https://github.com/org/app.git" || l["hash"] != e.head || l["credentials"] != "secret for https://github.com/org/app.git" {
		t.Errorf("launched %v", l)
	}
	for _, want := range []string{"waiting for room", "building", "initializing data", "/app/d1 answers"} {
		if !strings.Contains(first.Log, want) {
			t.Errorf("log lacks %q:\n%s", want, first.Log)
		}
	}
	if strings.Contains(first.Log, "secret") || strings.Contains(first.Log, runnerToken) {
		t.Errorf("secrets in the log:\n%s", first.Log)
	}

	// A new one replaces it.
	second := e.deploy(t)
	if first = e.deployment(t, first.ID); !second.Up() || first.Up() || !strings.Contains(first.Ended, "replaced it") || f.stops() != "d1" {
		t.Fatalf("second %+v, first ended %q, stopped %q", second, first.Ended, f.stops())
	}

	// Made by hand, it stays until it expires.
	e.d.TendOnce(ctx)
	if d := e.deployment(t, second.ID); !d.Up() {
		t.Fatalf("ended: %q", d.Ended)
	}
	f.set("d2", "expired")
	e.d.TendOnce(ctx)
	if d := e.deployment(t, second.ID); d.Up() || d.Ended != "it expired" {
		t.Errorf("after expiry: %q", d.Ended)
	}

	// Why a launch fails is told.
	f.steps, f.reason = []string{"failed"}, "manifest: invalid shipwerk.yml:\n  - service.port: required"
	d := e.deploy(t)
	if d.Status != store.DeployFailed || d.Error != "manifest: invalid shipwerk.yml (see the log)" || !strings.Contains(d.Log, "service.port: required") {
		t.Errorf("failed launch: %q\n%s", d.Error, d.Log)
	}
}

func TestRunnerStopsWhatNobodyTests(t *testing.T) {
	ctx := context.Background()
	f := newFakeRunner(t)
	e := setup(t, "exit 1")
	e.runnerTarget(t, f.URL)
	f.status["old"] = "running"
	id, err := e.st.StartDeployment(ctx, store.Deployment{ProjectID: 1, Env: store.EnvQA, Repository: "app", Commit: e.head}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetDeploymentRunner(ctx, id, f.URL, "old"); err != nil {
		t.Fatal(err)
	}
	// It failed, so nobody tests it.
	if err := e.st.FinishDeployment(ctx, id, "the app didn't answer"); err != nil {
		t.Fatal(err)
	}
	// QA Runner can't be reached: tried again later.
	f.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(502) })
	e.d.TendOnce(ctx)
	if d := e.deployment(t, id); d.Ended != "" {
		t.Fatalf("ended while unreachable: %q", d.Ended)
	}
	f.Config.Handler = http.HandlerFunc(f.serve)
	e.d.TendOnce(ctx)
	if d := e.deployment(t, id); d.Ended == "" || f.stops() != "old" {
		t.Errorf("ended %q, stopped %q", d.Ended, f.stops())
	}
}

// What QA Runner logs comes into the deployment's log, once.
func TestRunnerLog(t *testing.T) {
	f := newFakeRunner(t)
	e := setup(t, "exit 1")
	e.d.HealthEvery = time.Millisecond
	e.d.Credentials = func(context.Context, string) (string, error) { return "", nil }
	e.runnerTarget(t, f.URL)
	f.log = "Fetching app\n#1 [1/2] FROM node\n#2 npm ci\nBuilt in 2m0s\n"
	for _, last := range []string{"running", "failed"} {
		f.steps, f.reason = []string{"building", "starting", last}, "it broke"
		d := e.deploy(t)
		if strings.Count(d.Log, f.log) != 1 || strings.Index(d.Log, "building\n") > strings.Index(d.Log, f.log) ||
			strings.Index(d.Log, f.log) > strings.Index(d.Log, "\n"+last+"\n") {
			t.Errorf("%s:\n%s", last, d.Log)
		}
		if n, err := e.st.RunnerLogOffset(context.Background(), d.ID); err != nil || n != int64(len(f.log)) {
			t.Errorf("offset %d %v", n, err)
		}
	}
}

// A build's many small writes are saved together, and none are lost.
func TestLogWriter(t *testing.T) {
	e := setup(t, "exit 1")
	ctx := context.Background()
	id, err := e.st.StartDeployment(ctx, store.Deployment{ProjectID: 1, Env: store.EnvQA, Repository: "app", Commit: e.head}, 1)
	if err != nil {
		t.Fatal(err)
	}
	w := &logWriter{st: e.st, id: id}
	want := ""
	before := e.st.Changes()
	for i := range 200 {
		s := fmt.Sprintf("line %d\n", i)
		want += s
		w.Write([]byte(s[:3]))
		w.Write([]byte(s[3:]))
	}
	if n := e.st.Changes() - before; n > 20 {
		t.Errorf("%d saves", n)
	}
	for i := 0; e.deployment(t, id).Log != want; i++ { // the timer saves the rest
		if i > 300 {
			t.Fatalf("got %q", e.deployment(t, id).Log)
		}
		time.Sleep(10 * time.Millisecond)
	}
	w.Printf("no newline")
	w.flush()
	if l := e.deployment(t, id).Log; l != want+"no newline\n" {
		t.Errorf("after flush: %q", l)
	}
}

// A restart leaves deployments on a QA Runner running, and the next
// process follows them again.
func TestRunnerResume(t *testing.T) {
	ctx := context.Background()
	f := newFakeRunner(t)
	e := setup(t, "exit 1")
	e.d.HealthEvery = time.Millisecond
	e.d.Credentials = func(context.Context, string) (string, error) { return "", nil }
	e.runnerTarget(t, f.URL)
	f.steps = make([]string, 100000)
	for i := range f.steps {
		f.steps[i] = "building"
	}
	id, err := e.d.Start(ctx, 1, store.EnvQA, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	for e.deployment(t, id).RunnerID == "" {
		time.Sleep(time.Millisecond)
	}
	e.d.Shutdown()
	if d := e.deployment(t, id); d.Status != store.DeployRunning || !strings.Contains(d.Log, "follows the deployment again") {
		t.Fatalf("after shutdown: %s %q\n%s", d.Status, d.Error, d.Log)
	}

	// The next process follows it until it runs.
	if err := e.st.FailStaleDeployments(ctx); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.left["d1"], f.steps = []string{"running"}, []string{"running"}
	f.mu.Unlock()
	next := func() *Deployer {
		return &Deployer{Store: e.st, HealthEvery: time.Millisecond, HealthTimeout: time.Second,
			Credentials: func(context.Context, string) (string, error) { return "", nil }}
	}
	d2 := next()
	if err := d2.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	d2.Wait()
	if d := e.deployment(t, id); !d.Up() || d.URL != f.URL+"/app/d1" || len(f.launches) != 1 || !strings.Contains(d.Log, "following QA Runner's deployment d1 again") {
		t.Fatalf("resumed: %s %q %s launches %d\n%s", d.Status, d.Error, d.URL, len(f.launches), d.Log)
	}

	// Stopped before QA Runner took it: launched again.
	early, err := e.st.StartDeployment(ctx, store.Deployment{ProjectID: 1, Env: store.EnvQA, Repository: "app", Commit: e.head, RunnerAPI: f.URL}, 1)
	if err != nil {
		t.Fatal(err)
	}
	d3 := next()
	if err := d3.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	d3.Wait()
	if d := e.deployment(t, early); !d.Up() || d.RunnerID != "d2" || f.launches[1]["hash"] != e.head {
		t.Fatalf("launched again: %s %q %s\n%s", d.Status, d.Error, d.RunnerID, d.Log)
	}

	// The project moved to another QA Runner meanwhile: it fails.
	gone, err := e.st.StartDeployment(ctx, store.Deployment{ProjectID: 1, Env: store.EnvQA, Repository: "app", Commit: e.head, RunnerAPI: "http://127.0.0.1:1"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := next().Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if d := e.deployment(t, gone); d.Status != store.DeployFailed || !strings.Contains(d.Error, "no longer uses that QA Runner") {
		t.Fatalf("moved: %s %q", d.Status, d.Error)
	}
}

func TestCheckRunner(t *testing.T) {
	ctx := context.Background()
	f := newFakeRunner(t)
	e := setup(t, "exit 1")
	other := httptest.NewServer(http.NotFoundHandler())
	defer other.Close()
	for _, c := range []struct {
		api, token, want string
	}{{f.URL + "/", runnerToken, ""}, {f.URL, "wrong", "doesn't accept it"}, {other.URL, runnerToken, "no QA Runner answers"}, {"http://127.0.0.1:1", runnerToken, "reaching QA Runner"}} {
		err := e.d.CheckRunner(ctx, store.DeployTarget{RunnerAPI: c.api, RunnerToken: store.RunnerToken(c.token)})
		var v store.ValidationError
		if c.want == "" && err != nil || c.want != "" && (!errors.As(err, &v) || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), c.token)) {
			t.Errorf("%s %s: %v", c.api, c.token, err)
		}
	}
}

func TestRunnerRepoAndCredentials(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:org/app.git": "https://github.com/org/app.git", "https://me:pw@github.com/org/app": "https://github.com/org/app.git",
		"https://me:pw@git.example.com/a.git": "https://git.example.com/a.git", "git@git.example.com:a.git": "", "/srv/a.git": "", "http://git.example.com/a": "",
	} {
		if got, err := runnerRepo(in); got != want || (err == nil) != (want != "") {
			t.Errorf("%s: %q %v", in, got, err)
		}
	}
	// A repository that can't be read without signing in: Git's own helper.
	closed := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", "Basic")
		w.WriteHeader(401)
	}))
	defer closed.Close()
	dir := t.TempDir()
	t.Setenv("GIT_SSL_NO_VERIFY", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "gitconfig"))
	if _, err := repoCredentials(context.Background(), closed.URL+"/a.git"); err == nil || !strings.Contains(err.Error(), "no credentials here") {
		t.Errorf("without a helper: %v", err)
	}
	os.WriteFile(filepath.Join(dir, "gitconfig"), []byte("[credential]\n\thelper = \"!printf 'username=x\\\\npassword=from-helper\\\\n' #\"\n"), 0o600)
	if pw, err := repoCredentials(context.Background(), closed.URL+"/a.git"); err != nil || pw != "from-helper" {
		t.Errorf("with a helper: %q %v", pw, err)
	}
}

// personDeploy deploys the head for a person, as the orchestrator does.
func (e *env) personDeploy(t *testing.T, who int) store.Deployment {
	t.Helper()
	id, err := e.d.Deploy(context.Background(), Request{ProjectID: 1, Env: store.EnvQA, ForPerson: who, ActorID: 1})
	if err != nil {
		t.Fatal(err)
	}
	e.d.Wait()
	return e.deployment(t, id)
}

// A deployment to test and one for a person run side by side, each replaced
// only by its own kind.
func TestRunnerPersonPlace(t *testing.T) {
	e := setup(t, "exit 1")
	f := newFakeRunner(t)
	e.runnerTarget(t, f.URL)
	e.deploy(t)                            // d1
	e.personDeploy(t, store.ForPersonKept) // d2
	if f.stops() != "" {
		t.Fatalf("stopped %q", f.stops())
	}
	e.deploy(t) // d3
	if f.stops() != "d1" {
		t.Fatalf("stopped %q, want d1", f.stops())
	}
	e.personDeploy(t, store.ForPersonAsks) // d4
	if f.stops() != "d1 d2" {
		t.Fatalf("stopped %q, want d1 d2", f.stops())
	}
}

// On a full server a deployment to test takes the place of one kept for a
// person, unless the person asked for it; one to keep gives up.
func TestRunnerNoRoom(t *testing.T) {
	e := setup(t, "exit 1")
	f := newFakeRunner(t)
	e.runnerTarget(t, f.URL)
	e.d.RoomAfter = time.Millisecond
	full := []string{"queued", "queued", "queued", "queued", "queued", "running"}
	kept := e.personDeploy(t, store.ForPersonKept) // d1
	f.steps = full
	if d := e.deploy(t); d.Status != store.DeployDone || f.stops() != "d1" { // d2
		t.Fatalf("%s %q, stopped %q", d.Status, d.Error, f.stops())
	}
	if d := e.deployment(t, kept.ID); d.Up() || !strings.Contains(d.Ended, "needed its place") {
		t.Errorf("kept: %q", d.Ended)
	}
	if d := e.personDeploy(t, store.ForPersonKept); d.Status != store.DeployFailed || d.Error != store.NoRoom || f.stops() != "d1 d3" { // d3
		t.Fatalf("%s %q, stopped %q", d.Status, d.Error, f.stops())
	}
	f.steps = []string{"running"}
	e.personDeploy(t, store.ForPersonAsks) // d4
	f.steps = full
	e.deploy(t) // d5: replaces d2, and leaves d4; d3 failed, so it is stopped once more
	if f.stops() != "d1 d3 d3 d2" {
		t.Fatalf("stopped %q", f.stops())
	}
}
