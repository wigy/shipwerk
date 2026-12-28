package cron

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/wigy/shipwerk/internal/specwriter"
	"github.com/wigy/shipwerk/internal/store"
)

// Tasks runs the service agent (specwriter.Launcher does).
type Tasks interface {
	Task(ctx context.Context, projectID int64, t specwriter.Task, actorID int64) (specwriter.TaskResult, error)
}

// maxReply bounds what is kept of an app's reply.
const maxReply = 4 << 10

// Runner runs the projects' cron jobs.
type Runner struct {
	Store *store.Store
	Tasks Tasks
	// Client calls the apps; default: one with a minute's timeout. It must
	// not follow redirects, which could take a token elsewhere.
	Client *http.Client
	// Now is the clock (nil: time.Now).
	Now func() time.Time
	// Retry is how long to wait while the service agent is busy with other
	// jobs (default 30 seconds), for at most BusyFor (default 3 hours).
	Retry, BusyFor time.Duration

	mu     sync.Mutex
	ctx    context.Context // cancelled by Shutdown; nil until first used
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

var defaultClient = &http.Client{Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) context() context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctx == nil {
		r.ctx, r.cancel = context.WithCancel(context.Background())
	}
	return r.ctx
}

// Shutdown stops the running jobs and waits until they have said so.
func (r *Runner) Shutdown() {
	r.context()
	r.cancel()
	r.wg.Wait()
}

// Wait waits for the running jobs to end.
func (r *Runner) Wait() { r.wg.Wait() }

// Save checks a job, works out when it runs next and stores it. An empty
// token keeps the stored one while the job calls the same host.
func (r *Runner) Save(ctx context.Context, j store.CronJob, keepToken bool, actorID int64) (int64, error) {
	if err := j.Validate(); err != nil {
		return 0, err
	}
	if j.ID != 0 {
		old, err := r.Store.CronJob(ctx, j.ProjectID, j.ID)
		if err != nil {
			return 0, err
		}
		j.Kind = old.Kind
		if j.Token == "" && keepToken && old.Token != "" && j.URL != "" {
			if host(old.URL) != host(j.URL) {
				return 0, store.ValidationError("token: enter it again, because the job now calls another server")
			}
			j.Token = old.Token
		}
	}
	if j.Kind == store.CronAudit && j.Language != "" {
		if _, ok := language(j.Language); !ok {
			return 0, store.ValidationError("language: choose one from the list")
		}
	}
	next, err := r.next(j)
	if err != nil {
		return 0, store.ValidationError("schedule: " + err.Error())
	}
	j.NextAt = next
	return r.Store.SaveCronJob(ctx, j, actorID)
}

func host(url string) string {
	scheme, rest, _ := strings.Cut(url, "://")
	h, _, _ := strings.Cut(rest, "/")
	h, _, _ = strings.Cut(h, "?")
	return strings.ToLower(scheme + "://" + h)
}

func (r *Runner) next(j store.CronJob) (time.Time, error) {
	s, err := ParseSchedule(j.Schedule)
	if err != nil {
		return time.Time{}, err
	}
	loc, err := j.Location()
	if err != nil {
		return time.Time{}, err
	}
	return s.Next(r.now().In(loc)), nil
}

// Start looks for due jobs every interval until ctx ends, and runs them
// attributed to actorID. A job whose time passed while Shipwerk was down
// runs once.
func (r *Runner) Start(ctx context.Context, every time.Duration, actorID int64) {
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(every):
			}
			if err := r.Tick(ctx, actorID); err != nil && ctx.Err() == nil {
				log.Printf("cron jobs: %v", err)
			}
		}
	}()
}

// Tick starts the jobs that are due.
func (r *Runner) Tick(ctx context.Context, actorID int64) error {
	jobs, err := r.Store.DueCronJobs(ctx, r.now())
	if err != nil {
		return err
	}
	for _, j := range jobs {
		next, err := r.next(j)
		if err != nil {
			log.Printf("cron job %d: %v", j.ID, err)
			continue
		}
		// First, so a job that can't even start isn't tried every time.
		if err := r.Store.SetCronNext(ctx, j.ID, next); err != nil {
			return err
		}
		if j.Kind != store.CronHTTP {
			// A stopped project starts no new work; its apps still run, so
			// calls to them go on.
			p, err := r.Store.Project(ctx, j.ProjectID)
			if err != nil {
				return err
			}
			if p.Stopped() {
				continue
			}
		}
		if err := r.start(ctx, j, false, actorID); err != nil && !errors.Is(err, store.ErrCronRunning) {
			return err
		}
	}
	return nil
}

// RunNow starts a job whatever its schedule says, also a disabled one.
func (r *Runner) RunNow(ctx context.Context, projectID, id, actorID int64) error {
	j, err := r.Store.CronJob(ctx, projectID, id)
	if err != nil {
		return err
	}
	return r.start(ctx, j, true, actorID)
}

func (r *Runner) start(ctx context.Context, j store.CronJob, force bool, actorID int64) error {
	run := r.context()
	if run.Err() != nil {
		return nil // shutting down
	}
	id, err := r.Store.StartCronRun(ctx, j.ID, actorID)
	if err != nil {
		return err
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		out := store.CronRun{ID: id, JobID: j.ID}
		var seen string
		var err error
		if j.Kind == store.CronHTTP {
			out.Message, out.Detail, err = r.call(run, j)
		} else {
			seen, err = r.task(run, j, &out, force, actorID)
		}
		out.Status = store.CronDone
		if err != nil {
			out.Status, out.Message, seen = store.CronFailed, err.Error(), ""
			if run.Err() != nil {
				out.Message = "interrupted: Shipwerk was shut down"
			}
		}
		if err := r.Store.FinishCronRun(context.WithoutCancel(run), out, seen); err != nil {
			log.Printf("cron job %d: %v", j.ID, err)
		}
	}()
	return nil
}

// call calls the job's API; any 2xx answer is a success.
func (r *Runner) call(ctx context.Context, j store.CronJob) (message, detail string, err error) {
	return r.send(ctx, j, j.Method, []byte(j.Body))
}

func (r *Runner) send(ctx context.Context, j store.CronJob, method string, body []byte) (message, detail string, err error) {
	req, err := http.NewRequestWithContext(ctx, method, j.URL, bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", "Shipwerk")
	req.Header.Set("Accept", "application/json")
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if j.Token != "" {
		req.Header.Set("Authorization", "Bearer "+string(j.Token))
	}
	client := r.Client
	if client == nil {
		client = defaultClient
	}
	started := time.Now()
	res, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxReply))
	if err != nil {
		return "", "", fmt.Errorf("reading the reply: %w", err)
	}
	detail = strings.ToValidUTF8(string(b), "�")
	if j.Token != "" {
		detail = strings.ReplaceAll(detail, string(j.Token), "[token]")
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return "", detail, fmt.Errorf("the app answered %s", res.Status)
	}
	return fmt.Sprintf("%s in %s", res.Status, time.Since(started).Round(time.Millisecond)), detail, nil
}

// task has the service agent do an agent task or an audit. While the agent
// is busy with other jobs this one waits.
func (r *Runner) task(ctx context.Context, j store.CronJob, out *store.CronRun, force bool, actorID int64) (seen string, err error) {
	if r.Tasks == nil {
		return "", errors.New("this server can't run agents")
	}
	t := specwriter.Task{Key: j.SpecKey(), Title: j.Name, Body: j.Task}
	if j.Kind == store.CronAudit {
		t.Body = auditTask
		t.Prepare = func(ctx context.Context, dir string) (string, string) { return prepareAudit(ctx, dir, j.Language) }
		if !force {
			t.Seen = j.Seen
		}
	}
	note := func(runID int64, msg string) {
		if err := r.Store.NoteCronRun(context.WithoutCancel(ctx), out.ID, runID, msg); err != nil {
			log.Printf("cron job %d: %v", j.ID, err)
		}
	}
	t.Started = func(runID int64) { note(runID, "the service agent works on it") }
	retry, busyFor := r.Retry, r.BusyFor
	if retry == 0 {
		retry = 30 * time.Second
	}
	if busyFor == 0 {
		busyFor = 3 * time.Hour
	}
	var res specwriter.TaskResult
	for deadline := time.Now().Add(busyFor); ; {
		res, err = r.Tasks.Task(ctx, j.ProjectID, t, actorID)
		var busy store.AgentBusyError
		if !errors.Is(err, store.ErrRunActive) && !errors.As(err, &busy) || time.Now().After(deadline) {
			break
		}
		note(0, "waiting for the service agent, which does other jobs")
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(retry):
		}
	}
	out.AgentRunID, out.Detail = res.RunID, res.Report
	if err != nil {
		return "", err
	}
	if res.Unchanged {
		out.Message = "nothing has changed since the last audit"
		return res.Seen, nil
	}
	out.Message = found(res)
	if j.Kind == store.CronAgent && j.URL != "" {
		b, err := json.Marshal(map[string]any{"job": j.Name, "run": out.ID, "report": res.Report, "specs": res.Specs, "questions": res.Questions})
		if err != nil {
			return "", err
		}
		msg, reply, err := r.send(ctx, j, http.MethodPost, b)
		if err != nil {
			return "", fmt.Errorf("sending the report to the app: %w %s", err, strings.TrimSpace(reply))
		}
		out.Message += "; report sent (" + msg + ")"
	}
	return res.Seen, nil
}

func found(res specwriter.TaskResult) string {
	count := func(n int, what string) string {
		if n == 1 {
			return "1 " + what
		}
		return fmt.Sprintf("%d %ss", n, what)
	}
	switch {
	case res.Specs == 0 && res.Questions == 0:
		return "no new specs"
	case res.Questions == 0:
		return count(res.Specs, "new spec")
	case res.Specs == 0:
		return count(res.Questions, "question")
	}
	return count(res.Specs, "new spec") + " and " + count(res.Questions, "question")
}
