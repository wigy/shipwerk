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
	if repo, err := s.store.Repository(r.Context(), p.ID, repoID); err == nil && repo.LocalPath == "" {
		http.Error(w, "repository "+repo.Name+" has no agent checkout; set one in the project settings", http.StatusUnprocessableEntity)
		return
	}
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
// checkpoint is automatic, the module has no active job and the project has
// an agent checkout. It uses the first repository with one.
func (s *Server) autoStart(ctx context.Context, projectID int64, moduleKey string) {
	if s.opts.Orchestrator == nil {
		return
	}
	cp, err := s.store.ProjectCheckpoint(ctx, projectID, "start_coding")
	if err != nil || !cp.IsAuto() {
		return
	}
	repos, err := s.store.Repositories(ctx, projectID)
	if err != nil {
		return
	}
	var repoID int64
	for _, r := range repos {
		if r.LocalPath != "" {
			repoID = r.ID
			break
		}
	}
	specs, err := s.store.ModuleSpecs(ctx, projectID, moduleKey)
	if err != nil || repoID == 0 {
		return
	}
	for _, sp := range specs {
		if sp.Status != store.SpecApproved || sp.Implemented() {
			continue
		}
		if jobs, err := s.store.SpecJobs(ctx, projectID, sp.ID); err != nil || len(jobs) > 0 {
			continue
		}
		_, err := s.store.CreateJob(ctx, projectID, sp.ID, repoID, s.who(ctx).ID)
		if err != nil && !errors.Is(err, store.ErrModuleBusy) {
			log.Printf("auto start (project %d, spec %d): %v", projectID, sp.ID, err)
		}
		break
	}
	s.opts.Orchestrator.Dispatch(ctx)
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
	hasReview := false
	for _, rv := range reviews {
		hasReview = hasReview || rv.Head == j.HeadCommit
	}
	actions := map[string]bool{}
	for _, a := range orchestrator.Actions(j, hasReview) {
		actions[a] = true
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
		"Events": events, "Reviews": reviews, "Feedback": feedback, "Actions": actions, "Stages": stages,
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
	http.Redirect(w, r, jobURL(p.ID, j.ID), http.StatusSeeOther)
}
