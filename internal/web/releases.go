package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/deploy"
	"github.com/wigy/shipwerk/internal/store"
)

// releaseRow is a release with the items and other specs it shipped.
type releaseRow struct {
	store.Release
	Items []store.WorkItem
	Specs []store.ReleaseSpec
}

func releasesURL(projectID int64) string {
	return "/projects/" + strconv.FormatInt(projectID, 10) + "/releases"
}

func (s *Server) releasesPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	s.renderReleases(w, r, p, "", http.StatusOK)
}

func (s *Server) renderReleases(w http.ResponseWriter, r *http.Request, p store.Project, msg string, code int) {
	ctx := r.Context()
	data := map[string]any{"Project": p, "Message": msg, "Enabled": s.opts.Releaser != nil}
	if s.opts.Releaser != nil {
		plan, err := s.opts.Releaser.Plan(ctx, p.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		data["Plan"] = plan
		data["OutsideWaits"] = s.opts.Releaser.OutsideWaits(p.ID, plan.Commit)
	}
	rels, err := s.store.Releases(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	var rows []releaseRow
	running := false
	for _, rel := range rels {
		items, err := s.store.ReleaseItems(ctx, rel.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		specs, err := s.store.ReleaseSpecs(ctx, rel.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		rows = append(rows, releaseRow{Release: rel, Items: items, Specs: specs})
		running = running || rel.Status == store.ReleaseDeploying
	}
	auto, err := s.store.ProjectCheckpoint(ctx, p.ID, "release_live")
	if err != nil {
		s.fail(w, err)
		return
	}
	// What runs on the servers now, to open the app; QA also takes the
	// release's commit for a look before it is released.
	for _, env := range store.Envs {
		if _, err := s.store.DeployTarget(ctx, p.ID, env); errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			s.fail(w, err)
			return
		}
		data[envKey(env)+"Target"] = true
		dep, err := s.store.LatestDeployment(ctx, p.ID, env)
		if errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			s.fail(w, err)
			return
		}
		data[envKey(env)] = dep
		running = running || dep.Status == store.DeployRunning
	}
	holder, err := s.store.QAHolder(ctx, p.ID, store.EnvQA)
	if err != nil {
		s.fail(w, err)
		return
	}
	data["QAHolder"] = holder
	data["Releases"], data["Active"], data["Auto"] = rows, running, auto.IsAuto()
	settings, err := s.store.ProjectReleaseSettings(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	data["Settings"], data["Days"], data["ServerZone"] = settings, weekdays(settings), time.Local.String()
	if auto.IsAuto() && s.opts.Releaser != nil {
		if data["AutoWhy"], err = s.opts.Releaser.Due(ctx, p.ID); err != nil {
			s.fail(w, err)
			return
		}
	}
	s.renderStatus(w, code, "releases", data)
}

type weekday struct {
	Num, Name string
	On        bool
}

func weekdays(rs store.ReleaseSettings) []weekday {
	var out []weekday
	for i, name := range []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"} {
		n := strconv.Itoa(i + 1)
		out = append(out, weekday{n, name, rs.Days == "" || strings.Contains(rs.Days, n)})
	}
	return out
}

// saveReleaseSettings stores the project's changelog file and release
// times (autosaved form: changelog, day (repeated), from, to, tz, outside).
func (s *Server) saveReleaseSettings(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	days := strings.Join(r.PostForm["day"], "")
	if days == "" {
		http.Error(w, "Choose at least one day.", http.StatusUnprocessableEntity)
		return
	}
	rs := store.ReleaseSettings{Changelog: r.PostFormValue("changelog"), Days: days,
		From: r.PostFormValue("from"), To: r.PostFormValue("to"), TZ: r.PostFormValue("tz"), Outside: r.PostFormValue("outside") != ""}
	var invalid store.ValidationError
	if err := s.store.SetProjectReleaseSettings(r.Context(), p.ID, rs); errors.As(err, &invalid) {
		http.Error(w, invalid.Error(), http.StatusUnprocessableEntity)
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte("Saved"))
}

// createRelease releases what waits (form: version, empty for the
// proposed one).
func (s *Server) createRelease(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	if s.opts.Releaser == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	_, err := s.opts.Releaser.Release(r.Context(), p.ID, r.PostFormValue("version"), s.who(r.Context()).ID)
	s.afterRelease(w, r, p, err)
}

func envKey(env string) string {
	if env == store.EnvQA {
		return "QA"
	}
	return "Production"
}

// deployReleaseQA deploys the next release's commit to the QA server, so
// people can try what would be released before it is.
func (s *Server) deployReleaseQA(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	if s.opts.Releaser == nil {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	plan, err := s.opts.Releaser.Plan(ctx, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if plan.Problem != "" {
		s.renderReleases(w, r, p, plan.Problem, http.StatusUnprocessableEntity)
		return
	}
	s.deployCommit(w, r, p, store.EnvQA, plan.Commit, "")
}

// deployOldRelease deploys a release already made to env's server again, on
// production also to go back to an older version.
func (s *Server) deployOldRelease(env string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.loadProject(w, r)
		if !ok {
			return
		}
		id, err := strconv.ParseInt(r.PathValue("rel"), 10, 64)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		rel, err := s.store.Release(r.Context(), p.ID, id)
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			s.fail(w, err)
			return
		}
		if env == store.EnvProduction && rel.Status == store.ReleaseFailed {
			// Retry also makes the tag that may be missing.
			s.renderReleases(w, r, p, rel.Version+" failed: retry it instead", http.StatusUnprocessableEntity)
			return
		}
		s.deployCommit(w, r, p, env, rel.Commit, rel.Version)
	}
}

// deployCommit deploys commit to env's server and returns to the releases
// page. An empty version is named by the deployer.
func (s *Server) deployCommit(w http.ResponseWriter, r *http.Request, p store.Project, env, commit, version string) {
	ctx := r.Context()
	err := error(errNoDeployer)
	if s.opts.Deployer != nil {
		_, err = s.opts.Deployer.Deploy(ctx, deploy.Request{ProjectID: p.ID, Env: env, Commit: commit, Version: version, ActorID: s.who(ctx).ID})
		if errors.Is(err, store.ErrNotFound) {
			err = store.ValidationError(store.EnvLabel(env) + " has no deployment configured: add one in the project's settings")
		}
	}
	switch {
	case isDeployRefusal(err):
		s.renderReleases(w, r, p, err.Error(), http.StatusUnprocessableEntity)
	case err != nil:
		s.fail(w, err)
	default:
		http.Redirect(w, r, releasesURL(p.ID), http.StatusSeeOther)
	}
}

// retryRelease tags and deploys a failed release again.
func (s *Server) retryRelease(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("rel"), 10, 64)
	if err != nil || s.opts.Releaser == nil {
		http.NotFound(w, r)
		return
	}
	err = s.opts.Releaser.Retry(r.Context(), p.ID, id, s.who(r.Context()).ID)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	s.afterRelease(w, r, p, err)
}

func (s *Server) afterRelease(w http.ResponseWriter, r *http.Request, p store.Project, err error) {
	switch {
	case isUserError(err):
		s.renderReleases(w, r, p, err.Error(), http.StatusUnprocessableEntity)
		return
	case err != nil:
		s.fail(w, err)
		return
	}
	if s.opts.Work != nil {
		s.opts.Work.Wake() // items in the release stage see their release
	}
	http.Redirect(w, r, releasesURL(p.ID), http.StatusSeeOther)
}
