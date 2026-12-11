package web

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/wigy/shipwerk/internal/store"
)

// Project settings: the project's Git repositories and its own checkpoint
// modes (overrides of the global ones).

func projectSettingsURL(projectID int64) string {
	return "/projects/" + strconv.FormatInt(projectID, 10) + "/settings"
}

func (s *Server) projectSettings(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	s.renderProjectSettings(w, r, p, store.Repository{DefaultBranch: "main"}, "")
}

// renderProjectSettings shows the page; draft refills the "add" form after a
// rejected submission.
func (s *Server) renderProjectSettings(w http.ResponseWriter, r *http.Request, p store.Project, draft store.Repository, addErr string) {
	s.renderProjectSettingsWith(w, r, p, draft, addErr, nil, "")
}

// renderProjectSettingsWith also refills a deployment form refused with
// deployErr.
func (s *Server) renderProjectSettingsWith(w http.ResponseWriter, r *http.Request, p store.Project, draft store.Repository, addErr string,
	deployDraft *store.DeployTarget, deployErr string) {
	repos, err := s.store.Repositories(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	envs, err := s.deployViews(r, p.ID, deployDraft, deployErr)
	if err != nil {
		s.fail(w, err)
		return
	}
	deployments, err := s.store.Deployments(r.Context(), p.ID, 10)
	if err != nil {
		s.fail(w, err)
		return
	}
	views := make([]repoView, len(repos))
	for i, repo := range repos {
		views[i] = repoView{Repository: repo, Checkout: checkoutState(repo.LocalPath)}
	}
	cps, err := s.store.ProjectCheckpoints(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	code := http.StatusOK
	if addErr != "" || deployErr != "" {
		code = http.StatusUnprocessableEntity
	}
	s.renderStatus(w, code, "project_settings", map[string]any{
		"Project": p, "Repos": views, "Draft": draft, "AddError": addErr,
		"Checkpoints": groupProjectCheckpoints(cps), "Envs": envs, "Deployments": deployments,
		"CanDeploy": s.opts.Deployer != nil,
	})
}

type repoView struct {
	store.Repository
	Checkout string // "", "ok", "missing" or "not-git"
}

// checkoutState tells whether a repository's checkout directory exists and is
// a Git working tree (.git is a directory, or a file for linked worktrees).
func checkoutState(path string) string {
	if path == "" {
		return ""
	}
	if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
		return "missing"
	}
	if _, err := os.Stat(filepath.Join(path, ".git")); err != nil {
		return "not-git"
	}
	return "ok"
}

func repoFromForm(r *http.Request) store.Repository {
	return store.Repository{
		Name:          r.PostFormValue("name"),
		URL:           r.PostFormValue("url"),
		DefaultBranch: r.PostFormValue("default_branch"),
		LocalPath:     r.PostFormValue("local_path"),
		TestCmd:       r.PostFormValue("test_cmd"),
	}
}

func (s *Server) addRepository(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	repo := repoFromForm(r)
	repo.ProjectID = p.ID
	if _, err := s.store.AddRepository(r.Context(), repo, s.who(r.Context()).ID); err != nil {
		if !isUserError(err) {
			s.fail(w, err)
			return
		}
		if fromSetup(r) {
			s.renderSetup(w, r, p, "repository", http.StatusUnprocessableEntity, map[string]any{"Draft": repo, "AddError": err.Error()})
			return
		}
		s.renderProjectSettings(w, r, p, repo, err.Error())
		return
	}
	if fromSetup(r) {
		http.Redirect(w, r, setupURL(p.ID, "repository"), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, projectSettingsURL(p.ID)+"#repositories", http.StatusSeeOther)
}

func (s *Server) loadRepository(w http.ResponseWriter, r *http.Request) (store.Project, store.Repository, bool) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return p, store.Repository{}, false
	}
	id, err := strconv.ParseInt(r.PathValue("repo"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return p, store.Repository{}, false
	}
	repo, err := s.store.Repository(r.Context(), p.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return p, repo, false
	}
	if err != nil {
		s.fail(w, err)
		return p, repo, false
	}
	return p, repo, true
}

// saveRepository autosaves one repository's form. Validation problems are
// answered with 422 and a message the page shows next to the form.
func (s *Server) saveRepository(w http.ResponseWriter, r *http.Request) {
	_, repo, ok := s.loadRepository(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	upd := repoFromForm(r)
	upd.ID, upd.ProjectID = repo.ID, repo.ProjectID
	if err := s.store.UpdateRepository(r.Context(), upd, s.who(r.Context()).ID); err != nil {
		if !isUserError(err) {
			s.fail(w, err)
			return
		}
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteRepository(w http.ResponseWriter, r *http.Request) {
	p, repo, ok := s.loadRepository(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteRepository(r.Context(), p.ID, repo.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, projectSettingsURL(p.ID)+"#repositories", http.StatusSeeOther)
}

// isUserError reports whether err is a validation problem to show the user
// rather than an internal failure.
func isUserError(err error) bool {
	var v store.ValidationError
	return errors.As(err, &v) || errors.Is(err, store.ErrDuplicateName)
}
