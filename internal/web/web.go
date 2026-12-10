// Package web serves the HTML UI. There is no login: every write is
// attributed to the single configured actor.
package web

import (
	"bytes"
	"embed"
	"errors"
	"html/template"
	"io"
	"log"
	"net/http"
	"strconv"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"

	"github.com/wigy/shipwerk/internal/store"
)

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed static
var staticFS embed.FS

const maxBodyBytes = 1 << 20

type Server struct {
	store *store.Store
	actor store.Actor
	tmpl  map[string]*template.Template
	md    goldmark.Markdown
}

func New(s *store.Store, actor store.Actor) (*Server, error) {
	srv := &Server{
		store: s,
		actor: actor,
		tmpl:  map[string]*template.Template{},
		// Raw HTML in Markdown is escaped (goldmark's default, no WithUnsafe).
		md: goldmark.New(goldmark.WithExtensions(extension.GFM)),
	}
	funcs := template.FuncMap{"markdown": srv.renderHTML}
	for _, page := range []string{"projects", "project", "document", "history"} {
		t, err := template.New("layout.html").Funcs(funcs).
			ParseFS(templatesFS, "templates/layout.html", "templates/"+page+".html")
		if err != nil {
			return nil, err
		}
		srv.tmpl[page] = t
	}
	return srv, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.FileServerFS(staticFS))
	mux.HandleFunc("GET /{$}", s.projects)
	mux.HandleFunc("GET /projects/{id}", s.project)
	mux.HandleFunc("GET /projects/{id}/docs/{context}", s.document)
	mux.HandleFunc("POST /projects/{id}/docs/{context}", s.saveDocument)
	mux.HandleFunc("GET /projects/{id}/docs/{context}/history", s.history)
	mux.HandleFunc("POST /preview", s.preview)
	return mux
}

func (s *Server) projects(w http.ResponseWriter, r *http.Request) {
	ps, err := s.store.Projects(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "projects", map[string]any{"Projects": ps})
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
	s.render(w, "project", map[string]any{"Project": p, "Rows": rows})
}

func (s *Server) document(w http.ResponseWriter, r *http.Request) {
	p, c, d, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	s.render(w, "document", map[string]any{
		"Project": p, "Context": c, "Doc": d,
		"Saved": r.URL.Query().Has("saved"),
	})
}

func (s *Server) saveDocument(w http.ResponseWriter, r *http.Request) {
	p, c, _, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if err := s.store.SaveDocument(r.Context(), p.ID, c.ID, s.actor.ID, r.PostFormValue("body_md")); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, r.URL.Path+"?saved=1", http.StatusSeeOther)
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

func (s *Server) preview(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	io.WriteString(w, string(s.renderHTML(string(body))))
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
	data["Actor"] = s.actor
	var buf bytes.Buffer
	if err := s.tmpl[page].Execute(&buf, data); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	buf.WriteTo(w)
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	log.Printf("error: %v", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}
