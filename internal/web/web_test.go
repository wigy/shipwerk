package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/workflow"
)

// Every link on the main pages must resolve (catches template path mistakes).
func TestPageLinksResolve(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	actor, _ := st.ActorByName(ctx, "wigy")
	srv, err := New(st, actor, Options{Work: workflow.New(st)})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	href := regexp.MustCompile(`href="(/[^"#]*)"`)
	for _, page := range []string{"/", "/projects/1", "/projects/1/planning", "/projects/1/planning/questions", "/settings",
		"/projects/1/docs/vision", "/projects/1/milestones", "/projects/1/milestones/1", "/projects/1/decisions", "/projects/1/decisions/1",
		"/projects/1/settings", "/projects/1/specs", "/projects/1/workflows", "/settings/checkpoints", "/projects/1/jobs", "/overview", "/projects/1/work", "/projects/1/work/new"} {
		body := get(t, ts.URL+page)
		for _, m := range href.FindAllStringSubmatch(body, -1) {
			if res, err := http.Get(ts.URL + m[1]); err != nil || res.StatusCode != 200 {
				t.Errorf("%s links to %s: %v %v", page, m[1], res.Status, err)
			}
		}
	}
}

func get(t *testing.T, url string) string {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("GET %s: %s", url, res.Status)
	}
	b, _ := io.ReadAll(res.Body)
	return string(b)
}
