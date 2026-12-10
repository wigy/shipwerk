package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"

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
	id, err := s.store.CreateJob(r.Context(), p.ID, sp.ID, repoID, s.actor.ID)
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
	cp, err := s.store.Checkpoint(ctx, "start_coding")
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
		if sp.Status != store.SpecApproved {
			continue
		}
		if jobs, err := s.store.SpecJobs(ctx, projectID, sp.ID); err != nil || len(jobs) > 0 {
			continue
		}
		_, err := s.store.CreateJob(ctx, projectID, sp.ID, repoID, s.actor.ID)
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
	s.render(w, "job", map[string]any{"Project": p, "Job": j, "SummaryHTML": s.renderHTML(j.Summary)})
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
	s.render(w, "jobs", map[string]any{"Project": p, "Jobs": jobs})
}

func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request) {
	p, j, ok := s.loadJob(w, r)
	if !ok {
		return
	}
	if s.opts.Orchestrator != nil {
		if _, err := s.opts.Orchestrator.Cancel(r.Context(), p.ID, j.ID); err != nil {
			s.fail(w, err)
			return
		}
	}
	http.Redirect(w, r, jobURL(p.ID, j.ID), http.StatusSeeOther)
}
