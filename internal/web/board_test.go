package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
)

// lane returns the board's section of one lane.
func lane(t *testing.T, page, key string) string {
	t.Helper()
	_, rest, ok := strings.Cut(page, `id="lane-`+key+`"`)
	if !ok {
		t.Fatalf("no lane %s", key)
	}
	sec, _, _ := strings.Cut(rest, "</section>")
	return sec
}

func has(t *testing.T, where, text string, want bool) {
	t.Helper()
	if strings.Contains(text, where) != want {
		t.Errorf("%q in the lane: want %v\n%s", where, want, text)
	}
}

func TestBoardSpecs(t *testing.T) {
	e := newEnv(t, Options{})
	ctx := t.Context()
	if p := get(t, e.ts.URL+"/projects/1"); !strings.Contains(p, "There is no plan yet") || !strings.Contains(p, "Nothing needs you.") {
		t.Error("empty board")
	}
	e.plan(t, "a", "b")
	sps := e.specs(t, "b", "Second")
	sps = append(sps, e.specs(t, "a", "First", "Undecided")...)
	for _, sp := range sps[:2] {
		if err := e.st.DecideSpec(ctx, 1, sp.ID, store.SpecApprove, "", 0, e.actor.ID); err != nil {
			t.Fatal(err)
		}
	}
	p := get(t, e.ts.URL+"/projects/1")
	ready := lane(t, p, "ready")
	if a, b := strings.Index(ready, "First"), strings.Index(ready, "Second"); a < 0 || b < a || strings.Contains(ready, "Undecided") {
		t.Errorf("ready isn't in the plan's order:\n%s", ready)
	}
	has(t, "Undecided", lane(t, p, "approve"), true)
	if !strings.Contains(p, "1 spec to approve") || !strings.Contains(p, "0 of 2 modules complete") {
		t.Error("what needs a person, or the modules, aren't told")
	}
	// Once merged or marked, a spec is off the board's Ready lane.
	if err := e.st.DecideSpec(ctx, 1, sps[0].ID, "implemented", "", 0, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	has(t, "Second", lane(t, get(t, e.ts.URL+"/projects/1"), "ready"), false)
	if !strings.Contains(get(t, e.ts.URL+"/projects/1/summary"), "Modules complete") {
		t.Error("no summary page")
	}
}

func TestBoardJobs(t *testing.T) {
	e, j := qaJob(t)
	ctx := t.Context()
	board := e.ts.URL + "/projects/1"
	qa := lane(t, get(t, board), "qa")
	for _, want := range []string{"Rename things", "Deployed. Test it.", `href="http://127.0.0.1:8081"`, `value="accept_test"`, `/projects/1/testing/`} {
		has(t, want, qa, true)
	}
	res, body := e.post(t, jobURL(1, j.ID)+"/actions", url.Values{"action": {"accept_test"}, "back": {"board"}})
	if res.StatusCode != 303 || res.Header.Get("Location") != "/projects/1" {
		t.Fatalf("accept: %d %s %s", res.StatusCode, res.Header.Get("Location"), body)
	}
	end := func(e2 store.StepEnd) string {
		t.Helper()
		e.st.BeginStep(ctx, j.ID)
		if _, err := e.st.EndStep(ctx, j.ID, e.actor.ID, e2); err != nil {
			t.Fatal(err)
		}
		return get(t, board)
	}
	p := end(store.StepEnd{Status: store.JobFailed, Stage: store.StageMerge, Reason: "no luck", Kind: "fail"})
	has(t, "Failed: no luck", lane(t, p, "merge"), true)
	has(t, `value="retry"`, lane(t, p, "merge"), true)
	has(t, "Rename things", lane(t, p, "ready"), false)

	if err := e.st.ResumeJob(ctx, 1, j.ID, e.actor.ID, "", nil, "again"); err != nil {
		t.Fatal(err)
	}
	p = end(store.StepEnd{Status: store.JobDone, Stage: store.StageDone, Kind: "done"})
	has(t, "Rename things", lane(t, p, "merged"), true)
	if !strings.Contains(p, "Nothing needs you.") || !strings.Contains(p, "No job is moving.") {
		t.Error("a merged job still counts")
	}
}
