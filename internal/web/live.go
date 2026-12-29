package web

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"time"
)

// Pages keep themselves up to date (static/live.js): while visible they ask
// for the change token every few seconds, and when it differs from the one
// they were made with they fetch themselves again and replace what differs.

// livePages refresh their whole content. Other pages of a project refresh
// only the sidebar: they are for editing, or have their own live parts.
var livePages = map[string]bool{
	"projects": true, "board": true, "project": true, "planning": true, "planning_questions": true, "items": true,
	"specs": true, "module_specs": true, "spec": true, "jobs": true, "job": true,
	"work": true, "work_item": true, "workflows": true, "testing": true, "testing_job": true,
	"releases": true, "deployment": true, "cron": true, "cron_run": true,
}

// processStart sets the tokens of different processes apart, because
// store.Changes starts again from zero.
var processStart = strconv.FormatInt(time.Now().UnixNano(), 36)

// changeToken changes whenever anything pages show may have changed.
func (s *Server) changeToken() string {
	return processStart + "-" + strconv.FormatInt(s.store.Changes(), 10)
}

func (s *Server) changes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, s.changeToken())
}

// projectNavLive renders only the project sidebar, with the section ?tab=
// marked as current.
func (s *Server) projectNavLive(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	counts, err := s.store.ProjectCounts(r.Context(), p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	var buf bytes.Buffer
	if err := s.tmpl["project"].ExecuteTemplate(&buf, "project-nav", map[string]any{"Project": p,
		"Nav": projectNav{Tab: r.URL.Query().Get("tab"), ProjectCounts: counts}}); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	buf.WriteTo(w)
}
