package web

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/store"
	"github.com/wigy/shipwerk/internal/workflow"
)

func TestWorkflowsPage(t *testing.T) {
	ctx := context.Background()
	e := workEnv(t)
	body := get(t, e.ts.URL+"/projects/1/workflows")
	for _, want := range []string{"Feature workflow", "Bug workflow", "Nothing waits for approval", "When there is nothing to change", `data-autosave-url="/projects/1/checkpoints/nothing_to_change"`, `value="specs" checked`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}

	// Save: approval after coding for features.
	res, _ := e.post(t, "/projects/1/workflows/feature", url.Values{"approval": {"specs", "coding", "qa"}})
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %s", res.Status)
	}
	flows, _ := e.srv.opts.Work.Workflows(ctx, 1)
	if st := flows[0].Stages[1]; !st.ApprovalAfter || st.Source != workflow.SourceProject || st.UpdatedBy != "wigy" {
		t.Fatalf("coding approval not saved: %+v", st)
	}
	if body := get(t, e.ts.URL+"/projects/1/workflows"); !strings.Contains(body, "changed for this project") || !strings.Contains(body, "set by wigy") {
		t.Error("page doesn't show the change")
	}
	// Invalid: approval after the last stage.
	res, body = e.post(t, "/projects/1/workflows/bug", url.Values{"approval": {"release"}})
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "last stage") {
		t.Errorf("invalid save: %s", res.Status)
	}
	if res, _ := e.post(t, "/projects/1/workflows/chore", nil); res.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("unknown type: %s", res.Status)
	}
	// Reset.
	if res, _ := e.post(t, "/projects/1/workflows/feature", url.Values{"action": {"reset"}}); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("reset: %s", res.Status)
	}
	if rows, _ := e.st.WorkflowApprovals(ctx, 1); len(rows) != 0 {
		t.Fatalf("reset left %+v", rows)
	}

	// An item waiting for approval is listed and approved from the page,
	// once.
	id, err := e.srv.opts.Work.Create(ctx, store.WorkItem{ProjectID: 1, Type: store.WorkFeature, Title: "Export <csv>"}, true, e.actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.srv.opts.Work.Tick(ctx) // every stage is manual here: specs starts running
	e.act(t, id, "succeed", "")
	w := e.item(t, id)
	if w.State != store.WorkApproval {
		t.Fatalf("item at %s/%s", w.Stage, w.State)
	}
	body = get(t, e.ts.URL+"/projects/1/workflows")
	if !strings.Contains(body, "Export &lt;csv&gt;") || !strings.Contains(body, `value="approve"`) {
		t.Fatal("waiting item not listed")
	}
	if !strings.Contains(get(t, e.ts.URL+"/projects/1/specs"), `title="1 waiting for approval"`) {
		t.Error("sidebar lacks the approval count")
	}
	form := url.Values{"event": {"approve"}, "version": {strconv.Itoa(w.Version)}, "back": {"workflows"}}
	res, _ = e.post(t, "/projects/1/work/"+strconv.FormatInt(id, 10)+"/actions", form)
	if res.StatusCode != http.StatusSeeOther || !strings.HasSuffix(res.Header.Get("Location"), "/workflows#approvals") {
		t.Fatalf("approve: %s %s", res.Status, res.Header.Get("Location"))
	}
	after := e.item(t, id)
	if after.Stage != "coding" {
		t.Fatalf("not approved: %s/%s", after.Stage, after.State)
	}
	hist, _ := e.st.WorkTransitions(ctx, id)
	if last := hist[len(hist)-1]; last.Event != "approve" || last.Actor != "wigy" {
		t.Errorf("approval recorded as %+v", last)
	}
	// The same approval again changes nothing and says why.
	res, body = e.post(t, "/projects/1/work/"+strconv.FormatInt(id, 10)+"/actions", form)
	if res.StatusCode != http.StatusConflict || !strings.Contains(body, "changed meanwhile") {
		t.Errorf("second approval: %s", res.Status)
	}
	if again := e.item(t, id); again.Version != after.Version {
		t.Error("second approval changed the item")
	}
}

func TestProjectCheckpointSettings(t *testing.T) {
	ctx := context.Background()
	e := workEnv(t)
	put := func(key, mode string) int {
		req, _ := http.NewRequest(http.MethodPut, e.ts.URL+"/projects/1/checkpoints/"+key, strings.NewReader(url.Values{"mode": {mode}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	body := get(t, e.ts.URL+"/projects/1/settings")
	if !strings.Contains(body, `id="cp-review"`) || !strings.Contains(body, "Global (Agent)") {
		t.Fatal("project settings lack the checkpoints")
	}
	if code := put("review", "none"); code != http.StatusNoContent {
		t.Fatalf("override: %d", code)
	}
	if c, _ := e.st.ProjectCheckpoint(ctx, 1, "review"); c.Mode != "none" || !c.Overridden {
		t.Fatalf("not overridden: %+v", c)
	}
	if g, _ := e.st.Checkpoint(ctx, "review"); g.Mode != "agent" {
		t.Error("the project's choice changed the global mode")
	}
	if body := get(t, e.ts.URL+"/projects/1/settings"); !strings.Contains(body, "set for this project by wigy") {
		t.Error("page doesn't show the override")
	}
	if code := put("review", "auto"); code != http.StatusUnprocessableEntity {
		t.Errorf("invalid mode: %d", code)
	}
	if code := put("nope", "human"); code != http.StatusNotFound {
		t.Errorf("unknown checkpoint: %d", code)
	}
	if code := put("review", "inherit"); code != http.StatusNoContent {
		t.Fatalf("inherit: %d", code)
	}
	if c, _ := e.st.ProjectCheckpoint(ctx, 1, "review"); c.Overridden || c.Mode != "agent" {
		t.Fatalf("still overridden: %+v", c)
	}
}
