package web

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/wigy/shipwerk/internal/store"
)

// Milestones and decisions: a list page per kind (also summarized on the
// project page), one autosaved edit page per item.

func (s *Server) itemRoutes(mux *http.ServeMux) {
	for _, k := range store.ItemKinds {
		base := "/projects/{id}/" + k.Key
		mux.HandleFunc("GET "+base, s.withKind(k, s.itemsPage))
		mux.HandleFunc("POST "+base, s.withKind(k, s.createItem))
		mux.HandleFunc("GET "+base+"/{item}", s.withKind(k, s.itemPage))
		mux.HandleFunc("PUT "+base+"/{item}", s.withKind(k, s.saveItem))
		mux.HandleFunc("POST "+base+"/{item}/delete", s.withKind(k, s.deleteItem))
	}
}

func (s *Server) withKind(k store.ItemKind, h func(http.ResponseWriter, *http.Request, store.ItemKind)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { h(w, r, k) }
}

func itemURL(k store.ItemKind, projectID, id int64) string {
	return "/projects/" + strconv.FormatInt(projectID, 10) + "/" + k.Key + "/" + strconv.FormatInt(id, 10)
}

func (s *Server) createItem(w http.ResponseWriter, r *http.Request, k store.ItemKind) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	title := strings.TrimSpace(r.PostFormValue("title"))
	if title == "" {
		http.Redirect(w, r, "/projects/"+strconv.FormatInt(p.ID, 10)+"/"+k.Key, http.StatusSeeOther)
		return
	}
	id, err := s.store.CreateItem(r.Context(), k, p.ID, title, s.who(r.Context()).ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, itemURL(k, p.ID, id), http.StatusSeeOther)
}

func (s *Server) itemsPage(w http.ResponseWriter, r *http.Request, k store.ItemKind) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	items, err := s.store.Items(r.Context(), k, p.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	data := map[string]any{"Project": p, "Kind": k, "Items": items}
	if k.Key == store.Decisions.Key {
		qs, err := s.store.AnsweredQuestions(r.Context(), p.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		var answers []answerRow
		for i := len(qs) - 1; i >= 0; i-- { // newest first, as on the question pages
			answers = append(answers, answerRow{qs[i], questionURL(qs[i])})
		}
		data["Answers"] = answers
	}
	s.render(w, "items", data)
}

// answerRow is an answered question with the page to edit its answer on.
type answerRow struct {
	store.Question
	URL string
}

// questionURL is where a question is shown and answered.
func questionURL(q store.Question) string {
	base := "/projects/" + strconv.FormatInt(q.ProjectID, 10)
	switch q.SourceKind {
	case store.SourceModule:
		base += "/specs/modules/" + url.PathEscape(q.SourceRef)
	case store.SourceWorkItem:
		base += "/work/" + url.PathEscape(q.SourceRef)
	case store.SourceSpec:
		return base + "/specs/" + url.PathEscape(q.SourceRef) + "#q-" + store.QuestionKey(q.Question)
	default:
		base += "/planning/questions"
	}
	return base + "#q-" + strconv.FormatInt(q.ID, 10)
}

// loadItem resolves project and item from the path.
func (s *Server) loadItem(w http.ResponseWriter, r *http.Request, k store.ItemKind) (store.Project, store.Item, bool) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return p, store.Item{}, false
	}
	id, err := strconv.ParseInt(r.PathValue("item"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return p, store.Item{}, false
	}
	it, err := s.store.Item(r.Context(), k, p.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return p, it, false
	}
	if err != nil {
		s.fail(w, err)
		return p, it, false
	}
	return p, it, true
}

func (s *Server) itemPage(w http.ResponseWriter, r *http.Request, k store.ItemKind) {
	p, it, ok := s.loadItem(w, r, k)
	if !ok {
		return
	}
	s.render(w, "item", map[string]any{"Project": p, "Kind": k, "Item": it})
}

// saveItem autosaves the edit form (form-encoded) and returns the rendered
// body for the preview.
func (s *Server) saveItem(w http.ResponseWriter, r *http.Request, k store.ItemKind) {
	p, it, ok := s.loadItem(w, r, k)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	title := strings.TrimSpace(r.PostFormValue("title"))
	if title == "" {
		title = it.Title // keep the old title while the field is being retyped
	}
	status := r.PostFormValue("status")
	if !k.ValidStatus(status) {
		http.Error(w, "invalid status", http.StatusBadRequest)
		return
	}
	body := strings.ReplaceAll(r.PostFormValue("body_md"), "\r\n", "\n")
	if err := s.store.UpdateItem(r.Context(), k, p.ID, it.ID, title, status, body, s.who(r.Context()).ID); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	io.WriteString(w, string(s.renderHTML(body)))
}

func (s *Server) deleteItem(w http.ResponseWriter, r *http.Request, k store.ItemKind) {
	p, it, ok := s.loadItem(w, r, k)
	if !ok {
		return
	}
	if err := s.store.DeleteItem(r.Context(), k, p.ID, it.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, "/projects/"+strconv.FormatInt(p.ID, 10)+"#"+k.Key, http.StatusSeeOther)
}
