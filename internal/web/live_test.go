package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/workflow"
)

func TestLivePages(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SeedExample(ctx); err != nil {
		t.Fatal(err)
	}
	actor, _ := st.ActorByName(ctx, "wigy")
	srv, err := New(st, actor, Options{Work: workflow.New(st)})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	token := get(t, ts.URL+"/changes")
	for _, page := range []string{"/", "/projects/1", "/projects/1/planning", "/projects/1/planning/questions", "/projects/1/specs",
		"/projects/1/milestones", "/projects/1/decisions", "/projects/1/jobs", "/projects/1/work", "/projects/1/workflows",
		"/projects/1/testing", "/projects/1/releases", "/projects/1/cron"} {
		body := get(t, ts.URL+page)
		if !strings.Contains(body, "<main data-live>") || !strings.Contains(body, `data-changes="`+token+`"`) {
			t.Errorf("%s isn't live", page)
		}
	}
	// Editing pages refresh only the sidebar.
	for _, page := range []string{"/projects/1/docs/vision", "/projects/1/settings", "/projects/1/work/new"} {
		body := get(t, ts.URL+page)
		if strings.Contains(body, "data-live>") || !strings.Contains(body, "data-nav-url=") {
			t.Errorf("%s should refresh only its sidebar", page)
		}
	}
	// Showing pages changes nothing, or they would refresh forever.
	if now := get(t, ts.URL+"/changes"); now != token {
		t.Errorf("reading pages changed the token from %s to %s", token, now)
	}

	nav := get(t, ts.URL+"/projects/1/nav?tab=work")
	if !strings.Contains(nav, `href="/projects/1/work" class="active"`) || strings.Contains(nav, "<main") {
		t.Errorf("sidebar: %s", nav)
	}
	if strings.Contains(nav, "count-badge") {
		t.Errorf("a new project has nothing to count: %s", nav)
	}
	res, err := http.PostForm(ts.URL+"/projects/1/work", url.Values{"type": {"feature"}, "title": {"Live pages"}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if now := get(t, ts.URL+"/changes"); now == token {
		t.Error("a new work item didn't change the token")
	}
	if nav := get(t, ts.URL+"/projects/1/nav?tab=work"); !strings.Contains(nav, "count-badge") {
		t.Errorf("the sidebar doesn't count the new item: %s", nav)
	}
}
