package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

func TestCreateBugHandler(t *testing.T) {
	e := newEnv(t, Options{})
	res, _ := e.post(t, "/projects/1/bugs", url.Values{"title": {"Crash <b>on</b> save"}, "description": {"<script>alert(1)</script>"}})
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/projects/1/bugs/1" {
		t.Fatalf("%d %s", res.StatusCode, res.Header.Get("Location"))
	}
	b, err := e.st.WorkItem(t.Context(), 1, 1)
	if err != nil || b.Type != store.WorkBug || b.State != store.WorkNew || b.CreatedBy != e.actor.Name {
		t.Fatalf("%+v %v", b, err)
	}
	page := get(t, e.ts.URL+"/projects/1/bugs/1")
	if !strings.Contains(page, "Crash &lt;b&gt;on&lt;/b&gt; save") || !strings.Contains(page, "&lt;script&gt;alert(1)&lt;/script&gt;") ||
		strings.Contains(page, "<script>alert") || !strings.Contains(page, e.actor.Name) {
		t.Errorf("page: %s", page)
	}
}

func TestCreateBugErrors(t *testing.T) {
	e := newEnv(t, Options{})
	for name, f := range map[string]url.Values{
		"empty title":       {"title": {""}, "description": {"x"}},
		"empty description": {"title": {"x"}, "description": {" "}},
		"long title":        {"title": {strings.Repeat("x", 201)}, "description": {"x"}},
	} {
		if res, _ := e.post(t, "/projects/1/bugs", f); res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d", name, res.StatusCode)
		}
	}
	if items, _ := e.st.WorkItems(t.Context(), 1, store.WorkFilter{}); len(items) != 0 {
		t.Errorf("%d items stored", len(items))
	}
	if res, _ := e.post(t, "/projects/99/bugs", url.Values{"title": {"x"}, "description": {"x"}}); res.StatusCode != http.StatusNotFound {
		t.Errorf("unknown project: %d", res.StatusCode)
	}
	res, err := http.Get(e.ts.URL + "/projects/1/bugs/5")
	if err != nil || res.StatusCode != http.StatusNotFound {
		t.Errorf("unknown bug: %v %v", res, err)
	}
}
