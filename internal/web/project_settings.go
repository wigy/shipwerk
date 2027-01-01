package web

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/wigy/shipwerk/internal/checkout"
	"github.com/wigy/shipwerk/internal/github"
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
	cps, err := s.store.ProjectCheckpoints(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	maxJobs, err := s.store.MaxJobs(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	var requests *store.RequestSettings
	if set, err := s.store.ProjectRequestSettings(r.Context(), p.ID); err == nil {
		requests = &set
	} else if !errors.Is(err, store.ErrNotFound) {
		s.fail(w, err)
		return
	}
	code := http.StatusOK
	if addErr != "" || deployErr != "" {
		code = http.StatusUnprocessableEntity
	}
	s.renderStatus(w, code, "project_settings", map[string]any{
		"Project": p, "Repos": s.repoViews(repos), "Draft": draft, "AddError": addErr,
		"Checkpoints": groupProjectCheckpoints(cps), "Envs": envs, "Deployments": deployments,
		"CanDeploy": s.opts.Deployer != nil, "MaxJobs": maxJobs, "MaxJobsLimit": store.MaxJobsLimit, "MaxWaitingJobs": max(store.MaxWaitingJobs, maxJobs), "Requests": requests,
	})
}

// saveMaxJobs sets the project's Jobs at a time (autosaved form: max_jobs).
func (s *Server) saveMaxJobs(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	n, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("max_jobs")))
	if err != nil {
		http.Error(w, "jobs at a time must be a number", http.StatusUnprocessableEntity)
		return
	}
	var invalid store.ValidationError
	if err := s.store.SetMaxJobs(r.Context(), p.ID, n); errors.As(err, &invalid) {
		http.Error(w, invalid.Error(), http.StatusUnprocessableEntity)
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	if s.opts.Orchestrator != nil {
		s.opts.Orchestrator.Dispatch(context.Background()) // more room may start specs now
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte("Saved"))
}

type repoView struct {
	store.Repository
	Checkout string // checkout.OK, Cloning, Failed or Missing
	// CanCreate: the clone found no repository on GitHub (or creating it
	// failed), and a person may create it.
	CanCreate bool
	// CreateFailed: CheckoutError is why creating the repository failed.
	CreateFailed bool
}

func (s *Server) repoViews(repos []store.Repository) []repoView {
	views := make([]repoView, len(repos))
	for i, r := range repos {
		v := repoView{Repository: r, Checkout: s.checkouts.State(r)}
		if _, onGitHub := github.ParseRepo(r.URL); onGitHub && s.opts.Repos != nil && v.Checkout == checkout.Failed {
			e := strings.ToLower(r.CheckoutError)
			v.CreateFailed = strings.HasPrefix(r.CheckoutError, createFailed)
			v.CanCreate = v.CreateFailed || strings.Contains(e, "not found")
		}
		views[i] = v
	}
	return views
}

// RepoCreator creates repositories on GitHub (github.CLI).
type RepoCreator interface {
	CreateRepo(ctx context.Context, r github.Repo, private bool) error
}

// createFailed starts the checkout error recorded when creating the
// repository failed, so the card still offers to create it.
const createFailed = "Creating the repository on GitHub failed: "

// createRepository creates a repository the clone didn't find, private or
// public as the person chose, and clones it.
func (s *Server) createRepository(w http.ResponseWriter, r *http.Request) {
	p, repo, ok := s.loadRepository(w, r)
	if !ok {
		return
	}
	gr, onGitHub := github.ParseRepo(repo.URL)
	if s.opts.Repos == nil || !onGitHub {
		http.Error(w, "Only repositories on github.com can be created here.", http.StatusUnprocessableEntity)
		return
	}
	var private bool
	switch r.PostFormValue("visibility") {
	case "private":
		private = true
	case "public":
	default:
		http.Error(w, "Choose private or public.", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	if err := s.opts.Repos.CreateRepo(ctx, gr, private); err != nil {
		if serr := s.store.SetCheckout(ctx, repo.ID, repo.LocalPath, createFailed+github.Redact(err.Error())); serr != nil {
			s.fail(w, serr)
			return
		}
	} else {
		s.checkouts.Start(p.ID, repo.ID)
	}
	s.backToRepositories(w, r, p)
}

// backToRepositories returns to the page the repository's card was on: the
// wizard's repository step or the project settings.
func (s *Server) backToRepositories(w http.ResponseWriter, r *http.Request, p store.Project) {
	setup := setupURL(p.ID, "repository")
	if ref, err := url.Parse(r.Referer()); fromSetup(r) || (err == nil && ref.Path == setup) {
		http.Redirect(w, r, setup, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, projectSettingsURL(p.ID)+"#repositories", http.StatusSeeOther)
}

// repositoryCheckout is the live part of a repository's card: how its
// checkout is.
func (s *Server) repositoryCheckout(w http.ResponseWriter, r *http.Request) {
	_, repo, ok := s.loadRepository(w, r)
	if !ok {
		return
	}
	var buf bytes.Buffer
	if err := s.tmpl["project_settings"].ExecuteTemplate(&buf, "checkout", s.repoViews([]store.Repository{repo})[0]); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	buf.WriteTo(w)
}

// cloneRepository tries to clone a repository again.
func (s *Server) cloneRepository(w http.ResponseWriter, r *http.Request) {
	p, repo, ok := s.loadRepository(w, r)
	if !ok {
		return
	}
	s.checkouts.Start(p.ID, repo.ID)
	s.backToRepositories(w, r, p)
}

func repoFromForm(r *http.Request) store.Repository {
	return store.Repository{
		Name:          r.PostFormValue("name"),
		URL:           r.PostFormValue("url"),
		DefaultBranch: r.PostFormValue("default_branch"),
		TestCmd:       r.PostFormValue("test_cmd"),
	}
}

// checkBranch refuses a default branch the repository doesn't have. A
// repository that can't be read passes: its card then shows why cloning
// fails, and may offer to create it.
func (s *Server) checkBranch(ctx context.Context, repo store.Repository) error {
	if err := repo.Validate(); err != nil || s.checkouts == nil {
		return err
	}
	remote, err := s.checkouts.Look(ctx, repo.URL)
	if err != nil {
		return nil
	}
	return remote.Check(repo.DefaultBranch)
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
	var id int64
	err := s.checkBranch(r.Context(), repo)
	if err == nil {
		id, err = s.store.AddRepository(r.Context(), repo, s.who(r.Context()).ID)
	}
	if err != nil {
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
	s.checkouts.Start(p.ID, id)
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
	if strings.TrimSpace(upd.URL) != repo.URL || strings.TrimSpace(upd.DefaultBranch) != repo.DefaultBranch {
		if err := s.checkBranch(r.Context(), upd); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
	}
	s.checkouts.Adopt(r.Context(), repo) // to tell later that the URL changed
	if err := s.store.UpdateRepository(r.Context(), upd, s.who(r.Context()).ID); err != nil {
		if !isUserError(err) {
			s.fail(w, err)
			return
		}
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if strings.TrimSpace(upd.URL) != repo.URL {
		s.checkouts.Start(repo.ProjectID, repo.ID)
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
