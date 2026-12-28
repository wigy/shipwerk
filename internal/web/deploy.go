package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/wigy/shipwerk/internal/store"
)

// Deployment: each project has a production target and optionally a QA
// target, edited on the project settings page; deployments are listed there
// and each has a page with its log.

// noServer is the form's "No QA server": it isn't a kind of target, but
// having none.
const noServer = "none"

// envView is one environment's section on the settings page.
type envView struct {
	Env, Label, Hint string
	Target           store.DeployTarget
	Configured       bool
	Error            string
}

func (s *Server) deployViews(r *http.Request, projectID int64, draft *store.DeployTarget, msg string) ([]envView, error) {
	targets, err := s.store.DeployTargets(r.Context(), projectID)
	if err != nil {
		return nil, err
	}
	hints := map[string]string{
		store.EnvQA:         "Manual testing happens here. Without a QA server, testing uses production.",
		store.EnvProduction: "The live server. Used for testing only when there is no QA server, and then only when a person presses Deploy.",
	}
	var out []envView
	for _, env := range store.Envs {
		t, ok := targets[env]
		v := envView{Env: env, Label: store.EnvLabel(env), Hint: hints[env], Target: t, Configured: ok}
		if !ok {
			kind := store.TargetSSH
			if env == store.EnvQA {
				kind = noServer
			}
			v.Target = store.DeployTarget{Env: env, Kind: kind, Port: 22}
		}
		if draft != nil && draft.Env == env {
			v.Target, v.Error = *draft, msg
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Server) loadEnv(w http.ResponseWriter, r *http.Request) (store.Project, string, bool) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return p, "", false
	}
	env := r.PathValue("env")
	if env != store.EnvQA && env != store.EnvProduction {
		http.NotFound(w, r)
		return p, "", false
	}
	return p, env, true
}

// saveDeployTarget saves (action=save) or removes (action=remove, or for QA
// the choice of no server) an
// environment's target.
func (s *Server) saveDeployTarget(w http.ResponseWriter, r *http.Request) {
	p, env, ok := s.loadEnv(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if r.PostFormValue("action") == "remove" || env == store.EnvQA && r.PostFormValue("kind") == noServer {
		if err := s.store.DeleteDeployTarget(r.Context(), p.ID, env); err != nil {
			s.fail(w, err)
			return
		}
		http.Redirect(w, r, deployBackURL(r, p.ID, env), http.StatusSeeOther)
		return
	}
	t := store.DeployTarget{ProjectID: p.ID, Env: env, Kind: r.PostFormValue("kind"), Host: r.PostFormValue("host"),
		Dir: r.PostFormValue("dir"), Container: r.PostFormValue("container"), RunArgs: r.PostFormValue("run_args"),
		URL: r.PostFormValue("url"), BuildCmd: r.PostFormValue("build_cmd"), StartCmd: r.PostFormValue("start_cmd"),
		RunnerAPI: r.PostFormValue("runner_api"), RunnerToken: store.RunnerToken(r.PostFormValue("runner_token")),
		Image: r.PostFormValue("image"), PreScript: r.PostFormValue("pre_script"), PostScript: r.PostFormValue("post_script")}
	t.RepositoryID, _ = strconv.ParseInt(r.PostFormValue("repository"), 10, 64)
	if port := r.PostFormValue("port"); port != "" {
		var err error
		if t.Port, err = strconv.Atoi(port); err != nil {
			t.Port = -1
		}
	}
	err := s.selfPort(t)
	if err == nil {
		err = s.checkRunner(r.Context(), t)
	}
	if err == nil {
		err = s.store.SetDeployTarget(r.Context(), t, s.who(r.Context()).ID)
	}
	if err != nil {
		if !isUserError(err) {
			s.fail(w, err)
			return
		}
		if fromSetup(r) {
			s.renderSetup(w, r, p, "deployment", http.StatusUnprocessableEntity, map[string]any{"DeployDraft": t, "DeployError": err.Error()})
			return
		}
		s.renderProjectSettingsWith(w, r, p, store.Repository{DefaultBranch: "main"}, "", &t, err.Error())
		return
	}
	http.Redirect(w, r, deployBackURL(r, p.ID, env), http.StatusSeeOther)
}

// deployBackURL is where a saved deployment form returns: the wizard or the
// settings page.
func deployBackURL(r *http.Request, projectID int64, env string) string {
	if fromSetup(r) {
		return setupURL(projectID, "deployment") + "#deploy-" + env
	}
	return projectSettingsURL(projectID) + "#deploy-" + env
}

// checkRunner tries a QA Runner's address and token before they are saved.
func (s *Server) checkRunner(ctx context.Context, t store.DeployTarget) error {
	if t.Kind != store.TargetRunner || s.opts.Deployer == nil {
		return nil
	}
	if err := t.Validate(); err != nil {
		return err
	}
	if err := s.store.KeepRunnerToken(ctx, &t); err != nil {
		return err
	}
	return s.opts.Deployer.CheckRunner(ctx, t)
}

// selfPort refuses a local target on the port this server listens on.
func (s *Server) selfPort(t store.DeployTarget) error {
	if t.Kind != store.TargetLocal || s.opts.LocalLLMBaseURL == "" {
		return nil
	}
	self, err1 := url.Parse(s.opts.LocalLLMBaseURL)
	target, err2 := url.Parse(strings.TrimSpace(t.URL))
	if err1 != nil || err2 != nil || target.Port() == "" || target.Port() != self.Port() {
		return nil
	}
	return store.ValidationError("URL: port " + self.Port() + " is this Shipwerk's own; give the local server another port")
}

// deployNow starts a deployment of an environment outside any work item.
func (s *Server) deployNow(w http.ResponseWriter, r *http.Request) {
	p, env, ok := s.loadEnv(w, r)
	if !ok {
		return
	}
	id, err := s.startDeployment(r, p.ID, env, 0)
	if err != nil {
		if !isDeployRefusal(err) {
			s.fail(w, err)
			return
		}
		t, _ := s.store.DeployTarget(r.Context(), p.ID, env)
		t.Env = env
		s.renderProjectSettingsWith(w, r, p, store.Repository{DefaultBranch: "main"}, "", &t, err.Error())
		return
	}
	http.Redirect(w, r, deploymentURL(p.ID, id), http.StatusSeeOther)
}

func deploymentURL(projectID, id int64) string {
	return "/projects/" + strconv.FormatInt(projectID, 10) + "/deployments/" + strconv.FormatInt(id, 10)
}

// errNoDeployer refuses deployments when the server runs without one.
var errNoDeployer = store.ValidationError("deployments are not available in this server")

func (s *Server) startDeployment(r *http.Request, projectID int64, env string, workRunID int64) (int64, error) {
	if s.opts.Deployer == nil {
		return 0, errNoDeployer
	}
	id, err := s.opts.Deployer.Start(r.Context(), projectID, env, workRunID, s.who(r.Context()).ID)
	if errors.Is(err, store.ErrNotFound) {
		return 0, store.ValidationError(store.EnvLabel(env) + " has no deployment configured")
	}
	return id, err
}

func isDeployRefusal(err error) bool {
	return isUserError(err) || errors.Is(err, store.ErrDeployRunning)
}

// deploymentPage shows one deployment and its log.
func (s *Server) deploymentPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("dep"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	d, err := s.store.Deployment(r.Context(), p.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "deployment", map[string]any{"Project": p, "Deployment": d, "EnvLabel": store.EnvLabel(d.Env)})
}
