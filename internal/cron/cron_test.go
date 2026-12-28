package cron

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/specwriter"
	"github.com/wigy/shipwerk/internal/store"
)

type fakeTasks struct {
	got  []specwriter.Task
	next func(specwriter.Task) (specwriter.TaskResult, error)
}

func (f *fakeTasks) Task(_ context.Context, _ int64, t specwriter.Task, _ int64) (specwriter.TaskResult, error) {
	f.got = append(f.got, t)
	return f.next(t)
}

type env struct {
	*Runner
	t     *testing.T
	actor int64
	now   time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.SeedExample(ctx); err != nil {
		t.Fatal(err)
	}
	a, err := st.ActorByName(ctx, "wigy")
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, actor: a.ID, now: time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)}
	e.Runner = &Runner{Store: st, Now: func() time.Time { return e.now }, Retry: time.Millisecond}
	return e
}

func (e *env) save(j store.CronJob) store.CronJob {
	e.t.Helper()
	j.ProjectID = 1
	id, err := e.Save(context.Background(), j, true, e.actor)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.job(id)
}

func (e *env) job(id int64) store.CronJob {
	e.t.Helper()
	j, err := e.Store.CronJob(context.Background(), 1, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return j
}

func (e *env) tick() {
	e.t.Helper()
	if err := e.Tick(context.Background(), e.actor); err != nil {
		e.t.Fatal(err)
	}
	e.Wait()
}

func (e *env) runs(id int64) []store.CronRun {
	e.t.Helper()
	rs, err := e.Store.CronRuns(context.Background(), id, 50)
	if err != nil {
		e.t.Fatal(err)
	}
	return rs
}

func TestAPICall(t *testing.T) {
	e := newEnv(t)
	status, calls := 200, 0
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		b, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer s3cret" || string(b) != `{"actor":"Shipwerk"}` {
			t.Errorf("got %s %q %s", r.Method, r.Header, b)
		}
		if status == 302 {
			w.Header().Set("Location", "/elsewhere")
		}
		w.WriteHeader(status)
		io.WriteString(w, "topped up, s3cret")
	}))
	defer app.Close()
	j := e.save(store.CronJob{Kind: store.CronHTTP, Name: "Credits", Enabled: true, Schedule: "0 2 * * *", TZ: "UTC",
		Method: "POST", URL: app.URL + "/top-up", Token: "s3cret", Body: `{"actor":"Shipwerk"}`})
	e.tick()
	if calls != 0 {
		t.Fatal("ran before its time")
	}
	// Down for three days: it runs once. A stopped project's app still runs.
	if _, err := e.Store.StopProject(context.Background(), 1, e.actor); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(73 * time.Hour)
	e.tick()
	e.tick()
	rs := e.runs(j.ID)
	if calls != 1 || len(rs) != 1 || rs[0].Status != store.CronDone || rs[0].Detail != "topped up, [token]" || rs[0].FinishedAt == "" {
		t.Fatalf("calls %d, runs %+v", calls, rs)
	}
	if got := e.job(j.ID).NextAt; !got.After(e.now) {
		t.Errorf("next at %s", got)
	}
	for _, status = range []int{500, 302} { // a redirect isn't followed with the token
		if err := e.RunNow(context.Background(), 1, j.ID, e.actor); err != nil {
			t.Fatal(err)
		}
		e.Wait()
		if r := e.runs(j.ID)[0]; r.Status != store.CronFailed || !strings.Contains(r.Message, fmt.Sprint(status)) {
			t.Errorf("%d: %+v", status, r)
		}
	}
	if calls != 3 {
		t.Errorf("%d calls", calls)
	}
	if c, err := e.Store.ProjectCounts(context.Background(), 1); err != nil || c.CronFailed != 1 {
		t.Errorf("counts %+v, %v", c, err)
	}
	// An off job doesn't run on its schedule.
	j.Enabled = false
	e.save(j)
	e.now = e.now.Add(48 * time.Hour)
	e.tick()
	if calls != 3 {
		t.Error("an off job ran")
	}
}

func TestSaveKeepsTheToken(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	j := e.save(store.CronJob{Kind: store.CronHTTP, Name: "x", Schedule: "0 2 * * *", Method: "GET", URL: "https://a.example.com/1", Token: "s3cret"})
	if s := fmt.Sprintf("%v %+v %#v", j, j, j); strings.Contains(s, "s3cret") {
		t.Errorf("the token prints: %s", s)
	}
	j.Token, j.URL = "", "https://a.example.com/2"
	if j = e.save(j); j.Token != "s3cret" {
		t.Error("lost the token")
	}
	j.Token, j.URL = "", "https://b.example.com/2"
	if _, err := e.Save(ctx, j, true, e.actor); err == nil {
		t.Error("another server would get the stored token")
	}
	if id, err := e.Save(ctx, j, false, e.actor); err != nil || e.job(id).Token != "" {
		t.Errorf("removing it: %v", err)
	}
	for _, bad := range []store.CronJob{
		{Kind: store.CronHTTP, Method: "POST", URL: "http://a.example.com/", Token: "t"}, // readable on the way
		{Kind: store.CronHTTP, Method: "POST", URL: "https://a.example.com/", Body: "{"},
		{Kind: store.CronHTTP, Method: "POST", URL: "file:///etc/passwd"},
		{Kind: store.CronHTTP, Method: "BREW", URL: "https://a.example.com/"},
		{Kind: store.CronAgent},
		{Kind: store.CronAudit, Language: "cobol"},
		{Kind: "shell"},
	} {
		bad.ProjectID, bad.Name, bad.Schedule = 1, "bad", "0 2 * * *"
		if _, err := e.Save(ctx, bad, true, e.actor); err == nil {
			t.Errorf("saved %+v", bad)
		}
	}
}

func TestAgentJobs(t *testing.T) {
	e := newEnv(t)
	busy := 2
	tasks := &fakeTasks{next: func(task specwriter.Task) (specwriter.TaskResult, error) {
		if busy > 0 {
			busy--
			return specwriter.TaskResult{}, store.AgentBusyError{Agent: "Service agent", Running: 1, Max: 1}
		}
		return specwriter.TaskResult{Specs: 2, Questions: 1, Report: "Found it.", Seen: "abc"}, nil
	}}
	e.Tasks = tasks
	var report string
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		report = string(b)
	}))
	defer app.Close()
	j := e.save(store.CronJob{Kind: store.CronAgent, Name: "Timetables", Enabled: true, Schedule: "0 2 * * *", TZ: "UTC", Task: "Check them.", URL: app.URL})
	e.now = e.now.Add(2 * time.Hour)
	e.tick()
	r := e.runs(j.ID)[0]
	if len(tasks.got) != 3 || r.Status != store.CronDone || !strings.HasPrefix(r.Message, "2 new specs and 1 question; report sent") || r.Detail != "Found it." {
		t.Fatalf("%d tries, %+v", len(tasks.got), r)
	}
	if !strings.Contains(report, `"report":"Found it."`) || tasks.got[0].Key != j.SpecKey() || tasks.got[0].Body != "Check them." {
		t.Errorf("report %s, task %+v", report, tasks.got[0])
	}

	// The audit tells the agent what it looked at before, unless a person
	// asks for it now.
	a := e.save(store.CronJob{Kind: store.CronAudit, Name: "Audit", Enabled: true, Schedule: "0 2 * * *", TZ: "UTC"})
	for range 2 {
		e.now = e.now.Add(24 * time.Hour)
		e.tick()
	}
	var seen []string
	for _, g := range tasks.got {
		if g.Key == a.SpecKey() {
			seen = append(seen, g.Seen)
		}
	}
	if strings.Join(seen, ",") != ",abc" {
		t.Errorf("seen %q", seen)
	}
	if err := e.RunNow(context.Background(), 1, a.ID, e.actor); err != nil {
		t.Fatal(err)
	}
	e.Wait()
	if last := tasks.got[len(tasks.got)-1]; last.Seen != "" || last.Prepare == nil {
		t.Errorf("run now: %+v", last)
	}
	if _, err := e.Save(context.Background(), store.CronJob{ProjectID: 1, Kind: store.CronAudit, Name: "Second", Schedule: "0 2 * * *"}, true, e.actor); err == nil {
		t.Error("a second audit")
	}

	// A failed audit is looked at again the next day.
	tasks.next = func(specwriter.Task) (specwriter.TaskResult, error) {
		return specwriter.TaskResult{Seen: "new"}, errors.New("no reply")
	}
	e.now = e.now.Add(24 * time.Hour)
	e.tick()
	if got := e.job(a.ID); got.Seen != "abc" || e.runs(a.ID)[0].Status != store.CronFailed {
		t.Errorf("after a failure: %+v", got)
	}
	// Nothing new starts on its own in a stopped project.
	n := len(tasks.got)
	if _, err := e.Store.StopProject(context.Background(), 1, e.actor); err != nil {
		t.Fatal(err)
	}
	e.now = e.now.Add(24 * time.Hour)
	e.tick()
	if len(tasks.got) != n {
		t.Error("ran in a stopped project")
	}
}

func TestPrepareAudit(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"app/pyproject.toml", "app/node_modules/x/package.json", "go.mod", "tools/go.mod"} {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(f)), 0o755)
		os.WriteFile(filepath.Join(dir, f), nil, 0o644)
	}
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\necho \"Vulnerability GO-2026-7052 in $PWD, key $GH_TOKEN.\"\nexit 3\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("GH_TOKEN", "s3cret")
	notes, state := prepareAudit(context.Background(), dir, "")
	for _, want := range []string{"## Go", "## Python", "in ., key .", "exit status 3", "wasn't run"} {
		if !strings.Contains(notes, want) {
			t.Errorf("no %q in:\n%s", want, notes)
		}
	}
	if strings.Contains(notes, "JavaScript") || strings.Count(notes, "The dependency audit") != 1 || state != "GO-2026-7052" {
		t.Errorf("state %q, notes:\n%s", state, notes)
	}
	if notes, _ := prepareAudit(context.Background(), dir, "rust"); !strings.Contains(notes, "## Rust") || strings.Contains(notes, "## Go") {
		t.Errorf("chosen language: %s", notes)
	}
}
