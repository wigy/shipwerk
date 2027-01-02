// Package deploy deploys a project's default branch to one of its servers:
// over SSH it checks the commit out in the server's clone of the
// repository, builds a container image there and runs it, then waits for
// the target's URL to answer. Servers on this machine (local.go) and QA
// Runners (runner.go) are deployed to without SSH. Each deployment is recorded with its output
// (store.Deployment) and runs in the background.
package deploy

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wigy/shipwerk/internal/checkout"
	"github.com/wigy/shipwerk/internal/gitfetch"
	"github.com/wigy/shipwerk/internal/store"
)

// Deployer starts and tracks deployments.
type Deployer struct {
	Store *store.Store
	// Checkouts makes the repositories' checkouts (nil: they must have one).
	Checkouts *checkout.Checkouts
	// SSH is the ssh command (default "ssh"); tests use a fake.
	SSH string
	// Timeout bounds the remote script (default 30 minutes).
	Timeout time.Duration
	// HealthTimeout bounds waiting for the URL to answer (default 2 minutes).
	HealthTimeout time.Duration
	// HealthEvery is the pause between URL checks (default 3 seconds).
	HealthEvery time.Duration
	// RoomAfter is how long a launch waits for room on a QA Runner before it
	// makes some, or gives up (default 1 minute).
	RoomAfter time.Duration
	HTTP      *http.Client
	// Version names a build that isn't given a version: a release's, or a
	// release candidate's. nil leaves it unnamed.
	Version func(ctx context.Context, projectID int64, commit string) (string, error)
	// TelemetryURL is where deployed apps send telemetry to Shipwerk
	// (SHIPWERK_TELEMETRY_URL); LocalTelemetryURL is how apps on this
	// machine reach it. Empty: apps there get no telemetry settings.
	TelemetryURL, LocalTelemetryURL string
	// Credentials returns what a QA Runner needs to fetch a repository, ""
	// for a public one (default: what Git uses here).
	Credentials func(ctx context.Context, repoURL string) (string, error)

	mu      sync.Mutex
	cancels map[int64]context.CancelFunc
	closing bool // Shutdown was called
	wg      sync.WaitGroup
}

var (
	sha     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	version = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
)

// Request is one deployment to make.
type Request struct {
	ProjectID int64
	Env       string
	WorkRunID int64  // the work item run it is for, if any
	JobID     int64  // the job whose head it deploys for testing, if any
	Commit    string // empty: the head of the default branch
	Version   string // empty: named by Deployer.Version
	ForPerson int    // who it is for, on a QA Runner (store.ForTest, …)
	ActorID   int64
}

// Start deploys the head of the target repository's default branch to env
// and returns the deployment's id. workRunID, if set, is the work item run
// it is for.
func (d *Deployer) Start(ctx context.Context, projectID int64, env string, workRunID, actorID int64) (int64, error) {
	return d.Deploy(ctx, Request{ProjectID: projectID, Env: env, WorkRunID: workRunID, ActorID: actorID})
}

// Deploy starts a deployment and returns its id. store.ErrDeployRunning
// while another deployment to the environment runs; store.ErrNotFound if
// it has no target; store.ValidationError when the deployment can't be
// made as configured.
func (d *Deployer) Deploy(ctx context.Context, req Request) (int64, error) {
	projectID, env := req.ProjectID, req.Env
	t, err := d.Store.DeployTarget(ctx, projectID, env)
	if err != nil {
		return 0, err
	}
	if d.Checkouts != nil {
		repo, err := d.Checkouts.Ensure(ctx, projectID, t.RepositoryID)
		if err != nil {
			return 0, store.ValidationError("cloning repository " + t.RepoName + ": " + err.Error())
		}
		t.LocalPath = repo.LocalPath
	}
	if t.LocalPath == "" {
		return 0, store.ValidationError("repository " + t.RepoName + " isn't cloned yet")
	}
	commit := req.Commit
	if commit == "" {
		if commit, err = Head(ctx, t.LocalPath, t.Branch); err != nil {
			return 0, store.ValidationError("finding the commit to deploy: " + err.Error())
		}
	}
	if !sha.MatchString(commit) {
		return 0, store.ValidationError("not a full commit id: " + commit)
	}
	ver := req.Version
	if ver == "" && d.Version != nil {
		if ver, err = d.Version(ctx, projectID, commit); err != nil {
			return 0, err
		}
	}
	if ver != "" && !version.MatchString(ver) {
		return 0, store.ValidationError("not a version: " + ver)
	}
	otel, otelNote, err := d.telemetryEnv(ctx, t, ver, req.ActorID)
	if err != nil {
		return 0, err
	}
	api, err := d.requestsEnv(ctx, t)
	if err != nil {
		return 0, err
	}
	runnerAPI, forPerson := "", store.ForTest
	if t.Runner() {
		runnerAPI, forPerson = t.RunnerAPI, req.ForPerson // the address, so a restart resumes it
	}
	id, err := d.Store.StartDeployment(ctx, store.Deployment{ProjectID: projectID, Env: env, WorkRunID: req.WorkRunID, JobID: req.JobID,
		Repository: t.RepoName, Commit: commit, Version: ver, Host: t.Where(), URL: t.URL, RunnerAPI: runnerAPI, ForPerson: forPerson}, req.ActorID)
	if err != nil {
		return 0, err
	}
	d.background(id, func(ctx context.Context) { d.run(ctx, id, t, commit, ver, otel, otelNote, api) })
	return id, nil
}

// background runs a deployment's work until it ends or Shutdown stops it.
func (d *Deployer) background(id int64, work func(context.Context)) {
	runCtx, cancel := context.WithCancel(context.Background())
	d.mu.Lock()
	if d.cancels == nil {
		d.cancels = map[int64]context.CancelFunc{}
	}
	d.cancels[id] = cancel
	d.mu.Unlock()
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		defer func() {
			d.mu.Lock()
			delete(d.cancels, id)
			d.mu.Unlock()
			cancel()
		}()
		work(runCtx)
	}()
}

// Shutdown stops running deployments and waits for them. They end failed,
// but those on a QA Runner: the runner goes on, and Resume follows them
// again after the restart.
func (d *Deployer) Shutdown() {
	d.mu.Lock()
	d.closing = true
	for _, c := range d.cancels {
		c()
	}
	d.mu.Unlock()
	d.wg.Wait()
}

func (d *Deployer) shuttingDown() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closing
}

// Resume follows again the deployments on QA Runners that a restart
// interrupted (store.ResumableDeployments): one the runner had already
// accepted is polled until it runs, one it hadn't is launched again.
// Deployments whose target changed meanwhile fail.
func (d *Deployer) Resume(ctx context.Context) error {
	deps, err := d.Store.ResumableDeployments(ctx)
	if err != nil {
		return err
	}
	for _, dep := range deps {
		t, err := d.Store.DeployTarget(ctx, dep.ProjectID, dep.Env)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err != nil || !t.Runner() || t.RunnerAPI != dep.RunnerAPI {
			logw := &logWriter{st: d.Store, id: dep.ID}
			logw.Printf("Failed: Shipwerk restarted, and the project no longer uses that QA Runner\n")
			logw.flush()
			if err := d.Store.FinishDeployment(ctx, dep.ID, "interrupted: Shipwerk restarted, and the project no longer uses that QA Runner"); err != nil {
				return err
			}
			continue
		}
		log.Printf("deployment %d: resuming on QA Runner", dep.ID)
		d.background(dep.ID, func(ctx context.Context) { d.resume(ctx, dep, t) })
	}
	return nil
}

func (d *Deployer) resume(ctx context.Context, dep store.Deployment, t store.DeployTarget) {
	logw := &logWriter{st: d.Store, id: dep.ID}
	if dep.RunnerID != "" {
		logw.Printf("Shipwerk restarted; following QA Runner's deployment %s again\n", dep.RunnerID)
	} else {
		logw.Printf("Shipwerk restarted before QA Runner took the deployment; launching it again\n")
	}
	var err error
	t.URL, err = d.launch(ctx, dep.ID, t, dep.Commit, dep.RunnerID, logw)
	d.finish(ctx, dep.ID, t, err, hooks{}, logw)
}

// Wait waits for running deployments (for tests).
func (d *Deployer) Wait() { d.wg.Wait() }

// Head fetches branch in the local checkout and returns its remote head.
func Head(ctx context.Context, dir, branch string) (string, error) {
	if _, err := git(ctx, dir, "fetch", "--quiet", "origin", branch); err != nil {
		return "", err
	}
	out, err := git(ctx, dir, "rev-parse", "origin/"+branch)
	if err != nil {
		return "", err
	}
	if !sha.MatchString(out) {
		return "", fmt.Errorf("unexpected commit %q", out)
	}
	return out, nil
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitfetch.Retry(ctx, args, func() (string, error) { return runGit(ctx, dir, args...) })
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

func (d *Deployer) run(ctx context.Context, id int64, t store.DeployTarget, commit, ver string, otel []string, otelNote string, api []string) {
	logw := &logWriter{st: d.Store, id: id}
	name := commit[:12]
	if ver != "" {
		name = ver + " (" + name + ")"
	}
	logw.Printf("Deploying %s %s to %s\n", t.RepoName, name, t.Label())
	if len(otel) > 0 {
		logw.Printf("The app gets the settings to send telemetry to Shipwerk %s\n", telemetryMark)
	} else if otelNote != "" {
		logw.Printf("%s\n", otelNote)
	}
	if len(api) > 0 {
		logw.Printf("Passing the app the requests API (SHIPWERK_API_* variables)\n")
	}
	var err error
	if t.Runner() {
		t.URL, err = d.launch(ctx, id, t, commit, "", logw)
	} else if t.Local() {
		err = d.local(ctx, t, commit, ver, slices.Concat(otel, api), logw)
	} else {
		err = d.remote(ctx, t, commit, ver, slices.Concat(otel, api), logw)
	}
	var h hooks
	if t.Kind == store.TargetSSH {
		h.after = func(ctx context.Context) error {
			if err := d.onServer(ctx, t, PostScript(t, commit, ver), logw); err != nil {
				return fmt.Errorf("the post-deploy script failed on %s: %v (see the log); the new version runs", t.Host, err)
			}
			return nil
		}
		h.undo = func(ctx context.Context) string {
			var exit *exec.ExitError
			switch err := d.onServer(ctx, t, RollbackScript(t), logw); {
			case errors.As(err, &exit) && exit.ExitCode() == nothingToRollBack:
				return "" // it failed before the running container was replaced
			case err != nil:
				logw.Printf("Rolling back to the previous container failed: %v\n", err)
				return "; rolling back failed too"
			}
			return "; rolled back to the previous version"
		}
	}
	d.finish(ctx, id, t, err, h, logw)
}

// hooks are what finish does on the server: after the app answers, and to
// undo a deployment that failed.
type hooks struct {
	after func(context.Context) error
	undo  func(context.Context) string // a note for the error
}

// onServer runs a short script on an SSH target (at most 10 minutes).
func (d *Deployer) onServer(ctx context.Context, t store.DeployTarget, script string, out *logWriter) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	ssh := d.SSH
	if ssh == "" {
		ssh = "ssh"
	}
	cmd := exec.CommandContext(ctx, ssh, SSHArgs(t)...)
	cmd.Stdin = strings.NewReader(script)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = 10 * time.Second
	switch err := cmd.Run(); {
	case ctx.Err() == context.DeadlineExceeded:
		return errors.New("it took longer than 10 minutes")
	case ctx.Err() != nil:
		return errors.New("stopped")
	default:
		return err
	}
}

// finish waits for the deployed app to answer, runs h.after once it does,
// or h.undo when the deployment failed before that, and records the
// outcome. A deployment on a QA Runner that Shutdown stopped stays
// running, for Resume.
func (d *Deployer) finish(ctx context.Context, id int64, t store.DeployTarget, err error, h hooks, logw *logWriter) {
	bg := context.Background()
	if err == nil && t.URL != "" {
		logw.Printf("Waiting for %s to answer\n", t.URL)
		var exited func() string
		if t.Local() {
			exited = func() string { return localExited(t) }
		}
		err = d.health(ctx, t.URL, exited)
		if err == nil {
			logw.Printf("%s answers\n", t.URL)
		} else if t.Local() {
			logw.Printf("The end of server.log:\n%s\n", tail(filepath.Join(t.Dir, "server.log"), 20))
		}
	}
	note := ""
	switch {
	case err == nil && h.after != nil:
		err = h.after(ctx)
	case err != nil && h.undo != nil:
		// Also when Shipwerk stops: what runs on the server must work.
		undoCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		note = h.undo(undoCtx)
		cancel()
	}
	if err != nil && t.Runner() && d.shuttingDown() {
		logw.Printf("Shipwerk stops; it follows the deployment again when it starts\n")
		logw.flush()
		return
	}
	msg := ""
	if err != nil {
		msg = err.Error() + note
		logw.Printf("Failed: %s\n", msg)
	} else {
		logw.Printf("Deployed.\n")
	}
	logw.flush()
	if ferr := d.Store.FinishDeployment(bg, id, msg); ferr != nil {
		log.Printf("deployment %d: %v", id, ferr)
	}
}

func (d *Deployer) remote(ctx context.Context, t store.DeployTarget, commit, ver string, otel []string, out *logWriter) error {
	timeout := d.Timeout
	if timeout == 0 {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ssh := d.SSH
	if ssh == "" {
		ssh = "ssh"
	}
	cmd := exec.CommandContext(ctx, ssh, SSHArgs(t)...)
	cmd.Stdin = strings.NewReader(Script(t, commit, ver, otel...))
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return fmt.Errorf("the deployment took longer than %s", timeout)
	case ctx.Err() != nil:
		return errors.New("stopped")
	case err != nil:
		return fmt.Errorf("the deployment script failed on %s: %v (see the log)", t.Host, err)
	}
	return nil
}

// health waits for url to answer below 500. exited, if set, tells that the
// server ended (with why), which ends the wait.
func (d *Deployer) health(ctx context.Context, url string, exited func() string) error {
	timeout, every := d.HealthTimeout, d.HealthEvery
	if timeout == 0 {
		timeout = 2 * time.Minute
	}
	if every == 0 {
		every = 3 * time.Second
	}
	client := d.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	deadline := time.Now().Add(timeout)
	last := "no answer"
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		res, err := client.Do(req)
		if err == nil {
			res.Body.Close()
			if res.StatusCode < 500 {
				return nil
			}
			last = res.Status
		} else {
			last = err.Error()
		}
		if exited != nil {
			if why := exited(); why != "" {
				return errors.New(why)
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s didn't answer within %s: %s", url, timeout, last)
		}
		select {
		case <-ctx.Done():
			return errors.New("stopped")
		case <-time.After(every):
		}
	}
}

// SSHArgs are the ssh arguments for a target: no prompts, the script on
// standard input.
func SSHArgs(t store.DeployTarget) []string {
	return []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=15", "-p", strconv.Itoa(t.Port), "--", t.Host, "bash -s"}
}

// Script is the shell script run on the server: clone the repository if
// the directory has no clone, check out commit, run the pre-deploy script,
// build the image, push it when the target names a registry repository
// (Image), and replace the running container with it. A version, if given,
// is passed to the build (--build-arg VERSION) and to the app
// (APP_VERSION), and tags the image; :latest is pushed only for a release
// (a version without a pre-release part). extra (KEY=VALUE) is passed to
// the app before the target's own run arguments, which can override it.
func Script(t store.DeployTarget, commit, ver string, extra ...string) string {
	image := ImageRef(t, commit, ver)
	repo := image[:strings.LastIndex(image, ":")]
	build, env := "", ""
	if ver != "" {
		build = "--build-arg VERSION=" + quote(ver) + " "
		env = "-e APP_VERSION=" + quote(ver) + " "
	}
	for _, e := range extra {
		env += "-e " + quote(e) + " "
	}
	var b strings.Builder
	b.WriteString(scriptHead(t, commit, ver, image))
	// Left by a rollback that failed: only this deployment's own previous
	// container may be rolled back to.
	fmt.Fprintf(&b, "docker rm -f %s >/dev/null 2>&1 || true\n", Previous(t))
	fmt.Fprintf(&b, "if [ ! -d \"$dir/.git\" ]; then echo \"Cloning into $dir\"; git clone --quiet %s \"$dir\"; fi\n", quote(t.RepoURL))
	fmt.Fprintf(&b, "cd \"$dir\"\n")
	fmt.Fprintf(&b, "git fetch --quiet origin\n")
	fmt.Fprintf(&b, "git checkout --quiet --force --detach %s\n", commit)
	if t.PreScript != "" {
		b.WriteString(hook("pre-deploy", t.PreScript))
	}
	fmt.Fprintf(&b, "echo \"Building %s\"\n", image)
	fmt.Fprintf(&b, "docker build %s-t %s -t %s:latest .\n", build, image, repo)
	if t.Image != "" {
		fmt.Fprintf(&b, "echo \"Pushing %s\"\n", image)
		fmt.Fprintf(&b, "docker push %s\n", image)
		if Release(ver) {
			fmt.Fprintf(&b, "docker push %s:latest\n", repo)
		}
	}
	// The running container is kept, stopped, until the new one answers.
	fmt.Fprintf(&b, "if docker container inspect %s >/dev/null 2>&1; then docker stop %s >/dev/null; docker rename %s %s; echo \"Kept the running container as %s\"; fi\n",
		t.Container, t.Container, t.Container, Previous(t), Previous(t))
	runArgs := ""
	if t.RunArgs != "" {
		runArgs = t.RunArgs + " "
	}
	fmt.Fprintf(&b, "docker run -d --name %s --restart unless-stopped %s%s%s\n", t.Container, env, runArgs, image)
	fmt.Fprintf(&b, "echo \"Started %s\"\n", t.Container)
	return b.String()
}

// Previous names the container a deployment keeps, stopped, while the new
// one starts: what a failed deployment rolls back to.
func Previous(t store.DeployTarget) string { return t.Container + "-previous" }

// PostScript is the shell script that runs on the server once the app
// answers: it removes the previous container (a later failure must not go
// back to it) and runs the target's post-deploy script, if any, in its
// clone.
func PostScript(t store.DeployTarget, commit, ver string) string {
	s := scriptHead(t, commit, ver, ImageRef(t, commit, ver)) + fmt.Sprintf("docker rm -f %s >/dev/null 2>&1 || true\n", Previous(t))
	if t.PostScript != "" {
		s += "cd \"$dir\"\n" + hook("post-deploy", t.PostScript)
	}
	return s
}

// nothingToRollBack is RollbackScript's exit status when the deployment
// failed before it replaced the running container.
const nothingToRollBack = 10

// RollbackScript is the shell script that starts the previous container
// again in place of a new one that failed. It changes nothing when the
// deployment failed before it replaced the container.
func RollbackScript(t store.DeployTarget) string {
	c, prev := t.Container, Previous(t)
	return fmt.Sprintf(`set -euo pipefail
if docker container inspect %[2]s >/dev/null 2>&1; then
  docker rm -f %[1]s >/dev/null 2>&1 || true
  docker rename %[2]s %[1]s
  docker start %[1]s >/dev/null
  echo "Rolled back: the previous container runs again"
else
  exit %[3]d
fi
`, c, prev, nothingToRollBack)
}

// ImageRef is the image a deployment builds and runs: the registry
// repository (or the container's name) tagged with the version, or the
// commit without one.
func ImageRef(t store.DeployTarget, commit, ver string) string {
	repo := t.Image
	if repo == "" {
		repo = t.Container
	}
	if ver != "" {
		return repo + ":" + ImageTag(ver)
	}
	return repo + ":" + commit[:12]
}

// Release reports whether ver names a release, not a candidate build.
func Release(ver string) bool { return ver != "" && !strings.ContainsAny(ver, "-+") }

// scriptHead starts a server script: strict mode, the clone's directory,
// and what the deployment and project scripts know about it.
func scriptHead(t store.DeployTarget, commit, ver, image string) string {
	dir := quote(t.Dir)
	if rest, ok := strings.CutPrefix(t.Dir, "~/"); ok {
		dir = `"$HOME"/` + quote(rest)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "set -euo pipefail\n")
	fmt.Fprintf(&b, "dir=%s\n", dir)
	for _, kv := range [][2]string{{"APP_VERSION", ver}, {"VERSION", ver}, {"COMMIT", commit}, {"IMAGE", image},
		{"CONTAINER", t.Container}, {"APP_URL", t.URL}, {"DEPLOY_ENV", t.Env}} {
		fmt.Fprintf(&b, "export SHIPWERK_%s=%s\n", kv[0], quote(kv[1]))
	}
	return b.String()
}

// hook runs a project's script with bash, passed encoded so no quoting or
// here-document can end it early.
func hook(name, script string) string {
	return fmt.Sprintf("echo \"Running the %s script\"\nif ! printf %%s %s | base64 -d | bash -euo pipefail; then echo \"The %s script failed\" >&2; exit 1; fi\n",
		name, base64.StdEncoding.EncodeToString([]byte(script+"\n")), name)
}

// ImageTag turns a version into a Docker image tag ('+' isn't allowed).
func ImageTag(ver string) string { return strings.ReplaceAll(ver, "+", "-") }

// quote single-quotes s for the shell.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// logEvery is how often a deployment's log is saved while output comes.
const logEvery = time.Second

// logWriter appends output to the deployment's log in whole lines, at most
// every logEvery: a build writes many small pieces, and each save rewrites
// the log.
type logWriter struct {
	st    *store.Store
	id    int64
	mu    sync.Mutex
	buf   []byte
	saved time.Time   // the latest save
	timer *time.Timer // a save to come
}

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	if wait := logEvery - time.Since(w.saved); wait <= 0 {
		w.save()
	} else if w.timer == nil {
		w.timer = time.AfterFunc(wait, func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.save()
		})
	}
	return len(p), nil
}

// save stores the complete lines there are. The caller holds the lock.
func (w *logWriter) save() {
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	if i := bytes.LastIndexByte(w.buf, '\n'); i >= 0 {
		w.st.AppendDeployLog(context.Background(), w.id, string(w.buf[:i+1]))
		w.buf, w.saved = w.buf[i+1:], time.Now()
	}
}

func (w *logWriter) Printf(format string, args ...any) { fmt.Fprintf(w, format, args...) }

func (w *logWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.save()
	if len(w.buf) > 0 {
		w.st.AppendDeployLog(context.Background(), w.id, string(w.buf)+"\n")
		w.buf = nil
	}
}
