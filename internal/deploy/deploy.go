// Package deploy deploys a project's default branch to one of its servers:
// over SSH it checks the commit out in the server's clone of the
// repository, builds a container image there and runs it, then waits for
// the target's URL to answer. Each deployment is recorded with its output
// (store.Deployment) and runs in the background.
package deploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

// Deployer starts and tracks deployments.
type Deployer struct {
	Store *store.Store
	// SSH is the ssh command (default "ssh"); tests use a fake.
	SSH string
	// Timeout bounds the remote script (default 30 minutes).
	Timeout time.Duration
	// HealthTimeout bounds waiting for the URL to answer (default 2 minutes).
	HealthTimeout time.Duration
	// HealthEvery is the pause between URL checks (default 3 seconds).
	HealthEvery time.Duration
	HTTP        *http.Client

	mu      sync.Mutex
	cancels map[int64]context.CancelFunc
	wg      sync.WaitGroup
}

var sha = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Start deploys the head of the target repository's default branch to env
// and returns the deployment's id. workRunID, if set, is the work item run
// it is for. store.ErrDeployRunning while another deployment to env runs;
// store.ErrNotFound if env has no target; store.ValidationError when the
// deployment can't be made as configured.
func (d *Deployer) Start(ctx context.Context, projectID int64, env string, workRunID, actorID int64) (int64, error) {
	t, err := d.Store.DeployTarget(ctx, projectID, env)
	if err != nil {
		return 0, err
	}
	if t.LocalPath == "" {
		return 0, store.ValidationError("repository " + t.RepoName + " has no agent checkout to find the commit to deploy; set it in the project settings")
	}
	commit, err := Head(ctx, t.LocalPath, t.Branch)
	if err != nil {
		return 0, store.ValidationError("finding the commit to deploy: " + err.Error())
	}
	id, err := d.Store.StartDeployment(ctx, store.Deployment{ProjectID: projectID, Env: env, WorkRunID: workRunID,
		Repository: t.RepoName, Commit: commit, Host: t.Host, URL: t.URL}, actorID)
	if err != nil {
		return 0, err
	}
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
		d.run(runCtx, id, t, commit)
	}()
	return id, nil
}

// Shutdown stops running deployments and waits for them; they end failed.
func (d *Deployer) Shutdown() {
	d.mu.Lock()
	for _, c := range d.cancels {
		c()
	}
	d.mu.Unlock()
	d.wg.Wait()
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
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

func (d *Deployer) run(ctx context.Context, id int64, t store.DeployTarget, commit string) {
	bg := context.Background()
	logw := &logWriter{st: d.Store, id: id}
	logw.Printf("Deploying %s %s to %s\n", t.RepoName, commit[:12], t.Label())
	err := d.remote(ctx, t, commit, logw)
	if err == nil && t.URL != "" {
		logw.Printf("Waiting for %s to answer\n", t.URL)
		err = d.health(ctx, t.URL)
		if err == nil {
			logw.Printf("%s answers\n", t.URL)
		}
	}
	msg := ""
	if err != nil {
		msg = err.Error()
		logw.Printf("Failed: %s\n", msg)
	} else {
		logw.Printf("Deployed.\n")
	}
	logw.flush()
	if ferr := d.Store.FinishDeployment(bg, id, msg); ferr != nil {
		log.Printf("deployment %d: %v", id, ferr)
	}
}

func (d *Deployer) remote(ctx context.Context, t store.DeployTarget, commit string, out *logWriter) error {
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
	cmd.Stdin = strings.NewReader(Script(t, commit))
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

func (d *Deployer) health(ctx context.Context, url string) error {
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
// the directory has no clone, check out commit, build the image and
// replace the running container with it.
func Script(t store.DeployTarget, commit string) string {
	dir := quote(t.Dir)
	if rest, ok := strings.CutPrefix(t.Dir, "~/"); ok {
		dir = `"$HOME"/` + quote(rest)
	}
	image := t.Container + ":" + commit[:12]
	var b strings.Builder
	fmt.Fprintf(&b, "set -euo pipefail\n")
	fmt.Fprintf(&b, "dir=%s\n", dir)
	fmt.Fprintf(&b, "if [ ! -d \"$dir/.git\" ]; then echo \"Cloning into $dir\"; git clone --quiet %s \"$dir\"; fi\n", quote(t.RepoURL))
	fmt.Fprintf(&b, "cd \"$dir\"\n")
	fmt.Fprintf(&b, "git fetch --quiet origin\n")
	fmt.Fprintf(&b, "git checkout --quiet --force --detach %s\n", commit)
	fmt.Fprintf(&b, "echo \"Building %s\"\n", image)
	fmt.Fprintf(&b, "docker build --quiet -t %s -t %s:latest .\n", image, t.Container)
	fmt.Fprintf(&b, "docker rm -f %s >/dev/null 2>&1 || true\n", t.Container)
	runArgs := ""
	if t.RunArgs != "" {
		runArgs = t.RunArgs + " "
	}
	fmt.Fprintf(&b, "docker run -d --name %s --restart unless-stopped %s%s\n", t.Container, runArgs, image)
	fmt.Fprintf(&b, "echo \"Started %s\"\n", t.Container)
	return b.String()
}

// quote single-quotes s for the shell.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// logWriter appends output to the deployment's log, a line at a time.
type logWriter struct {
	st  *store.Store
	id  int64
	mu  sync.Mutex
	buf []byte
}

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	if i := bytes.LastIndexByte(w.buf, '\n'); i >= 0 {
		w.st.AppendDeployLog(context.Background(), w.id, string(w.buf[:i+1]))
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

func (w *logWriter) Printf(format string, args ...any) { fmt.Fprintf(w, format, args...) }

func (w *logWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.st.AppendDeployLog(context.Background(), w.id, string(w.buf)+"\n")
		w.buf = nil
	}
}
