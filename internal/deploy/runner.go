package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/store"
)

// A QA Runner (github.com/wigy/qa-runner) builds and runs a commit by
// itself, as the repository's shipwerk.yml says, and gives each deployment
// its own address. Shipwerk only uses its API: launch, poll, stop. Its
// deployments expire, so Tend watches those Shipwerk made and stops the
// ones nobody tests any more.

// runnerClient calls one QA Runner.
type runnerClient struct {
	api   string
	token store.RunnerToken
	http  *http.Client
}

type runnerDeployment struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	URL    string `json:"url"`
	Reason string `json:"failure_reason"`
}

// ended tells why a deployment that was running is no more, or "".
func (d runnerDeployment) ended() string {
	switch d.Status {
	case "expired":
		return "it expired"
	case "stopped", "stopping":
		return "it was stopped on QA Runner"
	case "failed":
		return firstLine(d.Reason, "it failed")
	}
	return ""
}

// runnerError is a refusal by the API.
type runnerError struct {
	code    int
	message string
}

func (e *runnerError) Error() string {
	return fmt.Sprintf("QA Runner answered %d: %s", e.code, e.message)
}

func hasCode(err error, code int) bool {
	var e *runnerError
	return errors.As(err, &e) && e.code == code
}

func (d *Deployer) runner(t store.DeployTarget) runnerClient {
	c := runnerClient{api: t.RunnerAPI, token: t.RunnerToken, http: &http.Client{Timeout: 40 * time.Second}}
	if d.HTTP != nil {
		c.http.Transport = d.HTTP.Transport
	}
	// The token and repository credentials go only to the configured address.
	c.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

// call makes a request that answers with a deployment.
func (c runnerClient) call(ctx context.Context, method, path string, in any) (runnerDeployment, error) {
	var out runnerDeployment
	b, err := c.send(ctx, method, path, in)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(b, &out); err != nil || out.ID == "" {
		return out, errors.New("the answer isn't QA Runner's")
	}
	return out, nil
}

func (c runnerClient) send(ctx context.Context, method, path string, in any) ([]byte, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.api+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+string(c.token))
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reaching QA Runner: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("reaching QA Runner: %w", err)
	}
	if res.StatusCode/100 != 2 {
		var e struct {
			Error struct{ Message string }
		}
		msg := http.StatusText(res.StatusCode)
		if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
			msg = e.Error.Message
		}
		return nil, &runnerError{res.StatusCode, msg}
	}
	return b, nil
}

// log returns the part of a deployment's log from offset on, and the offset
// of the next part.
func (c runnerClient) log(ctx context.Context, id string, offset int64) (string, int64, error) {
	b, err := c.send(ctx, http.MethodGet, fmt.Sprintf("/v1/deployments/%s/log?offset=%d", url.PathEscape(id), offset), nil)
	if err != nil {
		return "", offset, err
	}
	var part struct {
		Log  string
		Next int64
	}
	if err := json.Unmarshal(b, &part); err != nil {
		return "", offset, err
	}
	return part.Log, part.Next, nil
}

func (c runnerClient) get(ctx context.Context, id string) (runnerDeployment, error) {
	return c.call(ctx, http.MethodGet, "/v1/deployments/"+url.PathEscape(id), nil)
}

// stop stops a deployment; one that is gone already is no error.
func (c runnerClient) stop(ctx context.Context, id string) error {
	_, err := c.call(ctx, http.MethodDelete, "/v1/deployments/"+url.PathEscape(id), nil)
	if hasCode(err, http.StatusNotFound) {
		return nil
	}
	return err
}

// CheckRunner tells whether a QA Runner target's address and token work.
func (d *Deployer) CheckRunner(ctx context.Context, t store.DeployTarget) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	t.RunnerAPI = strings.TrimRight(strings.TrimSpace(t.RunnerAPI), "/")
	_, err := d.runner(t).get(ctx, "connection-test")
	var refused *runnerError
	switch {
	case err == nil:
		return nil
	case hasCode(err, http.StatusUnauthorized):
		return store.ValidationError("API token: QA Runner doesn't accept it")
	case errors.As(err, &refused) && refused.code == http.StatusNotFound && refused.message == "deployment not found":
		return nil // signed in, and there is no such deployment
	case errors.As(err, &refused):
		return store.ValidationError("QA Runner address: no QA Runner answers there (" + err.Error() + ")")
	}
	return store.ValidationError("QA Runner address: " + err.Error())
}

// launch deploys commit on a QA Runner and returns the address it got.
// With runnerID, the runner has the deployment already: it is only
// followed until it runs.
func (d *Deployer) launch(ctx context.Context, id int64, t store.DeployTarget, commit, runnerID string, out *logWriter) (string, error) {
	timeout := d.Timeout
	if timeout == 0 {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	every := d.HealthEvery
	if every == 0 {
		every = 3 * time.Second
	}
	ended := func() error {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("the deployment took longer than %s", timeout)
		}
		return errors.New("stopped")
	}
	pause := func(n time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(n):
			return true
		}
	}

	c := d.runner(t)
	if runnerID != "" {
		return d.follow(ctx, id, c, runnerDeployment{ID: runnerID}, every, ended, pause, d.noRoom(id, t, out), out)
	}
	repo, err := runnerRepo(t.RepoURL)
	if err != nil {
		return "", err
	}
	credentials := d.Credentials
	if credentials == nil {
		credentials = repoCredentials
	}
	secret, err := credentials(ctx, repo)
	if err != nil {
		return "", err
	}
	d.stopEarlier(ctx, c, t, id, out)

	var dep runnerDeployment
	full, noRoom := false, d.noRoom(id, t, out)
	for {
		dep, err = c.call(ctx, http.MethodPost, "/v1/deployments", map[string]string{"repo": repo, "hash": commit, "credentials": secret})
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return "", ended()
		}
		if !hasCode(err, http.StatusServiceUnavailable) {
			return "", err
		}
		if !full {
			out.Printf("QA Runner runs as many deployments as it may; waiting for room\n")
			full = true
		}
		if err := noRoom(ctx); err != nil {
			return "", err
		}
		if !pause(10 * every) {
			return "", ended()
		}
	}
	if err := d.Store.SetDeploymentRunner(context.WithoutCancel(ctx), id, t.RunnerAPI, dep.ID); err != nil {
		return "", err
	}
	out.Printf("QA Runner's deployment %s\n", dep.ID)
	return d.follow(ctx, id, c, dep, every, ended, pause, noRoom, out)
}

// maxRunnerLog is how much of a QA Runner's log a deployment's log takes.
const maxRunnerLog = 512 << 10

// runnerLog copies a QA Runner's log of a deployment to ours, as it grows.
type runnerLog struct {
	d        *Deployer
	c        runnerClient
	id       int64
	runnerID string
	out      *logWriter
	next     int64
	off      bool // nothing more is copied
}

// copy adds what is new. A failure is left for the next time: the log never
// decides about the deployment. A QA Runner of an older version has no log.
func (l *runnerLog) copy(ctx context.Context) {
	for !l.off {
		text, next, err := l.c.log(ctx, l.runnerID, l.next)
		if err != nil {
			l.off = hasCode(err, http.StatusNotFound)
			return
		}
		if next <= l.next {
			return
		}
		l.out.flush()
		if err := l.d.Store.AppendRunnerLog(context.WithoutCancel(ctx), l.id, text, next); err != nil {
			log.Printf("deployment %d: %v", l.id, err)
			return
		}
		if l.next = next; next >= maxRunnerLog {
			l.off = true
			l.out.Printf("… the output is long; the rest isn't shown\n")
		}
	}
}

// follow polls a deployment on a QA Runner until it runs, and returns its
// address.
func (d *Deployer) follow(ctx context.Context, id int64, c runnerClient, dep runnerDeployment, every time.Duration,
	ended func() error, pause func(time.Duration) bool, noRoom func(context.Context) error, out *logWriter) (string, error) {
	status, misses := "", 0
	next, err := d.Store.RunnerLogOffset(ctx, id)
	if err != nil {
		return "", err
	}
	output := &runnerLog{d: d, c: c, id: id, runnerID: dep.ID, out: out, next: next, off: next >= maxRunnerLog}
	for {
		// What was written before the status changed goes above it, but the
		// first output belongs to the build.
		if status != "" && status != "queued" {
			output.copy(ctx)
		}
		if dep.Status != status {
			status = dep.Status
			out.Printf("%s\n", strings.ReplaceAll(status, "_", " "))
		}
		switch {
		case status == "running":
			if u, err := url.Parse(dep.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return "", errors.New("QA Runner gave no address for the deployment")
			}
			return dep.URL, d.Store.SetDeploymentURL(context.WithoutCancel(ctx), id, dep.URL)
		case dep.ended() != "":
			if strings.Contains(strings.TrimSpace(dep.Reason), "\n") {
				out.Printf("%s\n", dep.Reason)
				return "", errors.New(dep.ended() + " (see the log)")
			}
			return "", errors.New(dep.ended())
		}
		if status == "queued" {
			if err := noRoom(ctx); err != nil {
				if serr := c.stop(ctx, dep.ID); serr != nil {
					out.Printf("Couldn't stop it: %v\n", serr) // it expires by itself
				}
				return "", err
			}
		}
		if !pause(every) {
			return "", ended()
		}
		next, err := c.get(ctx, dep.ID)
		switch {
		case err == nil:
			dep, misses = next, 0
		case ctx.Err() != nil:
			return "", ended()
		default:
			// A restart of QA Runner takes a moment.
			if misses++; misses > 20 || hasCode(err, http.StatusNotFound) || hasCode(err, http.StatusUnauthorized) {
				return "", err
			}
		}
	}
}

// noRoom returns what a launch calls while the runner has no room for it,
// which may also be because an earlier one is still being stopped. After
// RoomAfter a deployment that Shipwerk keeps for a person gives up
// (store.NoRoom), and any other takes the place of such a one, of whichever
// project.
func (d *Deployer) noRoom(id int64, t store.DeployTarget, out *logWriter) func(context.Context) error {
	after := d.RoomAfter
	if after == 0 {
		after = time.Minute
	}
	var since time.Time
	return func(ctx context.Context) error {
		if since.IsZero() {
			since = time.Now()
		}
		if time.Since(since) < after {
			return nil
		}
		since = time.Now() // what it does now takes its time too
		cur, err := d.Store.Deployment(ctx, t.ProjectID, id)
		if err != nil {
			return err
		}
		if cur.ForPerson == store.ForPersonKept {
			return errors.New(store.NoRoom)
		}
		all, err := d.Store.RunnerDeployments(ctx)
		if err != nil {
			return nil // tried again
		}
		for _, e := range all {
			if e.RunnerAPI != t.RunnerAPI || e.ForPerson != store.ForPersonKept {
				continue
			}
			et, err := d.Store.DeployTarget(ctx, e.ProjectID, e.Env)
			if err != nil || et.RunnerAPI != e.RunnerAPI {
				continue
			}
			if err := d.runner(et).stop(ctx, e.RunnerID); err != nil {
				out.Printf("Couldn't stop deployment %d: %v\n", e.ID, err)
				continue
			}
			out.Printf("Stopped deployment %d, which was kept for a person, to make room\n", e.ID)
			if err := d.Store.EndDeployment(ctx, e.ID, "another change needed its place on the server"); err != nil {
				log.Printf("deployment %d: %v", e.ID, err)
			}
			break
		}
		return nil
	}
}

// stopEarlier makes room: an environment runs one deployment to be tested at
// a time, and one for a person beside it.
func (d *Deployer) stopEarlier(ctx context.Context, c runnerClient, t store.DeployTarget, id int64, out *logWriter) {
	all, err := d.Store.RunnerDeployments(ctx)
	if err != nil {
		log.Printf("deployment %d: %v", id, err)
		return
	}
	cur, err := d.Store.Deployment(ctx, t.ProjectID, id)
	if err != nil {
		log.Printf("deployment %d: %v", id, err)
		return
	}
	for _, e := range all {
		if e.ProjectID != t.ProjectID || e.Env != t.Env || e.ID >= id || e.RunnerAPI != t.RunnerAPI ||
			(e.ForPerson == store.ForTest) != (cur.ForPerson == store.ForTest) {
			continue
		}
		if err := c.stop(ctx, e.RunnerID); err != nil {
			out.Printf("Couldn't stop deployment %d: %v\n", e.ID, err)
			continue // Tend tries again
		}
		out.Printf("Stopped deployment %d\n", e.ID)
		if err := d.Store.EndDeployment(ctx, e.ID, fmt.Sprintf("deployment %d replaced it", id)); err != nil {
			log.Printf("deployment %d: %v", e.ID, err)
		}
	}
}

// Tend looks every interval at the deployments on QA Runners until ctx
// ends: it stops those that nobody tests any more and records those that
// ended by themselves.
func (d *Deployer) Tend(ctx context.Context, every time.Duration) {
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		for {
			d.TendOnce(ctx)
			select {
			case <-ctx.Done():
				return
			case <-time.After(every):
			}
		}
	}()
}

// TendOnce is one look of Tend.
func (d *Deployer) TendOnce(ctx context.Context) {
	all, err := d.Store.RunnerDeployments(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("QA Runner deployments: %v", err)
		}
		return
	}
	for _, e := range all {
		why, err := d.tend(ctx, e)
		if err == nil && why != "" {
			err = d.Store.EndDeployment(ctx, e.ID, why)
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("deployment %d on QA Runner: %v", e.ID, err) // tried again
		}
	}
}

// tend returns why a deployment runs no more, or "" if it does.
func (d *Deployer) tend(ctx context.Context, e store.RunnerDeployment) (string, error) {
	t, err := d.Store.DeployTarget(ctx, e.ProjectID, e.Env)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	if err != nil || !t.Runner() || t.RunnerAPI != e.RunnerAPI {
		// Without its token nothing can be done; it expires by itself.
		return "the project no longer uses that QA Runner", nil
	}
	c := d.runner(t)
	if !e.Needed {
		if err := c.stop(ctx, e.RunnerID); err != nil {
			return "", err
		}
		return e.Why, nil
	}
	cur, err := c.get(ctx, e.RunnerID)
	if hasCode(err, http.StatusNotFound) {
		return "QA Runner doesn't know it any more", nil
	}
	if err != nil {
		return "", err
	}
	return cur.ended(), nil
}

// Gone tells why a finished deployment runs no more, or "" when it does as
// far as can be told: what a tester found there then says nothing about the
// change. It asks a QA Runner itself, as Tend may not have looked yet.
func (d *Deployer) Gone(ctx context.Context, dep store.Deployment) string {
	why, err := d.gone(ctx, dep)
	if err != nil && ctx.Err() == nil {
		log.Printf("deployment %d: %v", dep.ID, err)
	}
	return why
}

func (d *Deployer) gone(ctx context.Context, dep store.Deployment) (string, error) {
	cur, err := d.Store.Deployment(ctx, dep.ProjectID, dep.ID)
	if err != nil || cur.Ended != "" {
		return cur.Ended, err
	}
	if cur.RunnerAPI == "" { // a server runs one version at a time
		by, err := d.Store.ReplacedBy(ctx, cur)
		if err != nil || by == 0 {
			return "", err
		}
		return fmt.Sprintf("deployment %d replaced it", by), nil
	}
	if cur.RunnerID == "" {
		return "", nil
	}
	why, err := d.tend(ctx, store.RunnerDeployment{Deployment: cur, Needed: true})
	if err != nil || why == "" {
		return "", err
	}
	return why, d.Store.EndDeployment(ctx, cur.ID, why)
}

// runnerRepo is a repository's https URL, without credentials: the only
// kind QA Runner fetches.
func runnerRepo(remote string) (string, error) {
	if r, ok := github.ParseRepo(remote); ok {
		return "https://github.com/" + r.Owner + "/" + r.Name + ".git", nil
	}
	u, err := url.Parse(strings.TrimSpace(remote))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", errors.New("QA Runner needs the repository's https:// URL; change it in the project's settings")
	}
	u.User = nil
	return u.String(), nil
}

// repoCredentials returns what fetching a repository takes: nothing when it
// is public, else the password or token Git uses here (its credential
// helper, gh for github.com).
func repoCredentials(ctx context.Context, repo string) (string, error) {
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=")
	open := exec.CommandContext(ctx, "git", "-c", "credential.helper=", "-c", "http.extraHeader=", "ls-remote", "--quiet", repo, "HEAD")
	open.Env = append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	open.Dir = os.TempDir()
	if open.Run() == nil {
		return "", nil
	}
	if ctx.Err() != nil {
		return "", errors.New("stopped")
	}
	u, err := url.Parse(repo)
	if err != nil {
		return "", err
	}
	fill := exec.CommandContext(ctx, "git", "credential", "fill")
	fill.Env, fill.Dir = env, os.TempDir()
	fill.Stdin = strings.NewReader("protocol=" + u.Scheme + "\nhost=" + u.Host + "\npath=" + strings.TrimPrefix(u.Path, "/") + "\n\n")
	out, _ := fill.Output()
	for _, line := range strings.Split(string(out), "\n") {
		if pw, ok := strings.CutPrefix(line, "password="); ok && pw != "" {
			return pw, nil
		}
	}
	return "", errors.New("Git has no credentials here for " + u.Host + ", and the repository isn't public")
}

func firstLine(s, otherwise string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if s = strings.TrimRight(strings.TrimSpace(s), ":"); s == "" {
		return otherwise
	}
	return s
}
