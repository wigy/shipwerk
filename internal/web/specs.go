package web

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/wigy/shipwerk/internal/specwriter"
	"github.com/wigy/shipwerk/internal/store"
)

func specsURL(projectID int64) string {
	return "/projects/" + strconv.FormatInt(projectID, 10) + "/specs"
}

// implementModule starts the spec writer on one module in the background.
func (s *Server) implementModule(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	id, err := strconv.ParseInt(r.PathValue("module"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	mods, err := s.store.Modules(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	var m store.Module
	for _, x := range mods {
		if x.ID == id {
			m = x
		}
	}
	if m.ID == 0 {
		http.NotFound(w, r)
		return
	}
	back := planningURL(p.ID) + "#m-" + m.Key

	agent, err := s.store.Agent(ctx, specwriter.AgentKey)
	if err != nil {
		s.fail(w, err)
		return
	}
	client, err := s.client(agent.Provider)
	if err != nil {
		s.renderPlanning(w, r, p, "Spec writer provider: "+err.Error())
		return
	}
	in := specwriter.Input{Module: m, Modules: mods}
	if c, err := s.store.ContextByName(ctx, "vision"); err == nil {
		if d, err := s.store.Document(ctx, p.ID, c); err == nil {
			in.Vision = d.BodyMD
		}
	}
	if in.Relations, err = s.store.Relations(ctx, p.ID); err == nil {
		if in.Decisions, err = s.store.Items(ctx, store.Decisions, p.ID); err == nil {
			if in.Milestones, err = s.store.Items(ctx, store.Milestones, p.ID); err == nil {
				if in.Repositories, err = s.store.Repositories(ctx, p.ID); err == nil {
					in.ExistingSpecs, err = s.store.ModuleSpecs(ctx, p.ID, m.Key)
				}
			}
		}
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	prompt := specwriter.Prompt(in)
	runID, err := s.store.StartRun(ctx, p.ID, agent, m.ID, s.actor.ID, prompt)
	if errors.Is(err, store.ErrRunActive) {
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	var busy store.AgentBusyError
	if errors.As(err, &busy) {
		s.renderPlanning(w, r, p, busy.Error())
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
		defer cancel()
		if err := specwriter.Run(ctx, s.store, client, agent, p.ID, runID, m, prompt); err != nil {
			log.Printf("spec run %d (project %d, module %s): %v", runID, p.ID, m.Key, err)
			return
		}
		s.autoStart(ctx, p.ID, m.Key) // specs may have been approved automatically
	}()
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// specsPage lists the project's specs, waiting for approval first.
func (s *Server) specsPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	specs, err := s.store.Specs(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	groups := map[string][]store.Spec{}
	for _, sp := range specs {
		groups[sp.Status] = append(groups[sp.Status], sp)
	}
	type group struct {
		Status string
		Specs  []store.Spec
	}
	var gs []group
	for _, st := range store.SpecStatuses {
		gs = append(gs, group{st, groups[st]})
	}
	s.render(w, "specs", map[string]any{"Project": p, "Groups": gs})
}

func (s *Server) loadSpec(w http.ResponseWriter, r *http.Request) (store.Project, store.Spec, bool) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return p, store.Spec{}, false
	}
	id, err := strconv.ParseInt(r.PathValue("spec"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return p, store.Spec{}, false
	}
	sp, err := s.store.Spec(r.Context(), p.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return p, sp, false
	}
	if err != nil {
		s.fail(w, err)
		return p, sp, false
	}
	return p, sp, true
}

func (s *Server) specPage(w http.ResponseWriter, r *http.Request) {
	p, sp, ok := s.loadSpec(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	jobs, err := s.store.SpecJobs(ctx, p.ID, sp.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	// Another spec of the same module may be the module's active job.
	var moduleJob store.Job
	all, err := s.store.Jobs(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, j := range all {
		if j.ModuleKey == sp.ModuleKey && j.Active() {
			moduleJob = j
		}
	}
	repos, err := s.store.Repositories(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	var usable []store.Repository
	for _, repo := range repos {
		if repo.LocalPath != "" {
			usable = append(usable, repo)
		}
	}
	startCoding, err := s.store.Checkpoint(ctx, "start_coding")
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "spec", map[string]any{"Project": p, "Spec": sp, "HTML": s.renderHTML(sp.BodyMD),
		"Jobs": jobs, "ModuleJob": moduleJob, "Repos": usable, "AutoStart": startCoding.IsAuto(),
		"CanStart": s.opts.Orchestrator != nil})
}

// decideSpec approves or rejects a spec (form: decision, note), then returns
// to the spec list.
func (s *Server) decideSpec(w http.ResponseWriter, r *http.Request) {
	p, sp, ok := s.loadSpec(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	note := strings.TrimSpace(strings.ReplaceAll(r.PostFormValue("note"), "\r\n", "\n"))
	err := s.store.DecideSpec(r.Context(), p.ID, sp.ID, r.PostFormValue("decision"), note, s.actor.ID)
	if isUserError(err) {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if r.PostFormValue("decision") == store.SpecApproved {
		s.autoStart(r.Context(), p.ID, sp.ModuleKey)
	}
	http.Redirect(w, r, specsURL(p.ID), http.StatusSeeOther)
}
