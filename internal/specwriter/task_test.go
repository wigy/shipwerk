package specwriter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
)

func TestTask(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	upstream, checkout := filepath.Join(tmp, "upstream"), filepath.Join(tmp, "checkout")
	run(t, tmp, "git", "init", "-q", "-b", "main", upstream)
	os.WriteFile(filepath.Join(upstream, "main.go"), []byte("package main"), 0o644)
	run(t, upstream, "git", "add", ".")
	run(t, upstream, "git", "commit", "-qm", "first")
	run(t, tmp, "git", "clone", "-q", upstream, checkout)
	st, err := store.Open(ctx, filepath.Join(tmp, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SeedExample(ctx); err != nil {
		t.Fatal(err)
	}
	who, _ := st.ActorByName(ctx, "wigy")
	repos, err := st.Repositories(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range repos {
		if err := st.SetCheckout(ctx, r.ID, checkout, ""); err != nil {
			t.Fatal(err)
		}
	}
	spec := `{"title":"Close the hole","summary":"s","plan":"## Goal\nx\n\n## Automated tests\ny","testing":"Open the page."}`
	agent := &fakeAgent{replies: []string{
		`{"specs":[],"questions":[]}`, // no report: sent back
		`{"report":"One hole.","specs":[` + spec + `],"questions":[]}`,
		`{"report":"All fine.","specs":[],"questions":[]}`,
	}}
	var after []string
	l := &Launcher{Store: st, Runs: runctl.New(st), Runner: agent, After: func(_ context.Context, _ int64, key string) { after = append(after, key) }}
	advisories := "GO-1"
	task := Task{Key: "cron:7", Title: "Audit", Body: "Audit the code.", Prepare: func(_ context.Context, dir string) (string, string) {
		if _, err := os.Stat(filepath.Join(dir, "main.go")); err != nil {
			t.Error(err)
		}
		return "Tool says GO-1.", advisories
	}}
	res, err := l.Task(ctx, 1, task, who.ID)
	if err != nil || res.Specs != 1 || res.Report != "One hole." || res.Seen == "" {
		t.Fatalf("%+v, %v", res, err)
	}
	for _, want := range []string{"# Your task: Audit", "Audit the code.", "Tool says GO-1."} {
		if !strings.Contains(agent.calls[0].prompt, want) {
			t.Errorf("no %q in the prompt", want)
		}
	}
	if s := agent.calls[0].system; !strings.Contains(s, `"report"`) || !strings.Contains(s, "both are empty arrays") {
		t.Errorf("system: %s", s)
	}
	specs, err := st.ModuleSpecs(ctx, 1, "cron:7")
	if err != nil || len(specs) != 1 || specs[0].Status != "waiting_approval" || specs[0].ModuleTitle != "Audit" || len(after) != 1 {
		t.Fatalf("specs %+v, after %v, %v", specs, after, err)
	}
	// Approved, it starts on its own as a module's would.
	if err := st.DecideSpec(ctx, 1, specs[0].ID, "approve", "", specs[0].Version, who.ID); err != nil {
		t.Fatal(err)
	}
	next, err := st.NextSpecs(ctx)
	if err != nil || len(next) != 1 || next[0].ID != specs[0].ID {
		t.Errorf("next specs %+v, %v", next, err)
	}

	task.Seen = res.Seen
	if res, err := l.Task(ctx, 1, task, who.ID); err != nil || !res.Unchanged || len(agent.calls) != 2 {
		t.Errorf("the same code: %+v, %v, %d calls", res, err, len(agent.calls))
	}
	advisories = "GO-1 GO-2"
	res, err = l.Task(ctx, 1, task, who.ID)
	if err != nil || res.Unchanged || res.Specs != 0 || res.Report != "All fine." || len(after) != 1 {
		t.Errorf("finding nothing: %+v, %v", res, err)
	}
	if !strings.Contains(agent.calls[2].prompt, "Close the hole") {
		t.Error("the earlier spec isn't in the prompt")
	}
	if _, err := st.StopProject(ctx, 1, who.ID); err != nil {
		t.Fatal(err)
	}
	task.Seen = ""
	if _, err := l.Task(ctx, 1, task, who.ID); !errors.Is(err, store.ErrProjectStopped) {
		t.Errorf("stopped project: %v", err)
	}
}
