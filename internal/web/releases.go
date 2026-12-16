package web

import (
	"errors"
	"net/http"
	"strconv"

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
	data["Releases"], data["Active"], data["Auto"] = rows, running, auto.IsAuto()
	s.renderStatus(w, code, "releases", data)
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
