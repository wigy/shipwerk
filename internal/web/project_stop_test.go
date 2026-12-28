package web

import (
	"strconv"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

func TestStopProject(t *testing.T) {
	e := newEnv(t, Options{SpecRunner: specAgent(`{"questions":[{"question":"Which format?"}]}`)})
	e.plan(t, "a")
	home := e.ts.URL + "/projects/1"
	if p := get(t, home); !strings.Contains(p, ">STOP<") || strings.Contains(p, "project-stopped") {
		t.Fatal("no STOP button on a running project")
	}
	if res, _ := e.post(t, "/projects/1/stop", nil); res.StatusCode != 303 {
		t.Fatalf("stop: %d", res.StatusCode)
	}
	p := get(t, home)
	if strings.Contains(p, ">STOP<") || strings.Contains(p, `action="/projects/1/planning/runs"`) || !strings.Contains(p, "<strong>Stopped.</strong>") ||
		!strings.Contains(p, "wigy stopped this project") || !strings.Contains(p, `action="/projects/1/start"`) {
		t.Errorf("stopped page:\n%s", p)
	}
	if !strings.Contains(get(t, e.ts.URL+"/"), "pill-stopped") {
		t.Error("not marked in the project list")
	}
	mods, _ := e.st.Modules(t.Context(), 1)
	for _, path := range []string{"/projects/1/planning/specs", "/projects/1/modules/" + strconv.FormatInt(mods[0].ID, 10) + "/implement"} {
		if _, body := e.post(t, path, nil); !strings.Contains(body, "this project is stopped") {
			t.Errorf("%s wasn't refused", path)
		}
	}
	if res, _ := e.post(t, "/projects/1/start", nil); res.StatusCode != 303 {
		t.Fatalf("start: %d", res.StatusCode)
	}
	if p := get(t, home); !strings.Contains(p, ">STOP<") || !strings.Contains(p, `action="/projects/1/planning/runs"`) {
		t.Error("not started again")
	}
	if pr, _ := e.st.Project(t.Context(), 1); pr != (store.Project{ID: 1, Name: pr.Name, Description: pr.Description}) {
		t.Errorf("%+v", pr)
	}
}
