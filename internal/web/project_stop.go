package web

import (
	"context"
	"fmt"
	"net/http"
)

// stopProject is the project's STOP button: nothing new starts until
// startProject; jobs and runs already going finish.
func (s *Server) stopProject(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	if _, err := s.store.StopProject(r.Context(), p.ID, s.who(r.Context()).ID); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/projects/%d", p.ID), http.StatusSeeOther)
}

func (s *Server) startProject(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	if _, err := s.store.StartProject(r.Context(), p.ID); err != nil {
		s.fail(w, err)
		return
	}
	// What waited starts now rather than at the next tick.
	if s.opts.Orchestrator != nil {
		s.opts.Orchestrator.Dispatch(context.Background())
	}
	if s.opts.Work != nil {
		s.opts.Work.Wake()
	}
	http.Redirect(w, r, fmt.Sprintf("/projects/%d", p.ID), http.StatusSeeOther)
}
