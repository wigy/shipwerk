package web

import (
	"bytes"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/wigy/shipwerk/internal/store"
)

// overviewMessages are the outcomes of control actions, shown after the
// redirect back to the overview. Codes, not text, travel in the URL.
var overviewMessages = map[string]string{
	"agent-stopped":         "Stopped %s.",
	"agent-already-stopped": "%s was already stopped.",
	"agent-started":         "Started %s.",
	"agent-already-started": "%s was already started.",
	"run-stopped":           "Stopped run %s.",
	"run-ended":             "Run %s had already ended.",
}

func (s *Server) overviewData(r *http.Request) (map[string]any, error) {
	o, err := s.store.Overview(r.Context())
	if err != nil {
		return nil, err
	}
	data := map[string]any{"User": s.currentUser(r.Context()), "Overview": o, "MilestoneStatuses": store.Milestones.Statuses,
		"ModuleStatuses": store.ModuleStatuses}
	if f, ok := overviewMessages[r.URL.Query().Get("done")]; ok {
		data["Message"] = strings.Replace(f, "%s", r.URL.Query().Get("what"), 1)
	}
	return data, nil
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request) {
	data, err := s.overviewData(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "overview", data)
}

// overviewLive renders only the live part of the overview, which the page
// replaces every few seconds.
func (s *Server) overviewLive(w http.ResponseWriter, r *http.Request) {
	data, err := s.overviewData(r)
	if err != nil {
		s.fail(w, err)
		return
	}
	var buf bytes.Buffer
	if err := s.tmpl["overview"].ExecuteTemplate(&buf, "live", data); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	buf.WriteTo(w)
}

func (s *Server) loadAgent(w http.ResponseWriter, r *http.Request) (store.Agent, bool) {
	g, err := s.store.Agent(r.Context(), r.PathValue("key"))
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return g, false
	}
	if err != nil {
		s.fail(w, err)
		return g, false
	}
	return g, true
}

// backToOverview redirects to the overview with an outcome message.
func backToOverview(w http.ResponseWriter, r *http.Request, code, what string) {
	http.Redirect(w, r, "/overview?"+url.Values{"done": {code}, "what": {what}}.Encode(), http.StatusSeeOther)
}

// stopAgent stops an agent for all projects. If it has running runs, the
// user confirms first (form field confirm=1): the page script asks in a
// dialog, and without JavaScript a confirmation page is shown.
func (s *Server) stopAgent(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	g, ok := s.loadAgent(w, r)
	if !ok {
		return
	}
	ids, err := s.store.RunningRunIDs(r.Context(), g.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(ids) > 0 && r.PostFormValue("confirm") != "1" {
		s.render(w, "confirm", map[string]any{"Agent": g, "Runs": len(ids)})
		return
	}
	_, changed, err := s.opts.Runs.StopAgent(r.Context(), g, s.who(r.Context()).ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	code := "agent-stopped"
	if !changed {
		code = "agent-already-stopped"
	}
	backToOverview(w, r, code, g.Name)
}

func (s *Server) startAgent(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	g, ok := s.loadAgent(w, r)
	if !ok {
		return
	}
	changed, err := s.opts.Runs.StartAgent(r.Context(), g, s.who(r.Context()).ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	code := "agent-started"
	if !changed {
		code = "agent-already-started"
	}
	backToOverview(w, r, code, g.Name)
}

func (s *Server) stopRun(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ok, err := s.opts.Runs.StopRun(r.Context(), id, s.who(r.Context()).ID)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	code := "run-stopped"
	if !ok {
		code = "run-ended"
	}
	backToOverview(w, r, code, "#"+strconv.FormatInt(id, 10))
}
