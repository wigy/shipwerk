package web

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"

	"github.com/wigy/shipwerk/internal/store"
)

// projectIcon serves a project's icon. Pages show it with <img>, where an
// SVG runs no scripts and loads nothing; the policy keeps that so when the
// address is opened by itself.
func (s *Server) projectIcon(w http.ResponseWriter, r *http.Request) {
	p, ok := s.loadProject(w, r)
	if !ok {
		return
	}
	if p.Icon == "" {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/svg+xml")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cache-Control", "private, max-age=86400, immutable") // the address changes with the icon
	io.WriteString(w, p.Icon)
}

// iconURL is the address of a project's icon, or empty when it has none.
func iconURL(p store.Project) string {
	if p.Icon == "" {
		return ""
	}
	return fmt.Sprintf("/projects/%d/icon?v=%.6x", p.ID, sha256.Sum256([]byte(p.Icon)))
}
