package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/store"
)

// testingView is a job in the qa stage as the testing pages show it.
type testingView struct {
	store.Job
	State      string // ready, deploying, deploy, failed, agent, queued
	StateLabel string
	Deployment store.Deployment // of the job's head, if any
	OnServer   bool             // the test server runs the job's head now
}

// testingContext is what both testing pages show about how testing works.
type testingContext struct {
	Mode       string // checkpoint.TestHuman, TestAgent, TestNone or TestSkip
	Tests      bool   // someone tests: not TestNone or TestSkip
	ModeLabel  string
	Target     store.DeployTarget
	HasTarget  bool
	Running    store.Deployment // the test server's latest deployment
	HasRunning bool
	URL        string // where the test server is reached, if known
}

func (s *Server) testingContext(ctx context.Context, projectID int64) (testingContext, error) {
	var c testingContext
	cp, err := s.store.ProjectCheckpoint(ctx, projectID, "manual_testing")
	if err != nil {
		return c, err
	}
	c.Mode, c.Tests = cp.Mode, checkpoint.ManualTests(cp.Mode)
	c.ModeLabel = map[string]string{checkpoint.TestHuman: "by a person", checkpoint.TestAgent: "by the QA agent",
		checkpoint.TestNone: "off", checkpoint.TestSkip: "skipped"}[cp.Mode]
	c.Target, err = s.store.TestTarget(ctx, projectID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return c, err
	}
	c.HasTarget = err == nil
	if c.HasTarget {
		c.Running, err = s.store.LatestDeployment(ctx, projectID, c.Target.Env)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return c, err
		}
		c.HasRunning = err == nil && c.Running.Ended == ""
		c.URL = c.Target.URL
		if c.Target.Runner() && c.HasRunning && c.Running.Up() {
			c.URL = c.Running.URL // each deployment has its own
		}
	}
	return c, nil
}

func (s *Server) testingView(ctx context.Context, tc testingContext, j store.Job) testingView {
	v := testingView{Job: j}
	if j.QADeployment != 0 {
		if dep, err := s.store.Deployment(ctx, j.ProjectID, j.QADeployment); err == nil && dep.Commit == j.HeadCommit {
			v.Deployment = dep
			v.OnServer = dep.Up() && (dep.RunnerAPI != "" || tc.HasRunning && tc.Running.ID == dep.ID)
		}
	}
	switch {
	case v.Deployment.Status == store.DeployRunning:
		v.State, v.StateLabel = "deploying", "deploying"
	case v.Deployment.Status == store.DeployFailed:
		v.State, v.StateLabel = "failed", "deployment failed"
	case j.Status == store.JobWaiting && v.OnServer:
		v.State, v.StateLabel = "ready", "ready to test"
	case j.Status == store.JobWaiting && v.Deployment.ID == 0:
		v.State, v.StateLabel = "deploy", "needs deploying"
	case j.Status == store.JobWaiting:
		v.State, v.StateLabel = "deploy", "needs deploying again"
	case j.QARun != 0:
		v.State, v.StateLabel = "agent", "the QA agent tests"
	default:
		v.State, v.StateLabel = "queued", "in line"
	}
	return v
}

func (s *Server) testingPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	tc, err := s.testingContext(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	jobs, err := s.store.TestingJobs(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	var views []testingView
	active := false
	for _, j := range jobs {
		views = append(views, s.testingView(ctx, tc, j))
		active = active || j.Status != store.JobWaiting
	}
	recent, err := s.store.RecentJobTests(ctx, p.ID, 20)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "testing", map[string]any{"Project": p, "Jobs": views, "Testing": tc, "Recent": recent,
		"Active": active, "Done": r.URL.Query().Get("done")})
}

func (s *Server) testingJobPage(w http.ResponseWriter, r *http.Request) {
	p, j, ok := s.loadJob(w, r)
	if !ok {
		return
	}
	s.renderTestingJob(w, r, p, j, "", http.StatusOK)
}

func (s *Server) renderTestingJob(w http.ResponseWriter, r *http.Request, p store.Project, j store.Job, msg string, code int) {
	ctx := r.Context()
	tc, err := s.testingContext(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	tests, err := s.store.JobTests(ctx, j.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	for i, k := 0, len(tests)-1; i < k; i, k = i+1, k-1 { // newest first
		tests[i], tests[k] = tests[k], tests[i]
	}
	shots, err := s.store.JobScreenshots(ctx, j.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	byRun := map[int64][]store.Screenshot{}
	for _, p := range shots {
		byRun[p.RunID] = append(byRun[p.RunID], p)
	}
	actions := map[string]bool{}
	for _, a := range orchestrator.Actions(j, false) {
		actions[a] = true
	}
	v := s.testingView(ctx, tc, j)
	s.renderStatus(w, code, "testing_job", map[string]any{"Project": p, "Job": v, "Testing": tc, "Tests": tests, "Shots": byRun,
		"Actions": actions, "InQA": j.Stage == store.StageQA && j.Active(),
		"TestHTML": s.renderHTML(j.SpecTest), "PlanHTML": s.renderHTML(j.SpecBody),
		"Active":  j.Stage == store.StageQA && (j.Status == store.JobQueued || j.Status == store.JobRunning),
		"Message": msg})
}

// screenshot serves a picture the QA agent took.
func (s *Server) screenshot(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("shot"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	shot, err := s.store.Screenshot(r.Context(), p.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", shot.MediaType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=86400, immutable")
	w.Write(shot.Data)
}

// testingAction applies a tester's action (form: action, note): deploy,
// accept, decline or skip testing.
func (s *Server) testingAction(w http.ResponseWriter, r *http.Request) {
	p, j, ok := s.loadJob(w, r)
	if !ok {
		return
	}
	if s.opts.Orchestrator == nil {
		http.Error(w, "jobs are not enabled on this server", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	action := r.PostFormValue("action")
	switch action {
	case orchestrator.ActDeployTest, orchestrator.ActAcceptTest, orchestrator.ActDeclineTest, orchestrator.ActSkipTest, orchestrator.ActRetry:
	default:
		http.Error(w, "unknown action", http.StatusBadRequest)
		return
	}
	note := strings.TrimSpace(strings.ReplaceAll(r.PostFormValue("note"), "\r\n", "\n"))
	err := s.opts.Orchestrator.Act(r.Context(), p.ID, j.ID, s.who(r.Context()).ID, action, note)
	if isUserError(err) {
		s.renderTestingJob(w, r, p, j, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	switch action {
	case orchestrator.ActAcceptTest:
		http.Redirect(w, r, fmt.Sprintf("/projects/%d/testing?done=accepted", p.ID), http.StatusSeeOther)
	case orchestrator.ActDeclineTest:
		http.Redirect(w, r, fmt.Sprintf("/projects/%d/testing?done=declined", p.ID), http.StatusSeeOther)
	case orchestrator.ActSkipTest:
		http.Redirect(w, r, fmt.Sprintf("/projects/%d/testing?done=skipped", p.ID), http.StatusSeeOther)
	default:
		http.Redirect(w, r, fmt.Sprintf("/projects/%d/testing/%d", p.ID, j.ID), http.StatusSeeOther)
	}
}
