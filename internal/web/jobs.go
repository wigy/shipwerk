package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/store"
)

func jobURL(projectID, jobID int64) string {
	return fmt.Sprintf("/projects/%d/jobs/%d", projectID, jobID)
}

// startJob queues a coding job for an approved spec (form: repository) and
// lets the orchestrator start it when the coding agent has a free slot.
func (s *Server) startJob(w http.ResponseWriter, r *http.Request) {
	p, sp, ok := s.loadSpec(w, r)
	if !ok {
		return
	}
	if s.opts.Orchestrator == nil {
		http.Error(w, "jobs are not enabled on this server", http.StatusServiceUnavailable)
		return
	}
	repoID, _ := strconv.ParseInt(r.PostFormValue("repository"), 10, 64)
	id, err := s.store.CreateJob(r.Context(), p.ID, sp.ID, repoID, s.who(r.Context()).ID)
	if isUserError(err) {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.opts.Orchestrator.Dispatch(context.Background())
	http.Redirect(w, r, jobURL(p.ID, id), http.StatusSeeOther)
}

// autoStart queues the next approved spec of a module when the start_coding
// checkpoint is automatic, no job holds the module and the project has a
// repository. It uses the first one. Later specs of the module are started
// by the orchestrator, after each merge.
func (s *Server) autoStart(ctx context.Context, projectID int64, moduleKey string) {
	if s.opts.Orchestrator == nil {
		return
	}
	cp, err := s.store.ProjectCheckpoint(ctx, projectID, "start_coding")
	if err != nil || !cp.IsAuto() {
		return
	}
	repos, err := s.store.Repositories(ctx, projectID)
	if err != nil || len(repos) == 0 {
		return
	}
	sp, err := s.store.NextSpec(ctx, projectID, moduleKey)
	if err == nil {
		_, err = s.store.CreateJob(ctx, projectID, sp.ID, repos[0].ID, s.who(ctx).ID)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) && !errors.Is(err, store.ErrModuleBusy) {
		log.Printf("auto start (project %d, module %s): %v", projectID, moduleKey, err)
	}
	s.opts.Orchestrator.Dispatch(ctx)
}

// inLine tells which of a module's specs wait for their turn to start on
// their own, and what they wait for.
func (s *Server) inLine(ctx context.Context, projectID int64, specs []store.Spec) (map[int64]string, error) {
	if s.opts.Orchestrator == nil {
		return nil, nil
	}
	cp, err := s.store.ProjectCheckpoint(ctx, projectID, "start_coding")
	if err != nil || !cp.IsAuto() {
		return nil, err
	}
	mods, err := s.store.Modules(ctx, projectID)
	if err != nil {
		return nil, err
	}
	open := map[int64]bool{} // modules still being built
	for _, m := range mods {
		open[m.ID] = m.Status != "complete"
	}
	out := map[int64]string{}
	for _, sp := range specs {
		if sp.Status != store.SpecApproved || sp.Implemented() || sp.WorkItemID != 0 || !open[sp.ModuleID] && !store.IsCronKey(sp.ModuleKey) {
			continue
		}
		if jobs, err := s.store.SpecJobs(ctx, projectID, sp.ID); err != nil {
			return nil, err
		} else if len(jobs) > 0 {
			continue
		}
		j, err := s.store.HoldingJob(ctx, projectID, sp.ModuleKey)
		switch {
		case errors.Is(err, store.ErrNotFound): // it or one before it starts now
			out[sp.ID] = "In line: starts on its own."
			if why, err := s.store.WaitsFor(ctx, sp); err != nil {
				return nil, err
			} else if why != "" {
				out[sp.ID] = "In line: " + why + " It starts on its own after that."
			}
		case err != nil:
			return nil, err
		case j.Active():
			out[sp.ID] = fmt.Sprintf("In line: starts on its own after job %d and any specs before it are merged.", j.ID)
		default:
			out[sp.ID] = fmt.Sprintf("On hold: job %d was %s, and this spec may build on it. Retry that job, or start this one yourself.", j.ID, j.Status)
			if j.Status == store.JobFailed {
				out[sp.ID] = fmt.Sprintf("On hold: job %d failed, and this spec may build on it. Retry that job, or start this one yourself.", j.ID)
			}
		}
	}
	return out, nil
}

func (s *Server) loadJob(w http.ResponseWriter, r *http.Request) (store.Project, store.Job, bool) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return p, store.Job{}, false
	}
	id, err := strconv.ParseInt(r.PathValue("job"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return p, store.Job{}, false
	}
	j, err := s.store.Job(r.Context(), p.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return p, j, false
	}
	if err != nil {
		s.fail(w, err)
		return p, j, false
	}
	return p, j, true
}

func (s *Server) jobPage(w http.ResponseWriter, r *http.Request) {
	p, j, ok := s.loadJob(w, r)
	if !ok {
		return
	}
	s.renderJob(w, r, p, j, "", http.StatusOK)
}

// stageView is one step of the job's progress bar.
type stageView struct {
	Key, Label string
	State      string // done, current, todo
}

var stageLabels = map[string]string{store.StageImplement: "Implement", store.StageTest: "Tests", store.StageReview: "Review",
	store.StagePublish: "Pull request", store.StageCI: "CI", store.StageQA: "QA", store.StageMerge: "Merge", store.StageDone: "Done"}

// jobActs is what a person can do with a job now (the template job-actions),
// on the job's own page and on the page of the work item it is for.
type jobActs struct {
	Job      store.Job
	Can      map[string]bool // orchestrator.Actions
	Reviewed bool            // a review agent has reviewed the job
	Back     string          // where the action returns to; empty for the job's page
}

func newJobActs(j store.Job, reviews []store.JobReview, back string) jobActs {
	hasReview := false
	for _, rv := range reviews {
		hasReview = hasReview || rv.Head == j.HeadCommit
	}
	a := jobActs{Job: j, Can: map[string]bool{}, Reviewed: len(reviews) > 0, Back: back}
	for _, act := range orchestrator.Actions(j, hasReview) {
		a.Can[act] = true
	}
	return a
}

// backToWork is the back value of an action on a work item's page.
const backToWork = "work/"

func (s *Server) renderJob(w http.ResponseWriter, r *http.Request, p store.Project, j store.Job, msg string, code int) {
	ctx := r.Context()
	events, err := s.store.JobEvents(ctx, j.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	reviews, err := s.store.JobReviews(ctx, j.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	feedback, err := s.store.JobFeedback(ctx, j.ID, false)
	if err != nil {
		s.fail(w, err)
		return
	}
	var stages []stageView
	state := "done"
	for _, st := range store.JobStages {
		v := stageView{Key: st, Label: stageLabels[st]}
		switch {
		case st == j.Stage && st == store.StageDone:
			v.State = "done"
		case st == j.Stage:
			v.State, state = "current", "todo"
		default:
			v.State = state
		}
		stages = append(stages, v)
	}
	// Newest reviews first.
	for i, k := 0, len(reviews)-1; i < k; i, k = i+1, k-1 {
		reviews[i], reviews[k] = reviews[k], reviews[i]
	}
	data := map[string]any{"Project": p, "Job": j, "SummaryHTML": s.renderHTML(j.Summary),
		"Events": events, "Reviews": reviews, "Feedback": feedback, "Act": newJobActs(j, reviews, ""), "Stages": stages,
		"Message": msg}
	if j.Stage == store.StageReview && j.Status == store.JobWaiting {
		// A person reviews here: show the change.
		diff, cut, err := orchestrator.Diff(ctx, j)
		if err != nil {
			log.Printf("job %d diff: %v", j.ID, err)
		}
		data["Diff"], data["DiffCut"] = diff, cut
	}
	s.renderStatus(w, code, "job", data)
}

func (s *Server) jobsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	jobs, err := s.store.Jobs(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "jobs", map[string]any{"Project": p, "Jobs": jobs, "StageLabels": stageLabels})
}

func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request) {
	p, j, ok := s.loadJob(w, r)
	if !ok {
		return
	}
	if s.opts.Orchestrator != nil {
		if _, err := s.opts.Orchestrator.Cancel(r.Context(), p.ID, j.ID, s.who(r.Context()).ID); err != nil {
			s.fail(w, err)
			return
		}
	}
	http.Redirect(w, r, jobURL(p.ID, j.ID), http.StatusSeeOther)
}

// jobAction applies a person's action to a job (form: action, note).
func (s *Server) jobAction(w http.ResponseWriter, r *http.Request) {
	p, j, ok := s.loadJob(w, r)
	if !ok {
		return
	}
	if s.opts.Orchestrator == nil {
		http.Error(w, "jobs are not enabled on this server", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	note := strings.TrimSpace(strings.ReplaceAll(r.PostFormValue("note"), "\r\n", "\n"))
	err := s.opts.Orchestrator.Act(r.Context(), p.ID, j.ID, s.who(r.Context()).ID, r.PostFormValue("action"), note)
	if isUserError(err) {
		s.renderJob(w, r, p, j, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if r.PostFormValue("back") == "board" {
		http.Redirect(w, r, fmt.Sprintf("/projects/%d", p.ID), http.StatusSeeOther)
		return
	}
	if id, ok := strings.CutPrefix(r.PostFormValue("back"), backToWork); ok && s.opts.Work != nil {
		if item, err := strconv.ParseInt(id, 10, 64); err == nil {
			s.opts.Work.Wake() // so the item soon says what its job does now
			http.Redirect(w, r, workItemURL(p.ID, item), http.StatusSeeOther)
			return
		}
	}
	http.Redirect(w, r, jobURL(p.ID, j.ID), http.StatusSeeOther)
}
