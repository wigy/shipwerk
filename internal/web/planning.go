package web

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/manifest"
	"github.com/wigy/shipwerk/internal/planner"
	"github.com/wigy/shipwerk/internal/specwriter"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/telemetry"
	"github.com/wigy/shipwerk/internal/visionfile"
)

// runTimeout bounds one background planning run, retries included.
const runTimeout = 20 * time.Minute

type moduleView struct {
	store.Module
	HTML       template.HTML
	Specs      []store.Spec
	Specifying bool // the spec writer is working on this module
	Queued     bool // Make Specs for All queued it
	Button     specsButton
}

// moduleViews is the plan's modules with their specs and whether the spec
// writer works on them or has them queued.
func (s *Server) moduleViews(ctx context.Context, projectID int64) ([]moduleView, error) {
	mods, err := s.store.Modules(ctx, projectID)
	if err != nil {
		return nil, err
	}
	active, err := s.store.ActiveRuns(ctx, projectID)
	if err != nil {
		return nil, err
	}
	specifying := map[int64]bool{}
	for _, run := range active {
		if run.AgentKey == specwriter.AgentKey {
			specifying[run.ModuleID] = true
		}
	}
	queued := s.specQueue.Queued(projectID)
	answered, err := s.store.ModulesWithNewAnswers(ctx, projectID, specwriter.AgentKey)
	if err != nil {
		return nil, err
	}
	views := make([]moduleView, len(mods))
	for i, m := range mods {
		specs, err := s.store.ModuleSpecs(ctx, projectID, m.Key)
		if err != nil {
			return nil, err
		}
		views[i] = moduleView{Module: m, HTML: s.renderHTML(m.BodyMD), Specs: specs, Specifying: specifying[m.ID],
			Queued: !specifying[m.ID] && slices.Contains(queued, m.ID)}
		views[i].Button = makeSpecs(specs, answered[m.Key], views[i].Specifying, views[i].Queued)
	}
	return views, nil
}

func (s *Server) planning(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	s.renderPlanning(w, r, p, "")
}

func (s *Server) renderPlanning(w http.ResponseWriter, r *http.Request, p store.Project, errMsg string) {
	ctx := r.Context()
	mods, err := s.store.Modules(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	rels, err := s.store.Relations(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	qs, err := s.store.Questions(ctx, p.ID, store.TopicPlanning)
	if err != nil {
		s.fail(w, err)
		return
	}
	runs, err := s.store.Runs(ctx, p.ID, 10)
	if err != nil {
		s.fail(w, err)
		return
	}
	agent, err := s.store.Agent(ctx, planner.AgentKey)
	if err != nil {
		s.fail(w, err)
		return
	}
	active, err := s.store.ActiveRuns(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	planning := false
	for _, run := range active {
		if run.AgentKey == planner.AgentKey {
			planning = true
		}
	}
	views, err := s.moduleViews(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	needing := 0
	for _, m := range views {
		if needsSpecs(m) {
			needing++
		}
	}
	queued := len(s.specQueue.Queued(p.ID))
	plan, err := s.planButton(ctx, p, agent, len(mods) > 0, active)
	if err != nil {
		s.fail(w, err)
		return
	}
	open, _ := splitQuestions(qs)
	s.render(w, "planning", map[string]any{
		"Project":  p,
		"Agent":    agent,
		"Diagram":  layoutDiagram(mods, rels),
		"Modules":  views,
		"Open":     len(open),
		"Asked":    len(qs),
		"Runs":     runs,
		"Running":  planning,
		"Plan":     plan,
		"Needing":  needing,
		"Queued":   queued,
		"Active":   len(active) > 0 || queued > 0 || s.isPublishing(p.ID),
		"Error":    errMsg,
		"Statuses": store.ModuleStatuses,
	})
}

// planningQuestions lists the planner's questions on a page of their own.
func (s *Server) planningQuestions(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	qs, err := s.store.Questions(r.Context(), p.ID, store.TopicPlanning)
	if err != nil {
		s.fail(w, err)
		return
	}
	open, answered := splitQuestions(qs)
	s.render(w, "planning_questions", map[string]any{"Project": p, "Open": open, "Answered": answered})
}

// splitQuestions separates unanswered questions from answered ones, newest
// first within each group.
func splitQuestions(qs []store.Question) (open, answered []store.Question) {
	for i := len(qs) - 1; i >= 0; i-- {
		if strings.TrimSpace(qs[i].Answer) == "" {
			open = append(open, qs[i])
		} else {
			answered = append(answered, qs[i])
		}
	}
	return open, answered
}

// startPlanning records a run and executes it in the background.
func (s *Server) startPlanning(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	c, err := s.store.ContextByName(ctx, "vision")
	if err != nil {
		s.fail(w, err)
		return
	}
	vision, err := s.store.Document(ctx, p.ID, c)
	if errors.Is(err, store.ErrNotFound) || (err == nil && strings.TrimSpace(vision.BodyMD) == "") {
		s.renderPlanning(w, r, p, "Write the project's vision first: planning starts from it.")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	agent, err := s.store.Agent(ctx, planner.AgentKey)
	if err != nil {
		s.fail(w, err)
		return
	}
	client, err := s.client(agent.Provider)
	if err != nil {
		s.renderPlanning(w, r, p, "Agent provider: "+err.Error())
		return
	}
	mods, err := s.store.Modules(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	rels, err := s.store.Relations(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	qs, err := s.store.Questions(ctx, p.ID, store.TopicPlanning)
	if err != nil {
		s.fail(w, err)
		return
	}
	others, err := s.store.OtherAnswers(ctx, p.ID, "", "")
	if err != nil {
		s.fail(w, err)
		return
	}
	decisions, err := s.store.Items(ctx, store.Decisions, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	milestones, err := s.store.Items(ctx, store.Milestones, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	brief, err := s.opts.Telemetry.Brief(r.Context(), p.ID, telemetry.BriefOptions{})
	if err != nil {
		log.Printf("telemetry brief for project %d: %v", p.ID, err) // planning goes on without it
	}
	prompt := planner.Prompt(planner.Input{Vision: vision.BodyMD, Decisions: decisions,
		Milestones: milestones, Modules: mods, Relations: rels, Questions: qs, OtherAnswers: others, Telemetry: brief, NeedsIcon: p.Icon == ""})
	run, err := s.opts.Runs.Begin(context.Background(), p.ID, agent, 0, s.who(r.Context()).ID, prompt)
	if errors.Is(err, store.ErrRunActive) {
		http.Redirect(w, r, planningURL(p.ID), http.StatusSeeOther)
		return
	}
	if msg, ok := runRefusal(err); ok {
		s.renderPlanning(w, r, p, msg)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.publishing.Store(run.ID, p.ID)
	go func() {
		defer func() {
			s.publishing.Delete(run.ID)
			s.store.Touch() // open planning pages show that it ended
		}()
		defer run.End()
		ctx, cancel := context.WithTimeout(run.Context, runTimeout)
		defer cancel()
		if err := planner.Run(ctx, s.store, client, agent, p.ID, run.ID, prompt); err != nil {
			logRunError("planning", run.ID, p.ID, err)
			return
		}
		s.publishVision(context.WithoutCancel(ctx), p.ID, run.ID, vision.BodyMD)
	}()
	http.Redirect(w, r, planningURL(p.ID), http.StatusSeeOther)
}

// publishVision commits the vision a finished planning run was made from to
// the project's repository as VISION.md, with the project's shipwerk.yml, and
// pushes it, cloning the
// repository first if needed. The outcome is noted on the
// run; a failure doesn't affect the plan.
func (s *Server) publishVision(ctx context.Context, projectID, runID int64, vision string) {
	repos, err := s.store.Repositories(ctx, projectID)
	note := ""
	if err == nil && len(repos) > 0 {
		var repo store.Repository
		if repo, err = s.checkouts.Ensure(ctx, projectID, repos[0].ID); err == nil {
			var meta manifest.Meta
			if meta, err = s.projectMeta(ctx, projectID, repo); err == nil {
				note, err = visionfile.Publish(ctx, repo, vision, meta)
			}
		}
	}
	if err != nil {
		log.Printf("project %d: %s after planning run %d: %v", projectID, visionfile.Name, runID, err)
		note = visionfile.Name + " wasn't updated in the repository: " + err.Error()
	}
	if note == "" {
		return
	}
	if err := s.store.SetRunNote(ctx, runID, note); err != nil {
		log.Printf("planning run %d: %v", runID, err)
	}
}

// projectMeta is what the project's manifest tells about it.
func (s *Server) projectMeta(ctx context.Context, projectID int64, repo store.Repository) (manifest.Meta, error) {
	p, err := s.store.Project(ctx, projectID)
	if err != nil {
		return manifest.Meta{}, err
	}
	rs, err := s.store.ProjectReleaseSettings(ctx, projectID)
	return manifest.Meta{Name: p.Name, Description: p.Description, Icon: p.Icon, TestCmd: repo.TestCmd, Changelog: rs.Changelog}, err
}

// isPublishing reports whether a planning run of the project hasn't
// finished its work, its vision's push included.
func (s *Server) isPublishing(projectID int64) bool {
	found := false
	s.publishing.Range(func(_, p any) bool {
		found = p == projectID
		return !found
	})
	return found
}

// planningStatus lets the page poll until no agent run of the project is
// in progress and the vision is pushed.
func (s *Server) planningStatus(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	active, err := s.store.ActiveRuns(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(struct {
		Running bool `json:"running"`
		Active  int  `json:"active"`
	}{len(active) > 0 || s.isPublishing(p.ID), len(active)})
}

// answerQuestion autosaves an answer (raw text body).
func (s *Server) answerQuestion(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	qid, err := strconv.ParseInt(r.PathValue("qid"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	answer := strings.TrimSpace(strings.ReplaceAll(string(body), "\r\n", "\n"))
	err = s.store.AnswerQuestion(r.Context(), p.ID, qid, answer, s.who(r.Context()).ID)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// runRefusal turns the reasons a run may not start into a message for the
// user.
func runRefusal(err error) (string, bool) {
	var busy store.AgentBusyError
	var stopped store.AgentStoppedError
	switch {
	case errors.As(err, &busy):
		return busy.Error(), true
	case errors.As(err, &stopped):
		return stopped.Error(), true
	case errors.Is(err, store.ErrProjectStopped):
		return err.Error(), true
	}
	return "", false
}

// logRunError logs a failed background run, unless it was stopped on purpose.
func logRunError(what string, runID, projectID int64, err error) {
	if errors.Is(err, store.ErrRunEnded) || errors.Is(err, context.Canceled) {
		log.Printf("%s run %d (project %d) was stopped", what, runID, projectID)
		return
	}
	log.Printf("%s run %d (project %d): %v", what, runID, projectID, err)
}

func planningURL(projectID int64) string {
	return "/projects/" + strconv.FormatInt(projectID, 10) + "/planning"
}

// saveModuleStatus autosaves the status select of a module's detail panel.
func (s *Server) saveModuleStatus(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("module"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	err = s.store.SetModuleStatus(r.Context(), p.ID, id, r.PostFormValue("status"), s.who(r.Context()).ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
	case isUserError(err):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	case err != nil:
		s.fail(w, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
