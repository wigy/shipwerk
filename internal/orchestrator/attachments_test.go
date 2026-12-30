package orchestrator

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

// The coding agent gets the files an app sent with the request behind the
// spec, in a folder outside the worktree that is gone afterwards.
func TestCoderGetsRequestFiles(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	item, _, err := e.st.CreateAppRequest(ctx, store.WorkItem{ProjectID: 1, Type: "bug", Title: "Stuck", DescriptionMD: "Stuck."},
		store.AppRequest{Ref: "1", Files: []store.RequestFile{{Name: "state-10.json", Content: []byte(`{"seq":10}`)}}}, "specs", e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	w, err := e.st.WorkItem(ctx, 1, item)
	if err != nil {
		t.Fatal(err)
	}
	writer, _ := e.st.Agent(ctx, "module_to_specs")
	run, err := e.st.StartRun(ctx, 1, writer, 0, e.wigy.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.ApplyWorkItemSpecs(ctx, w, run, writer.ActorID, []store.Spec{{Title: "Unstick", BodyMD: "Do it."}}, nil, "Fine.", "", 0, 0); err != nil {
		t.Fatal(err)
	}
	specs, _ := e.st.ModuleSpecs(ctx, 1, w.SpecModuleKey())
	if len(specs) != 1 {
		t.Fatalf("%d specs", len(specs))
	}
	// The file is read while the agent runs.
	e.agentModes(t, "coder", "attached")
	e.agentModes(t, "reviewer", "approve")
	j := e.settle(t, e.createJob(t, specs[0]), time.Minute)
	p := e.prompt("coder")
	m := regexp.MustCompile("They are in `([^`]+)`").FindStringSubmatch(p)
	if m == nil || !strings.Contains(p, "- state-10.json (10 bytes)") || !strings.Contains(p, "never commit them") {
		t.Fatalf("prompt %s", p)
	}
	if _, err := os.Stat(m[1]); !os.IsNotExist(err) {
		t.Errorf("the folder is still there: %v", err)
	}
	if j.Summary != "read 10" || j.Commits != 1 {
		t.Errorf("summary %q, %d commits, %s %s", j.Summary, j.Commits, j.Status, j.Reason)
	}

	// A spec nobody's app asked for has none.
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	e.settle(t, e.createJob(t, e.approvedSpec(t, "plain", "Plain")), time.Minute)
	if strings.Contains(e.prompt("coder"), "Files from the request") {
		t.Error("files without a request")
	}
}
