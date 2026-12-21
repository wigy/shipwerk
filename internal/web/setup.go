package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/wigy/shipwerk/internal/checkpoint"
	"github.com/wigy/shipwerk/internal/importer"
	"github.com/wigy/shipwerk/internal/store"
)

// The new project wizard: a name creates the project; then its repository,
// its deployment and how much people are involved, each of which can be
// skipped and changed later in the project's settings.

type setupStep struct{ Key, Name string }

// setupSteps in order; the first is the name, on /projects/new.
var setupSteps = []setupStep{
	{"name", "Name"}, {"repository", "Repository"}, {"deployment", "Deployment"}, {"involvement", "Human involvement"},
}

// importSteps import a project that has code: its name and repository on
// /projects/import, then the import agent's analysis of the code.
var importSteps = []setupStep{
	{"name", "Name and repository"}, {"analysis", "Code analysis"}, {"deployment", "Deployment"}, {"involvement", "Human involvement"},
}

func setupURL(projectID int64, step string) string {
	return fmt.Sprintf("/projects/%d/setup/%s", projectID, step)
}

// nextSetupURL follows step: the next step, or the vision after the last.
func nextSetupURL(projectID int64, steps []setupStep, step string) string {
	for i, st := range steps[:len(steps)-1] {
		if st.Key == step {
			return setupURL(projectID, steps[i+1].Key)
		}
	}
	return fmt.Sprintf("/projects/%d/docs/vision", projectID)
}

// wizardSteps are the steps of the project's wizard: the import's when the
// project was imported (the import agent has run on it).
func (s *Server) wizardSteps(ctx context.Context, projectID int64) ([]setupStep, error) {
	runs, err := s.store.AgentRuns(ctx, projectID, importer.AgentKey, 1)
	if err != nil || len(runs) == 0 {
		return setupSteps, err
	}
	return importSteps, nil
}

func (s *Server) newProjectPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, "setup", map[string]any{"Step": "name", "Steps": setupSteps})
}

// createProject adds a project with an empty vision and continues the
// wizard.
func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	name, desc := r.FormValue("name"), r.FormValue("description")
	id, err := s.store.CreateProject(r.Context(), name, desc, s.who(r.Context()).ID)
	var invalid store.ValidationError
	if errors.As(err, &invalid) {
		s.renderStatus(w, http.StatusUnprocessableEntity, "setup", map[string]any{"Step": "name", "Steps": setupSteps,
			"Error": string(invalid), "Name": name, "Description": desc})
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, setupURL(id, "repository"), http.StatusSeeOther)
}

// openSetup returns to the project's wizard, at the step after its name.
func (s *Server) openSetup(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	steps, err := s.wizardSteps(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, nextSetupURL(p.ID, steps, "name"), http.StatusSeeOther)
}

func (s *Server) setupPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	switch step := r.PathValue("step"); step {
	case "repository", "deployment", "involvement", "analysis":
		s.renderSetup(w, r, p, step, http.StatusOK, nil)
	default:
		http.NotFound(w, r)
	}
}

// renderSetup shows a step; extra refills a refused form.
func (s *Server) renderSetup(w http.ResponseWriter, r *http.Request, p store.Project, step string, code int, extra map[string]any) {
	ctx := r.Context()
	repos, err := s.store.Repositories(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	steps := importSteps
	if step != "analysis" {
		if steps, err = s.wizardSteps(ctx, p.ID); err != nil {
			s.fail(w, err)
			return
		}
	}
	data := map[string]any{"Project": p, "Step": step, "Steps": steps, "Repos": s.repoViews(repos),
		"Next": nextSetupURL(p.ID, steps, step), "CanDeploy": s.opts.Deployer != nil, "Wizard": true,
		"Draft": store.Repository{DefaultBranch: "main"}}
	switch step {
	case "analysis":
		a, err := s.analysis(ctx, p.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		data["Analysis"] = a
	case "deployment":
		var draft *store.DeployTarget
		msg, _ := extra["DeployError"].(string)
		if t, ok := extra["DeployDraft"].(store.DeployTarget); ok {
			draft = &t
		}
		envs, err := s.deployViews(r, p.ID, draft, msg)
		if err != nil {
			s.fail(w, err)
			return
		}
		data["Envs"] = envs
	case "involvement":
		preset, err := s.store.ProjectPreset(ctx, p.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		data["Presets"], data["Preset"] = checkpoint.Presets, preset
		tests, err := s.store.ProjectCheckpoint(ctx, p.ID, "automated_tests")
		if err != nil {
			s.fail(w, err)
			return
		}
		data["TestLevels"], data["TestLevel"], data["TestHints"] = tests.Modes(), tests.Mode, testHints
	}
	for k, v := range extra {
		data[k] = v
	}
	s.renderStatus(w, code, "setup", data)
}

// saveInvolvement applies the chosen preset and finishes the wizard.
func (s *Server) saveInvolvement(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	preset, tests := r.FormValue("preset"), r.FormValue("tests")
	var err error
	if c, _ := checkpoint.ByKey("automated_tests"); !c.Allows(tests) {
		err = store.ValidationError("choose a level of automated tests")
	} else if preset == "autonomous" && tests == checkpoint.TestsNone {
		err = store.ValidationError("Autonomous merges changes no person has checked: choose unit tests or more.")
	}
	if err == nil {
		err = s.store.ApplyCheckpointPreset(r.Context(), p.ID, preset, s.who(r.Context()).ID)
	}
	if err == nil {
		err = s.store.SetProjectCheckpoint(r.Context(), p.ID, "automated_tests", tests, s.who(r.Context()).ID)
	}
	if isUserError(err) {
		s.renderSetup(w, r, p, "involvement", http.StatusUnprocessableEntity, map[string]any{"Error": err.Error()})
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	steps, err := s.wizardSteps(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, nextSetupURL(p.ID, steps, "involvement"), http.StatusSeeOther)
}

// testHints explain the automated test levels in the wizard.
var testHints = map[string]string{
	checkpoint.TestsNone:        "None required; the test command doesn't run. For prototypes and throwaway tools.",
	checkpoint.TestsUnit:        "Every change brings unit tests for its logic, and the suite must pass. For most projects.",
	checkpoint.TestsIntegration: "Also tests across real components: database, HTTP handlers, files. For services, and for changes merged without a person.",
}

// fromSetup tells whether a settings form was posted by the wizard.
func fromSetup(r *http.Request) bool { return r.PostFormValue("back") == "setup" }
