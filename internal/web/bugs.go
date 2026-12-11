package web

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/wigy/shipwerk/internal/store"
)

// createBug stores a bug report and redirects to its page. The form that
// posts here comes later; validation errors are a plain 400 page.
func (s *Server) createBug(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	id, err := s.store.CreateBug(r.Context(), p.ID, r.PostFormValue("title"), r.PostFormValue("description"), s.who(r.Context()).ID)
	if isUserError(err) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, "/projects/"+strconv.FormatInt(p.ID, 10)+"/bugs/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

func (s *Server) bugPage(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("bug"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	item, err := s.store.WorkItem(r.Context(), p.ID, id)
	if err == nil && item.Type != store.WorkBug {
		err = store.ErrNotFound
	}
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "bug", map[string]any{"Project": p, "Bug": item})
}
