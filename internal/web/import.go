package web

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/importer"
	"github.com/wigy/shipwerk/internal/store"
)

// Importing a project that already has code: the first step takes its name
// and repository, then the import agent clones the repository, finds the
// vision (or sketches one) and maps the code into modules. The rest of the
// wizard is the same as for a new project.

// importTimeout bounds one import run: cloning, reading the code, retries.
const importTimeout = 30 * time.Minute

func (s *Server) importProjectPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, "setup", map[string]any{"Step": "name", "Steps": importSteps, "Import": true,
		"Draft": store.Repository{}})
}

// importProject creates the project with its repository and starts the
// import agent.
func (s *Server) importProject(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	name, desc := r.PostFormValue("name"), r.PostFormValue("description")
	repo := repoFromForm(r)
	repo.Name = r.PostFormValue("name_repo") // "name" is the project's
	if strings.TrimSpace(repo.Name) == "" {
		repo.Name = repoNameFromURL(repo.URL)
	}
	refuse := func(msg string) {
		s.renderStatus(w, http.StatusUnprocessableEntity, "setup", map[string]any{"Step": "name", "Steps": importSteps,
			"Import": true, "Error": msg, "Name": name, "Description": desc, "Draft": repo})
	}
	check := repo
	if strings.TrimSpace(check.DefaultBranch) == "" {
		check.DefaultBranch = "main" // until the repository tells
	}
	if err := check.Validate(); err != nil {
		refuse(err.Error())
		return
	}
	// Nothing is created before the repository and its branch are found.
	if s.checkouts != nil {
		remote, err := s.checkouts.Look(ctx, check.URL)
		if err != nil {
			refuse("URL: the repository can't be read: " + err.Error())
			return
		}
		if len(remote.Branches) == 0 {
			refuse("URL: the repository is empty, so there is nothing to import. Make a new project instead.")
			return
		}
		if strings.TrimSpace(repo.DefaultBranch) == "" {
			if remote.Default == "" {
				refuse("default branch: the repository doesn't name one, so give it here")
				return
			}
			check.DefaultBranch = remote.Default
		} else if err := remote.Check(check.DefaultBranch); err != nil {
			refuse(err.Error())
			return
		}
	}
	repo = check
	who := s.who(ctx).ID
	id, err := s.store.CreateProject(ctx, name, desc, who)
	if isUserError(err) {
		refuse(err.Error())
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	repo.ProjectID = id
	if _, err := s.store.AddRepository(ctx, repo, who); err != nil {
		s.fail(w, err)
		return
	}
	s.launchImport(w, r, id)
}

// startImport starts the import agent again (after a failure, or to
// analyse the code anew).
func (s *Server) startImport(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	s.launchImport(w, r, p.ID)
}

// launchImport starts an import run and shows the analysis step; a refusal
// is shown there.
func (s *Server) launchImport(w http.ResponseWriter, r *http.Request, projectID int64) {
	ctx := r.Context()
	_, err := s.imports.Start(ctx, projectID, s.who(ctx).ID)
	if err == nil || errors.Is(err, store.ErrRunActive) {
		http.Redirect(w, r, setupURL(projectID, "analysis"), http.StatusSeeOther)
		return
	}
	msg, ok := runRefusal(err)
	var perr importer.ProviderError
	switch {
	case ok:
	case errors.As(err, &perr), isUserError(err):
		msg = err.Error()
	default:
		s.fail(w, err)
		return
	}
	p, err := s.store.Project(ctx, projectID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.renderSetup(w, r, p, "analysis", http.StatusConflict, map[string]any{"Error": msg})
}

// analysisView is the import agent's latest run and what it found.
type analysisView struct {
	Run         *store.Run
	Running     bool
	Result      *importer.Result
	Modules     []store.Module
	Counts      map[string]int // modules by status
	VisionSaved bool           // the project's vision is the one the import found or sketched
	Questions   int            // the project's open planning questions
}

func (s *Server) analysis(ctx context.Context, projectID int64) (analysisView, error) {
	var a analysisView
	runs, err := s.store.AgentRuns(ctx, projectID, importer.AgentKey, 1)
	if err != nil || len(runs) == 0 {
		return a, err
	}
	a.Run, a.Running = &runs[0], runs[0].Status == "running"
	if a.Run.Status != "done" {
		return a, nil
	}
	if res, err := importer.Parse(a.Run.Response); err == nil {
		a.Result = &res
	}
	if a.Modules, err = s.store.Modules(ctx, projectID); err != nil {
		return a, err
	}
	a.Counts = map[string]int{}
	for _, m := range a.Modules {
		a.Counts[m.Status]++
	}
	if c, err := s.store.ContextByName(ctx, "vision"); err == nil {
		if d, err := s.store.Document(ctx, projectID, c); err == nil && a.Result != nil {
			a.VisionSaved = strings.TrimSpace(d.BodyMD) == strings.TrimSpace(a.Result.Vision)
		}
	}
	qs, err := s.store.Questions(ctx, projectID, store.TopicPlanning)
	if err != nil {
		return a, err
	}
	open, _ := splitQuestions(qs)
	a.Questions = len(open)
	return a, nil
}

var nonRepoName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// repoNameFromURL names a repository after the last part of its URL, e.g.
// https://github.com/org/app.git → app.
func repoNameFromURL(url string) string {
	url = strings.TrimRight(strings.TrimSpace(url), "/")
	if i := strings.LastIndexAny(url, "/:"); i >= 0 {
		url = url[i+1:]
	}
	name := strings.Trim(nonRepoName.ReplaceAllString(strings.TrimSuffix(url, ".git"), "-"), "-.")
	if name == "" {
		return "app"
	}
	return name
}
