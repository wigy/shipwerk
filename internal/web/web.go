// Package web serves the HTML UI. There is no login: every write is
// attributed to the single configured actor.
package web

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"

	"github.com/wigy/shipwerk/internal/checkout"
	"github.com/wigy/shipwerk/internal/cron"
	"github.com/wigy/shipwerk/internal/deploy"
	"github.com/wigy/shipwerk/internal/importer"
	"github.com/wigy/shipwerk/internal/instrument"
	"github.com/wigy/shipwerk/internal/llm"
	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/planner"
	"github.com/wigy/shipwerk/internal/release"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/specwriter"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/telemetry"
	"github.com/wigy/shipwerk/internal/workflow"
)

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed static
var staticFS embed.FS

const maxBodyBytes = 1 << 20

// Options wires in the model backends.
type Options struct {
	// LocalLLM serves the local development Messages API under /local-llm.
	LocalLLM http.Handler
	// LocalLLMBaseURL is how this server reaches itself, e.g.
	// http://127.0.0.1:8080/local-llm.
	LocalLLMBaseURL string
	// Orchestrator runs coding jobs; nil disables starting them.
	Orchestrator *orchestrator.Orchestrator
	// SpecRunner runs the spec writer and the import agent; nil means the
	// Orchestrator.
	SpecRunner specwriter.Runner
	// Checkouts clones the projects' repositories; nil means this server
	// doesn't.
	Checkouts *checkout.Checkouts
	// Repos creates GitHub repositories that a clone didn't find; nil
	// offers no creating.
	Repos RepoCreator
	// Runs starts and stops agent runs; New makes one if nil.
	Runs *runctl.Controller
	// Work carries work items through their workflows; nil disables them.
	Work *workflow.Service
	// Deployer deploys to projects' servers; nil disables deploying.
	Deployer *deploy.Deployer
	// Cron runs the projects' cron jobs; nil disables them.
	Cron *cron.Runner
	// Releaser makes releases; nil disables them.
	Releaser *release.Releaser
	// Auth turns on Google sign-in; nil: no login.
	Auth *Auth
	// Telemetry is the telemetry database the project pages read; nil
	// disables them.
	Telemetry *telemetry.DB
	// OTLP receives apps' telemetry under /otlp/ (with its own token
	// authentication, outside sign-in); nil: not served.
	OTLP http.Handler
}

type Server struct {
	store *store.Store
	actor store.Actor
	opts  Options
	tmpl  map[string]*template.Template
	md    goldmark.Markdown
	specs *specwriter.Launcher
	// imports starts the import agent on projects that have code.
	imports *importer.Launcher
	// checkouts clones the projects' repositories.
	checkouts *checkout.Checkouts
	// specQueue feeds Make Specs for All to the spec writer.
	specQueue *specQueue
	// publishing holds the planning runs (run id → project id) whose vision
	// may still be on its way to the repository.
	publishing sync.Map
}

// SpecLauncher starts spec runs with this server's providers.
func (s *Server) SpecLauncher() *specwriter.Launcher { return s.specs }

func New(s *store.Store, actor store.Actor, opts Options) (*Server, error) {
	if opts.Runs == nil {
		opts.Runs = runctl.New(s)
	}
	if opts.Auth != nil {
		opts.Auth.setDefaults()
	}
	srv := &Server{
		store: s,
		actor: actor,
		opts:  opts,
		tmpl:  map[string]*template.Template{},
		// Raw HTML in Markdown is escaped (goldmark's default, no WithUnsafe).
		md: goldmark.New(goldmark.WithExtensions(extension.GFM)),
	}
	runner := opts.SpecRunner
	if runner == nil && opts.Orchestrator != nil {
		runner = opts.Orchestrator
	}
	srv.specs = &specwriter.Launcher{Store: s, Runs: opts.Runs, Runner: runner, Timeout: runTimeout, After: srv.autoStart,
		Telemetry: opts.Telemetry, Checkouts: opts.Checkouts}
	srv.checkouts = opts.Checkouts
	srv.specQueue = newSpecQueue()
	srv.imports = &importer.Launcher{Store: s, Runs: opts.Runs, Runner: runner, Timeout: importTimeout, Checkouts: opts.Checkouts}
	funcs := template.FuncMap{
		"knownModel": llm.KnownModel,
		"markdown":   srv.renderHTML,
		"links":      linkURLs,
		"timed":      telemetry.Timed,
		"label":      func(status string) string { return strings.ReplaceAll(status, "_", " ") },
		// dict builds a map for passing several values to a template.
		"dict": func(kv ...any) map[string]any {
			m := map[string]any{}
			for i := 0; i+1 < len(kv); i += 2 {
				m[kv[i].(string)] = kv[i+1]
			}
			return m
		},
		// Arithmetic for SVG coordinates.
		"add":     func(a, b any) float64 { return num(a) + num(b) },
		"mul":     func(a, b any) float64 { return num(a) * num(b) },
		"half":    func(a any) float64 { return num(a) / 2 },
		"ms":      formatMS,
		"pct":     formatPct,
		"asset":   asset,
		"iconURL": iconURL,
		"jobTip":  jobTip,
		"minute":  minute,
	}
	for _, page := range []string{"projects", "board", "project", "document", "history", "settings", "planning", "item", "project_settings", "specs", "spec", "checkpoints", "job", "jobs", "module_specs", "overview", "confirm", "work", "work_new", "work_item", "items", "planning_questions", "workflows", "deployment", "releases", "testing", "testing_job", "login", "setup", "telemetry", "telemetry_name", "cron", "cron_run"} {
		t, err := template.New("layout.html").Funcs(funcs).
			ParseFS(templatesFS, "templates/layout.html", "templates/question.html", "templates/deploy_form.html", "templates/checkout_status.html", "templates/project_head.html", "templates/make_specs.html", "templates/plan_button.html", "templates/job_actions.html", "templates/"+page+".html")
		if err != nil {
			return nil, err
		}
		srv.tmpl[page] = t
	}
	return srv, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /static/", staticFiles())
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /changes", s.changes)
	mux.HandleFunc("GET /projects/{id}/nav", s.projectNavLive)
	mux.HandleFunc("GET /projects/{id}/icon", s.projectIcon)
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("GET /auth/google", s.googleStart)
	mux.HandleFunc("GET /auth/google/callback", s.googleCallback)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("GET /{$}", s.projects)
	mux.HandleFunc("GET /projects/new", s.newProjectPage)
	mux.HandleFunc("POST /projects", s.createProject)
	mux.HandleFunc("GET /projects/import", s.importProjectPage)
	mux.HandleFunc("POST /projects/import", s.importProject)
	mux.HandleFunc("POST /projects/{id}/import/runs", s.startImport)
	mux.HandleFunc("GET /projects/{id}/setup", s.openSetup)
	mux.HandleFunc("GET /projects/{id}/setup/{step}", s.setupPage)
	mux.HandleFunc("POST /projects/{id}/setup/involvement", s.saveInvolvement)
	mux.HandleFunc("GET /projects/{id}", s.board)
	mux.HandleFunc("GET /projects/{id}/summary", s.project)
	mux.HandleFunc("POST /projects/{id}/stop", s.stopProject)
	mux.HandleFunc("POST /projects/{id}/start", s.startProject)
	mux.HandleFunc("GET /projects/{id}/docs/{context}", s.document)
	mux.HandleFunc("PUT /projects/{id}/docs/{context}", s.saveDocument)
	mux.HandleFunc("GET /projects/{id}/docs/{context}/history", s.history)
	mux.HandleFunc("GET /projects/{id}/planning", s.planning)
	mux.HandleFunc("POST /projects/{id}/planning/runs", s.startPlanning)
	mux.HandleFunc("POST /projects/{id}/planning/specs", s.makeAllSpecs)
	mux.HandleFunc("GET /projects/{id}/planning/status", s.planningStatus)
	mux.HandleFunc("GET /projects/{id}/planning/questions", s.planningQuestions)
	mux.HandleFunc("PUT /projects/{id}/questions/{qid}", s.answerQuestion)
	mux.HandleFunc("PUT /projects/{id}/modules/{module}", s.saveModuleStatus)
	mux.HandleFunc("POST /projects/{id}/modules/{module}/implement", s.implementModule)
	mux.HandleFunc("GET /projects/{id}/specs", s.specsPage)
	mux.HandleFunc("GET /projects/{id}/specs/{spec}", s.specPage)
	mux.HandleFunc("GET /projects/{id}/specs/modules/{key}", s.moduleSpecsPage)
	mux.HandleFunc("POST /projects/{id}/specs/{spec}/decision", s.decideSpec)
	mux.HandleFunc("POST /projects/{id}/specs/{spec}/edit", s.editSpec)
	mux.HandleFunc("PUT /projects/{id}/specs/{spec}/questions/{key}", s.answerSpecQuestion)
	mux.HandleFunc("POST /projects/{id}/specs/{spec}/jobs", s.startJob)
	mux.HandleFunc("GET /projects/{id}/jobs", s.jobsPage)
	mux.HandleFunc("GET /projects/{id}/jobs/{job}", s.jobPage)
	mux.HandleFunc("POST /projects/{id}/jobs/{job}/cancel", s.cancelJob)
	mux.HandleFunc("POST /projects/{id}/jobs/{job}/actions", s.jobAction)
	mux.HandleFunc("GET /projects/{id}/work", s.workPage)
	mux.HandleFunc("GET /projects/{id}/workflows", s.workflowsPage)
	mux.HandleFunc("POST /projects/{id}/workflows/{type}", s.saveWorkflow)
	mux.HandleFunc("GET /projects/{id}/work/new", s.newWorkPage)
	mux.HandleFunc("POST /projects/{id}/work", s.createWork)
	mux.HandleFunc("GET /projects/{id}/work/{item}", s.workItemPage)
	mux.HandleFunc("POST /projects/{id}/work/{item}/actions", s.workAction)
	mux.HandleFunc("POST /projects/{id}/work/{item}/deploy", s.workDeploy)
	s.itemRoutes(mux)
	mux.HandleFunc("GET /projects/{id}/settings", s.projectSettings)
	mux.HandleFunc("PUT /projects/{id}/settings/jobs", s.saveMaxJobs)
	mux.HandleFunc("POST /projects/{id}/settings/requests", s.saveRequestSettings)
	mux.HandleFunc("GET /projects/{id}/work/{item}/files/{file}", s.requestFile)
	mux.HandleFunc("PUT /projects/{id}/releases/settings", s.saveReleaseSettings)
	mux.HandleFunc("POST /projects/{id}/repositories", s.addRepository)
	mux.HandleFunc("PUT /projects/{id}/repositories/{repo}", s.saveRepository)
	mux.HandleFunc("POST /projects/{id}/repositories/{repo}/delete", s.deleteRepository)
	mux.HandleFunc("GET /projects/{id}/repositories/{repo}/checkout", s.repositoryCheckout)
	mux.HandleFunc("POST /projects/{id}/repositories/{repo}/checkout", s.cloneRepository)
	mux.HandleFunc("POST /projects/{id}/repositories/{repo}/create", s.createRepository)
	mux.HandleFunc("POST /projects/{id}/deploy/{env}", s.saveDeployTarget)
	mux.HandleFunc("POST /projects/{id}/deploy/{env}/run", s.deployNow)
	mux.HandleFunc("GET /projects/{id}/deployments/{dep}", s.deploymentPage)
	mux.HandleFunc("GET /projects/{id}/testing", s.testingPage)
	mux.HandleFunc("GET /projects/{id}/testing/{job}", s.testingJobPage)
	mux.HandleFunc("POST /projects/{id}/testing/{job}", s.testingAction)
	mux.HandleFunc("GET /projects/{id}/screenshots/{shot}", s.screenshot)
	mux.HandleFunc("GET /projects/{id}/releases", s.releasesPage)
	mux.HandleFunc("POST /projects/{id}/releases", s.createRelease)
	mux.HandleFunc("POST /projects/{id}/releases/{rel}/retry", s.retryRelease)
	mux.HandleFunc("POST /projects/{id}/releases/qa", s.deployReleaseQA)
	mux.HandleFunc("POST /projects/{id}/releases/{rel}/qa", s.deployOldRelease(store.EnvQA))
	mux.HandleFunc("POST /projects/{id}/releases/{rel}/production", s.deployOldRelease(store.EnvProduction))
	mux.HandleFunc("GET /projects/{id}/telemetry", s.telemetryPage)
	mux.HandleFunc("GET /projects/{id}/cron", s.cronPage)
	mux.HandleFunc("GET /projects/{id}/cron/runs/{run}", s.cronRunPage)
	mux.HandleFunc("POST /projects/{id}/cron", s.saveCronJob)
	mux.HandleFunc("POST /projects/{id}/cron/audit", s.saveAudit)
	mux.HandleFunc("POST /projects/{id}/cron/{job}", s.saveCronJob)
	mux.HandleFunc("POST /projects/{id}/cron/{job}/run", s.runCronJob)
	mux.HandleFunc("POST /projects/{id}/cron/{job}/delete", s.deleteCronJob)
	mux.HandleFunc("GET /projects/{id}/telemetry/{kind}", s.telemetryNamePage)
	mux.HandleFunc("POST /projects/{id}/telemetry/setup", s.setUpTelemetry)
	mux.HandleFunc("POST /projects/{id}/telemetry/token", s.replaceTelemetryToken)
	mux.HandleFunc("PUT /projects/{id}/telemetry/kinds", s.saveTelemetryKinds)
	mux.HandleFunc("GET /overview", s.overview)
	mux.HandleFunc("GET /overview/live", s.overviewLive)
	mux.HandleFunc("POST /agents/{key}/stop", s.stopAgent)
	mux.HandleFunc("POST /agents/{key}/start", s.startAgent)
	mux.HandleFunc("POST /runs/{id}/stop", s.stopRun)
	mux.HandleFunc("GET /settings", s.settings)
	mux.HandleFunc("GET /settings/checkpoints", s.checkpointsPage)
	mux.HandleFunc("PUT /settings/checkpoints/{key}", s.saveCheckpoint)
	mux.HandleFunc("PUT /projects/{id}/checkpoints/{key}", s.saveProjectCheckpoint)
	mux.HandleFunc("POST /settings/agents/{key}", s.saveAgent)
	mux.HandleFunc("POST /settings/agents/{key}/test", s.testAgent)
	if s.opts.LocalLLM != nil {
		mux.Handle("/local-llm/v1/messages", s.opts.LocalLLM)
	}
	// Requests are recorded inside sign-in, where the ServeMux's pattern
	// names them, and outside withUser, whose writer render looks for.
	app := sameOrigin(s.withAuth(instrument.Handler(s.withUser(mux))))
	// Apps authenticate with a token of the project, not a sign-in, and
	// send no Origin.
	outer := http.NewServeMux()
	outer.Handle("/api/", instrument.Handler(s.requestsAPI()))
	if s.opts.OTLP != nil {
		outer.Handle("/otlp/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Receiving telemetry isn't reported, or Shipwerk sending its own
			// telemetry to itself would report on every export.
			s.opts.OTLP.ServeHTTP(w, r.WithContext(instrument.Suppress(r.Context())))
		}))
	}
	outer.Handle("/", app)
	return outer
}

// withUser lets render, which gets no request, show who is signed in and
// make pages live.
func (s *Server) withUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&userWriter{ResponseWriter: w, ctx: r.Context(),
			get: r.Method == http.MethodGet, changes: s.changeToken()}, r)
	})
}

// userWriter carries what render needs of the request: its context,
// whether it can be repeated to refresh the page, and the change token
// from before any data was read.
type userWriter struct {
	http.ResponseWriter
	ctx     context.Context
	get     bool
	changes string
}

func (u *userWriter) Unwrap() http.ResponseWriter { return u.ResponseWriter }

// sameOrigin rejects state-changing requests sent by other sites' pages.
func sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if o := r.Header.Get("Origin"); o != "" {
				u, err := url.Parse(o)
				if err != nil || u.Host != r.Host {
					http.Error(w, "cross-origin request refused", http.StatusForbidden)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) projects(w http.ResponseWriter, r *http.Request) {
	ps, err := s.store.Projects(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	jobs, err := s.store.JobActivities(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	works, err := s.store.AgentWorks(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "projects", map[string]any{"Projects": ps, "Jobs": jobs, "Agents": works})
}

func (s *Server) project(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	cs, err := s.store.Contexts(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	type row struct {
		Context store.Context
		Doc     *store.Document
	}
	var rows []row
	for _, c := range cs {
		d, err := s.store.Document(r.Context(), p.ID, c)
		switch {
		case errors.Is(err, store.ErrNotFound):
			rows = append(rows, row{Context: c})
		case err != nil:
			s.fail(w, err)
			return
		default:
			rows = append(rows, row{Context: c, Doc: &d})
		}
	}
	agent, err := s.store.Agent(r.Context(), planner.AgentKey)
	if err != nil {
		s.fail(w, err)
		return
	}
	type itemList struct {
		Kind  store.ItemKind
		Items []store.Item
	}
	var lists []itemList
	for _, k := range store.ItemKinds {
		items, err := s.store.Items(r.Context(), k, p.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		lists = append(lists, itemList{k, items})
	}
	repos, err := s.store.Repositories(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	ov, err := s.store.Overview(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	var sum store.ProjectOverview
	for _, po := range ov.Projects {
		if po.ID == p.ID {
			sum = po
		}
	}
	total := 0
	for _, n := range sum.Modules {
		total += n
	}
	active, err := s.store.ActiveRuns(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	plan, err := s.planButton(r.Context(), p, agent, total > 0, active)
	if err != nil {
		s.fail(w, err)
		return
	}
	works, err := s.store.AgentWorks(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "project", map[string]any{"Project": p, "Working": works[p.ID], "Rows": rows, "Agent": agent, "Plan": plan, "Lists": lists,
		"Repos": repos, "Summary": sum, "Modules": total, "Complete": sum.Modules["complete"],
		"ModuleStatuses": store.ModuleStatuses})
}

func (s *Server) document(w http.ResponseWriter, r *http.Request) {
	p, c, d, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	s.render(w, "document", map[string]any{
		"Project": p, "Context": c, "Doc": d,
	})
}

// saveDocument stores the raw Markdown request body (autosave from the
// editor) and responds with the rendered preview HTML.
func (s *Server) saveDocument(w http.ResponseWriter, r *http.Request) {
	p, c, _, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	if err := s.store.SaveDocument(r.Context(), p.ID, c.ID, s.who(r.Context()).ID, string(body)); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	io.WriteString(w, string(s.renderHTML(string(body))))
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	p, c, d, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	var revs []store.Revision
	if d.ID != 0 {
		var err error
		if revs, err = s.store.Revisions(r.Context(), d.ID); err != nil {
			s.fail(w, err)
			return
		}
	}
	s.render(w, "history", map[string]any{"Project": p, "Context": c, "Revisions": revs})
}

func (s *Server) loadProject(w http.ResponseWriter, r *http.Request) (store.Project, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return store.Project{}, false
	}
	p, err := s.store.Project(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return p, false
	}
	if err != nil {
		s.fail(w, err)
		return p, false
	}
	return p, true
}

// loadDocument resolves project and context from the path. A document that
// has not been written yet is returned zero-valued (ID 0) with ok=true.
func (s *Server) loadDocument(w http.ResponseWriter, r *http.Request) (store.Project, store.Context, store.Document, bool) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return p, store.Context{}, store.Document{}, false
	}
	c, err := s.store.ContextByName(r.Context(), r.PathValue("context"))
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return p, c, store.Document{}, false
	}
	if err != nil {
		s.fail(w, err)
		return p, c, store.Document{}, false
	}
	d, err := s.store.Document(r.Context(), p.ID, c)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.fail(w, err)
		return p, c, d, false
	}
	return p, c, d, true
}

func (s *Server) renderHTML(src string) template.HTML {
	var buf bytes.Buffer
	if err := s.md.Convert([]byte(src), &buf); err != nil {
		return template.HTML(template.HTMLEscapeString(src))
	}
	return template.HTML(buf.String())
}

func (s *Server) render(w http.ResponseWriter, page string, data map[string]any) {
	s.renderStatus(w, http.StatusOK, page, data)
}

// renderStatus renders a page with the given HTTP status, e.g. a form
// shown again because its input was refused.
func (s *Server) renderStatus(w http.ResponseWriter, code int, page string, data map[string]any) {
	u := user{Actor: s.actor, Admin: true}
	if uw, ok := w.(*userWriter); ok {
		u = s.currentUser(uw.ctx)
		if page != "login" {
			data["Changes"] = uw.changes
		}
		// A page shown in reply to a form has no address to refresh from.
		data["Live"] = livePages[page] && uw.get && code == http.StatusOK
	}
	data["Actor"], data["User"], data["Login"] = u.Actor, u, s.opts.Auth != nil
	data["Area"] = pageArea(page)
	if v, ok := buildVersion(); ok {
		data["AppVersion"] = v
	}
	if p, ok := data["Project"].(store.Project); ok {
		// Request contexts aren't passed to render; these counts are one
		// short query.
		counts, err := s.store.ProjectCounts(context.Background(), p.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		data["Nav"] = projectNav{Tab: pageTab(page, data), ProjectCounts: counts}
	}
	var buf bytes.Buffer
	if err := s.tmpl[page].Execute(&buf, data); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	buf.WriteTo(w)
}

// projectNav is what the project sidebar needs: the current section and
// the counts shown next to sections.
type projectNav struct {
	Tab string
	store.ProjectCounts
}

// pageArea is the top navigation entry a page belongs to.
func pageArea(page string) string {
	switch page {
	case "overview", "confirm":
		return "overview"
	case "settings", "checkpoints":
		return "settings"
	}
	return "projects"
}

// pageTab is the project section a page belongs to.
func pageTab(page string, data map[string]any) string {
	switch page {
	case "board":
		return "home"
	case "project":
		return "summary"
	case "planning_questions":
		return "planning"
	case "document", "history":
		return "vision"
	case "spec", "module_specs":
		return "specs"
	case "work_new", "work_item":
		return "work"
	case "job":
		return "jobs"
	case "testing_job":
		return "testing"
	case "telemetry_name":
		return "telemetry"
	case "cron_run":
		return "cron"
	case "item", "items":
		if k, ok := data["Kind"].(store.ItemKind); ok {
			return k.Key
		}
	case "project_settings", "deployment", "setup":
		return "settings"
	}
	return page
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	log.Printf("error: %v", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func num(v any) float64 {
	switch n := v.(type) {
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case float64:
		return n
	}
	panic(fmt.Sprintf("num: unsupported %T", v))
}

// webURL finds http(s) addresses in plain text; a trailing full stop,
// comma or bracket ends the sentence, not the address.
var webURL = regexp.MustCompile(`https?://[^\s<>"']+[^\s<>"'.,;:!?)\]]`)

// linkURLs escapes text and makes its web addresses links that open in a
// new window (deployed servers, pull requests).
func linkURLs(text string) template.HTML {
	var b strings.Builder
	last := 0
	for _, m := range webURL.FindAllStringIndex(text, -1) {
		b.WriteString(template.HTMLEscapeString(text[last:m[0]]))
		u := template.HTMLEscapeString(text[m[0]:m[1]])
		b.WriteString(`<a href="` + u + `" target="_blank" rel="noopener">` + u + `</a>`)
		last = m[1]
	}
	b.WriteString(template.HTMLEscapeString(text[last:]))
	return template.HTML(b.String())
}
