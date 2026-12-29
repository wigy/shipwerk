package web

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/workflow"
)

func workURL(projectID int64) string {
	return "/projects/" + strconv.FormatInt(projectID, 10) + "/work"
}

func workItemURL(projectID, itemID int64) string {
	return workURL(projectID) + "/" + strconv.FormatInt(itemID, 10)
}

// workEnabled answers 503 when the server runs without workflows.
func (s *Server) workEnabled(w http.ResponseWriter) bool {
	if s.opts.Work == nil {
		http.Error(w, "workflows are not enabled on this server", http.StatusServiceUnavailable)
		return false
	}
	return true
}

// workRow is one item in the list, with what it needs from a person.
type workRow struct {
	store.WorkItem
	Attention string // approval, failed, report; empty if none
}

func (s *Server) attention(ctx context.Context, w store.WorkItem) string {
	switch {
	case w.State == store.WorkNew && w.Requested:
		return "request"
	case w.State == store.WorkApproval:
		return "approval"
	case w.State == store.WorkFailed:
		return "failed"
	}
	if waits, err := s.opts.Work.AwaitsPerson(ctx, w); err == nil && waits {
		return "report"
	}
	return ""
}

func (s *Server) workPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok || !s.workEnabled(w) {
		return
	}
	q := r.URL.Query()
	f := store.WorkFilter{Type: q.Get("type"), State: q.Get("state")}
	if !slices.Contains(store.WorkTypes, f.Type) {
		f.Type = ""
	}
	if !slices.Contains(store.WorkStates, f.State) {
		f.State = ""
	}
	items, err := s.store.WorkItems(r.Context(), p.ID, f)
	if err != nil {
		s.fail(w, err)
		return
	}
	var rows []workRow
	for _, it := range items {
		rows = append(rows, workRow{it, s.attention(r.Context(), it)})
	}
	s.render(w, "work", map[string]any{"Project": p, "Items": rows, "Filter": f,
		"Types": store.WorkTypes, "States": store.WorkStates})
}

func (s *Server) newWorkPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok || !s.workEnabled(w) {
		return
	}
	item := store.WorkItem{Type: r.URL.Query().Get("type")}
	if item.Type != store.WorkBug {
		item.Type = store.WorkFeature
	}
	if id, err := strconv.ParseInt(r.URL.Query().Get("spec"), 10, 64); err == nil {
		item, err = s.changeFromAnswer(r.Context(), p.ID, id, r.URL.Query().Get("question"))
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			s.fail(w, err)
			return
		}
	}
	s.renderNewWork(w, r, p, item, true, "", http.StatusOK)
}

func (s *Server) renderNewWork(w http.ResponseWriter, r *http.Request, p store.Project, item store.WorkItem, start bool, msg string, code int) {
	mods, err := s.store.Modules(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.renderStatus(w, code, "work_new", map[string]any{"Project": p, "Item": item, "Start": start,
		"Modules": mods, "Message": msg})
}

func (s *Server) createWork(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok || !s.workEnabled(w) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	item := store.WorkItem{ProjectID: p.ID, Type: r.PostFormValue("type"),
		Title:         strings.TrimSpace(r.PostFormValue("title")),
		DescriptionMD: strings.ReplaceAll(r.PostFormValue("description"), "\r\n", "\n")}
	if m := r.PostFormValue("module"); m != "" {
		id, _ := strconv.ParseInt(m, 10, 64)
		mods, err := s.store.Modules(r.Context(), p.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		for _, x := range mods {
			if x.ID == id {
				item.ModuleID = id
			}
		}
	}
	start := r.PostFormValue("start") != ""
	id, err := s.opts.Work.Create(r.Context(), item, start, s.who(r.Context()).ID)
	if isUserError(err) {
		s.renderNewWork(w, r, p, item, start, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, workItemURL(p.ID, id), http.StatusSeeOther)
}

func (s *Server) loadWorkItem(w http.ResponseWriter, r *http.Request) (store.Project, store.WorkItem, bool) {
	p, ok := s.loadProject(w, r)
	if !ok || !s.workEnabled(w) {
		return p, store.WorkItem{}, false
	}
	id, err := strconv.ParseInt(r.PathValue("item"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return p, store.WorkItem{}, false
	}
	item, err := s.store.WorkItem(r.Context(), p.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return p, item, false
	}
	if err != nil {
		s.fail(w, err)
		return p, item, false
	}
	return p, item, true
}

func (s *Server) workItemPage(w http.ResponseWriter, r *http.Request) {
	p, item, ok := s.loadWorkItem(w, r)
	if !ok {
		return
	}
	s.renderWorkItem(w, r, p, item, "", http.StatusOK)
}

// itemSpec is one of an item's specs with its latest coding job.
type itemSpec struct {
	store.Spec
	Job      *store.Job
	TestHTML template.HTML
}

// qaView is the work item page's manual testing card.
type qaView struct {
	Mode       string // manual_testing: human, agent, none or skip
	Testing    bool   // someone tests: not none or skip
	Target     *store.DeployTarget
	Deployment *store.Deployment  // the latest made for the active QA run
	CanDeploy  bool               // the QA run waits for a person to deploy
	Shots      []store.Screenshot // of the QA agent's latest run
}

// qaState gathers the QA card for an item.
func (s *Server) qaState(ctx context.Context, item store.WorkItem) (qaView, error) {
	var v qaView
	mode, err := s.store.ProjectCheckpoint(ctx, item.ProjectID, "manual_testing")
	if err != nil {
		return v, err
	}
	v.Mode, v.Testing = mode.Mode, checkpoint.ManualTests(mode.Mode)
	if v.Shots, err = s.store.ItemScreenshots(ctx, item.ID); err != nil {
		return v, err
	}
	t, err := s.store.TestTarget(ctx, item.ProjectID)
	switch {
	case err == nil:
		v.Target = &t
	case !errors.Is(err, store.ErrNotFound):
		return v, err
	}
	if item.Stage != workflow.StageQA || item.State != store.WorkRunning {
		return v, nil
	}
	run, active, err := s.store.ActiveWorkRun(ctx, item.ID)
	if err != nil || !active {
		return v, err
	}
	dep, err := s.store.RunDeployment(ctx, run.ID)
	switch {
	case err == nil:
		v.Deployment = &dep
	case !errors.Is(err, store.ErrNotFound):
		return v, err
	}
	v.CanDeploy = run.Ref == workflow.QADeployWait && v.Deployment == nil && v.Target != nil && s.opts.Deployer != nil
	return v, nil
}

// workDeploy deploys for an item whose QA stage waits for a person to.
func (s *Server) workDeploy(w http.ResponseWriter, r *http.Request) {
	p, item, ok := s.loadWorkItem(w, r)
	if !ok {
		return
	}
	v, err := s.qaState(r.Context(), item)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !v.CanDeploy {
		s.renderWorkItem(w, r, p, item, "This item doesn't wait for a deployment now.", http.StatusConflict)
		return
	}
	run, _, err := s.store.ActiveWorkRun(r.Context(), item.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if _, err := s.startDeployment(r, p.ID, v.Target.Env, run.ID); err != nil {
		if !isDeployRefusal(err) {
			s.fail(w, err)
			return
		}
		s.renderWorkItem(w, r, p, item, err.Error(), http.StatusConflict)
		return
	}
	s.opts.Work.Wake()
	http.Redirect(w, r, workItemURL(p.ID, item.ID), http.StatusSeeOther)
}

func (s *Server) renderWorkItem(w http.ResponseWriter, r *http.Request, p store.Project, item store.WorkItem, msg string, code int) {
	ctx := r.Context()
	work := s.opts.Work
	def, err := work.Definition(ctx, item)
	if err != nil {
		s.fail(w, err)
		return
	}
	events, err := work.Allowed(ctx, item)
	if err != nil {
		s.fail(w, err)
		return
	}
	allowed := map[string]bool{}
	for _, ev := range events {
		allowed[ev] = true
	}
	qa, err := s.qaState(ctx, item)
	if err != nil {
		s.fail(w, err)
		return
	}
	history, err := s.store.WorkTransitions(ctx, item.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	specs, err := s.store.WorkItemSpecs(ctx, p.ID, item.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	var rows []itemSpec
	var waiting *jobActs // the job the coding stage waits for a person on
	for _, sp := range specs {
		row := itemSpec{Spec: sp, TestHTML: s.renderHTML(sp.TestMD)}
		jobs, err := s.store.SpecJobs(ctx, p.ID, sp.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		if len(jobs) > 0 {
			row.Job = &jobs[0] // newest first
			if j := *row.Job; waiting == nil && item.Stage == workflow.StageCoding && item.State == store.WorkRunning && j.Status == store.JobWaiting && s.opts.Orchestrator != nil {
				reviews, err := s.store.JobReviews(ctx, j.ID)
				if err != nil {
					s.fail(w, err)
					return
				}
				acts := newJobActs(j, reviews, backToWork+strconv.FormatInt(item.ID, 10))
				waiting = &acts
			}
		}
		rows = append(rows, row)
	}
	questions, err := s.store.SourceQuestions(ctx, p.ID, store.TopicSpecs, store.SourceWorkItem, strconv.FormatInt(item.ID, 10))
	if err != nil {
		s.fail(w, err)
		return
	}
	request, err := s.store.AppRequest(ctx, item.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.fail(w, err)
		return
	}
	var stages []stageView
	state := "done"
	for _, st := range def.Stages {
		v := stageView{Key: st.Key, Label: st.Label}
		switch {
		case item.State == store.WorkDone:
			v.State = "done"
		case st.Key == item.Stage:
			v.State, state = "current", "todo"
		default:
			v.State = state
		}
		if st.ApprovalAfter {
			v.Label += " ✓" // a person approves after this stage
		}
		stages = append(stages, v)
	}
	// Newest first.
	slices.Reverse(history)
	s.renderStatus(w, code, "work_item", map[string]any{"Project": p, "Item": item, "Request": request, "Declined": workflow.Declined(item),
		"DescriptionHTML": s.renderHTML(item.DescriptionMD), "Stages": stages, "Allowed": allowed,
		"Manual": work.Manual(item.Stage), "History": history, "Specs": rows, "Questions": questions,
		"Message": msg, "QA": qa, "Waiting": waiting, "Active": item.State == store.WorkRunning || item.State == store.WorkReady})
}

// workAction applies a person's event (form: event, version, comment).
func (s *Server) workAction(w http.ResponseWriter, r *http.Request) {
	p, item, ok := s.loadWorkItem(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	version, _ := strconv.Atoi(r.PostFormValue("version"))
	comment := strings.TrimSpace(strings.ReplaceAll(r.PostFormValue("comment"), "\r\n", "\n"))
	err := s.opts.Work.Apply(r.Context(), p.ID, item.ID, r.PostFormValue("event"), s.who(r.Context()).ID, comment, version)
	if r.PostFormValue("back") == "workflows" {
		switch {
		case errors.Is(err, store.ErrWorkItemStale):
			s.renderWorkflows(w, r, p, "“"+item.Title+"” changed meanwhile (someone else may have acted on it); nothing was done. Check its current state below.", http.StatusConflict)
		case isUserError(err):
			s.renderWorkflows(w, r, p, "“"+item.Title+"”: "+err.Error(), http.StatusUnprocessableEntity)
		case err != nil:
			s.fail(w, err)
		default:
			http.Redirect(w, r, workflowsURL(p.ID)+"#approvals", http.StatusSeeOther)
		}
		return
	}
	if isUserError(err) {
		code := http.StatusUnprocessableEntity
		if errors.Is(err, store.ErrWorkItemStale) {
			code = http.StatusConflict
		}
		s.renderWorkItem(w, r, p, item, err.Error(), code)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, workItemURL(p.ID, item.ID), http.StatusSeeOther)
}
