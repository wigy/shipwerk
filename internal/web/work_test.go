package web

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/workflow"
)

func workEnv(t *testing.T) *testEnv {
	t.Helper()
	e := newEnv(t, Options{})
	e.srv.opts.Work = workflow.New(e.st) // every stage manual
	return e
}

func (e *testEnv) item(t *testing.T, id int64) store.WorkItem {
	t.Helper()
	w, err := e.st.WorkItem(context.Background(), 1, id)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func (e *testEnv) act(t *testing.T, id int64, event, comment string) (*http.Response, string) {
	t.Helper()
	w := e.item(t, id)
	return e.post(t, "/projects/1/work/"+strconv.FormatInt(id, 10)+"/actions", url.Values{
		"event": {event}, "comment": {comment}, "version": {strconv.Itoa(w.Version)}})
}

func TestCreateWorkItems(t *testing.T) {
	e := workEnv(t)
	res, body := e.post(t, "/projects/1/work", url.Values{"type": {"bug"}, "title": {"  "}})
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "needs a title") {
		t.Fatalf("empty title: %d", res.StatusCode)
	}
	res, _ = e.post(t, "/projects/1/work", url.Values{"type": {"bug"}, "title": {"Crash on save"},
		"description": {"1. Save\r\n2. Crash"}, "start": {"1"}})
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/projects/1/work/1" {
		t.Fatalf("create: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	w := e.item(t, 1)
	if w.Type != store.WorkBug || w.State != store.WorkReady || w.DescriptionMD != "1. Save\n2. Crash" {
		t.Fatalf("%+v", w)
	}
	e.post(t, "/projects/1/work", url.Values{"type": {"feature"}, "title": {"Export"}})
	if w := e.item(t, 2); w.State != store.WorkNew {
		t.Fatalf("not started: %s", w.State)
	}
	list := get(t, e.ts.URL+"/projects/1/work")
	if !strings.Contains(list, "Crash on save") || !strings.Contains(list, "Export") {
		t.Error("list lacks items")
	}
	if l := get(t, e.ts.URL+"/projects/1/work?type=bug"); strings.Contains(l, "Export") {
		t.Error("type filter")
	}
	if l := get(t, e.ts.URL+"/projects/1/work?state=new"); strings.Contains(l, "Crash on save") {
		t.Error("state filter")
	}
}

func TestSummaryReportBugButton(t *testing.T) {
	e := workEnv(t)
	page := get(t, e.ts.URL+"/projects/1")
	feature := strings.Index(page, `href="/projects/1/work/new"`)
	bug := strings.Index(page, `href="/projects/1/work/new?type=bug"`)
	launch := strings.Index(page, `action="/projects/1/planning/runs"`)
	if feature < 0 || bug < feature || launch < bug || !strings.Contains(page, "Report a bug") {
		t.Fatalf("summary page lacks the Report a bug button after New feature: %d %d %d", feature, bug, launch)
	}
	form := get(t, e.ts.URL+"/projects/1/work/new?type=bug")
	if !strings.Contains(form, "Report a bug") || !strings.Contains(form, `value="bug" checked`) {
		t.Error("bug form")
	}
}

func TestWorkActions(t *testing.T) {
	e := workEnv(t)
	ctx := context.Background()
	id, err := e.srv.opts.Work.Create(ctx, store.WorkItem{ProjectID: 1, Type: store.WorkFeature, Title: "Export"}, true, e.actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	page := get(t, e.ts.URL+"/projects/1/work/1")
	if !strings.Contains(page, `value="pause"`) || strings.Contains(page, `value="approve"`) {
		t.Error("ready item's actions")
	}
	e.srv.opts.Work.Tick(ctx) // specs is manual here: running, waiting for a report
	page = get(t, e.ts.URL+"/projects/1/work/1")
	if !strings.Contains(page, `value="succeed"`) || !strings.Contains(page, "Manual stage") {
		t.Fatal("manual stage report not offered")
	}
	if res, _ := e.act(t, id, workflow.EvApprove, ""); res.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("approve while running: %d", res.StatusCode)
	}
	e.act(t, id, workflow.EvSucceed, "")
	if w := e.item(t, id); w.State != store.WorkApproval {
		t.Fatalf("after report: %s", w.State)
	}
	if res, body := e.act(t, id, workflow.EvReject, ""); res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "comment is required") {
		t.Fatalf("reject without comment: %d", res.StatusCode)
	}
	e.act(t, id, workflow.EvReject, "Smaller please")
	for _, ev := range []string{workflow.EvPause, workflow.EvResume} {
		if res, _ := e.act(t, id, ev, ""); res.StatusCode != http.StatusSeeOther {
			t.Fatalf("%s: %d", ev, res.StatusCode)
		}
	}
	// A stale form changes nothing.
	w := e.item(t, id)
	res, body := e.post(t, "/projects/1/work/1/actions", url.Values{"event": {"cancel"}, "version": {strconv.Itoa(w.Version - 1)}})
	if res.StatusCode != http.StatusConflict || !strings.Contains(body, "changed meanwhile") || e.item(t, id).State == store.WorkCancelled {
		t.Fatalf("stale: %d", res.StatusCode)
	}
	if res, _ := e.act(t, id, workflow.EvCancel, ""); res.StatusCode != http.StatusSeeOther || e.item(t, id).State != store.WorkCancelled {
		t.Fatal("cancel")
	}
	page = get(t, e.ts.URL+"/projects/1/work/1")
	if !strings.Contains(page, "Smaller please") || strings.Contains(page, `name="event"`) {
		t.Error("history lacks the comment, or a cancelled item offers actions")
	}
}

func TestWorkItemNotFound(t *testing.T) {
	e := workEnv(t)
	e.srv.opts.Work.Create(context.Background(), store.WorkItem{ProjectID: 1, Type: store.WorkBug, Title: "x"}, false, e.actor.ID)
	for _, path := range []string{"/projects/2/work/1", "/projects/1/work/9", "/projects/1/work/abc"} {
		res, err := http.Get(e.ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", path, res.StatusCode)
		}
	}
	if res, _ := e.post(t, "/projects/2/work/1/actions", url.Values{"event": {"start"}, "version": {"1"}}); res.StatusCode != http.StatusNotFound {
		t.Errorf("action in another project: %d", res.StatusCode)
	}
}

func TestWorkItemEscaping(t *testing.T) {
	e := workEnv(t)
	ctx := context.Background()
	id, _ := e.srv.opts.Work.Create(ctx, store.WorkItem{ProjectID: 1, Type: store.WorkFeature,
		Title: `<script>alert(1)</script>`, DescriptionMD: "<img src=x onerror=alert(2)>\n\n**bold**"}, true, e.actor.ID)
	e.srv.opts.Work.Tick(ctx)
	e.act(t, id, workflow.EvSucceed, "")
	e.act(t, id, workflow.EvReject, `<b onmouseover=alert(3)>no</b>`)
	for _, page := range []string{get(t, e.ts.URL+"/projects/1/work/1"), get(t, e.ts.URL+"/projects/1/work")} {
		for _, bad := range []string{"<script>alert", "<img src=x", "<b onmouseover"} {
			if strings.Contains(page, bad) {
				t.Errorf("unescaped %q", bad)
			}
		}
	}
	if !strings.Contains(get(t, e.ts.URL+"/projects/1/work/1"), "<strong>bold</strong>") {
		t.Error("Markdown not rendered")
	}
}

// A question about a work item is found from the board's link to the specs
// page, and stops counting once the item is finished.
func TestWorkItemQuestionsOnSpecsPage(t *testing.T) {
	e := workEnv(t)
	ctx := context.Background()
	id, err := e.srv.opts.Work.Create(ctx, store.WorkItem{ProjectID: 1, Type: store.WorkFeature, Title: "Export"}, true, e.actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := e.st.Agent(ctx, "module_to_specs")
	if err != nil {
		t.Fatal(err)
	}
	run, err := e.st.StartRun(ctx, 1, writer, 0, e.actor.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.ApplyWorkItemSpecs(ctx, e.item(t, id), run, writer.ActorID, nil,
		[]store.Question{{Question: "Which format?"}}, "", "", 0, 0); err != nil {
		t.Fatal(err)
	}
	open := func() (project, overview int) {
		t.Helper()
		c, err := e.st.ProjectCounts(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		o, err := e.st.Overview(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return c.OpenQuestions, o.Projects[0].OpenQuestions
	}
	if p, o := open(); p != 1 || o != 1 {
		t.Fatalf("open questions: %d, overview %d", p, o)
	}
	if board := get(t, e.ts.URL+"/projects/1"); !strings.Contains(board, `<a href="/projects/1/specs">1 question to answer</a>`) {
		t.Error("the board doesn't link to the question")
	}
	if page := get(t, e.ts.URL+"/projects/1/specs"); !strings.Contains(page, `<a href="/projects/1/work/1"><strong>Export</strong></a>`) ||
		!strings.Contains(page, "1 open") {
		t.Error("the specs page doesn't show the item's question")
	}

	e.act(t, id, workflow.EvCancel, "")
	if w := e.item(t, id); w.State != store.WorkCancelled {
		t.Fatalf("cancel: %s", w.State)
	}
	if p, o := open(); p != 0 || o != 0 {
		t.Errorf("after cancel: %d, overview %d", p, o)
	}
	if page := get(t, e.ts.URL+"/projects/1/specs"); strings.Contains(page, "1 open") {
		t.Error("a cancelled item's question still shows")
	}
}

// An item whose job waits for a person offers the job's actions itself.
func TestWorkItemJobWaits(t *testing.T) {
	e := workEnv(t)
	ctx := t.Context()
	o := orchestrator.New(e.st, runctl.New(e.st), t.TempDir())
	o.Shutdown(ctx) // act without running steps
	e.srv.opts.Orchestrator = o
	id, err := e.srv.opts.Work.Create(ctx, store.WorkItem{ProjectID: 1, Type: store.WorkBug, Title: "Celeborn"}, true, e.actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.srv.opts.Work.Tick(ctx)
	writer, _ := e.st.Agent(ctx, "module_to_specs")
	run, err := e.st.StartRun(ctx, 1, writer, 0, e.actor.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.ApplyWorkItemSpecs(ctx, e.item(t, id), run, writer.ActorID, []store.Spec{{Title: "Play it", BodyMD: "Plan"}}, nil, "A bug", "", 0, 0); err != nil {
		t.Fatal(err)
	}
	e.act(t, id, workflow.EvSucceed, "") // a bug's specs need no approval
	e.srv.opts.Work.Tick(ctx)
	if w := e.item(t, id); w.Stage != workflow.StageCoding || w.State != store.WorkRunning {
		t.Fatalf("item is in %s %s", w.Stage, w.State)
	}
	sps, _ := e.st.WorkItemSpecs(ctx, 1, id)
	first, err := e.st.CreateJob(ctx, 1, sps[0].ID, 1, e.actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.Cancel(ctx, 1, first, e.actor.ID); err != nil {
		t.Fatal(err)
	}
	job, err := e.st.CreateJob(ctx, 1, sps[0].ID, 1, e.actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	path := "/projects/1/work/" + strconv.FormatInt(id, 10)
	has(t, "waiting-job", get(t, e.ts.URL+path), false)
	e.st.UpdateJob(ctx, job, store.JobFields{"disputed_by": "ci_rerun"})
	e.st.BeginStep(ctx, job)
	if _, err := e.st.EndStep(ctx, job, e.actor.ID, store.StepEnd{Status: store.JobWaiting, Stage: store.StageCI,
		Reason: "CI failed again.", Kind: "wait"}); err != nil {
		t.Fatal(err)
	}
	page := get(t, e.ts.URL+path)
	// The newest job's, not the cancelled one's.
	for _, want := range []string{`action="` + jobURL(1, job) + `/actions"`, `value="skip_ci"`, `value="retry"`, `value="send_back"`, `value="cancel"`} {
		has(t, want, page, true)
	}
	res, body := e.post(t, jobURL(1, job)+"/actions", url.Values{"action": {"skip_ci"}, "back": {"work/" + strconv.FormatInt(id, 10)}})
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != path {
		t.Fatalf("skip CI: %d %s %s", res.StatusCode, res.Header.Get("Location"), body)
	}
	if j, _ := e.st.Job(ctx, 1, job); j.Status != store.JobQueued {
		t.Errorf("job is %s", j.Status)
	}
	has(t, "waiting-job", get(t, e.ts.URL+path), false)
}
