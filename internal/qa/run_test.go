package qa

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/browser"
	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
)

type fakeRunner struct {
	replies, prompts []string
	system, tools    string
	attached         string // request/state-10.json in its folder
}

func (f *fakeRunner) RunAgentMCP(ctx context.Context, agent store.Agent, dir, system, tools, mcpConfig, prompt string, logf func(string, ...any)) (orchestrator.AgentResult, error) {
	f.prompts, f.system, f.tools = append(f.prompts, prompt), system, tools
	b, _ := os.ReadFile(filepath.Join(dir, requestDir, "state-10.json"))
	f.attached = string(b)
	r := orchestrator.AgentResult{Result: f.replies[0]}
	r.Usage.InputTokens = 5
	f.replies = f.replies[1:]
	return r, nil
}

// An agent that gives up without having tried is sent back once, and the
// app's testing guide comes from the commit under test.
func TestRunTriesAgain(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SeedExample(ctx); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("bash", "-c", `cd "$0" && git init -q r && cd r && printf 'test:\n  guide: Register at /join.\n' > shipwerk.yml &&
		git add . && git -c user.name=t -c user.email=t@example.com commit -qm c && git rev-parse HEAD`, dir).Output()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddRepository(ctx, store.Repository{ProjectID: 1, Name: "app", URL: "https://github.com/o/app", DefaultBranch: "main",
		LocalPath: filepath.Join(dir, "r")}, 1); err != nil {
		t.Fatal(err)
	}
	dep := store.Deployment{ProjectID: 1, Env: store.EnvQA, Repository: "app", Commit: strings.TrimSpace(string(out)), URL: "http://qa"}
	gaveUp := `{"results":[{"spec":7,"passed":false,"untestable":true,"notes":"no account"}],"summary":"No."}`
	tried := `{"results":[{"spec":7,"passed":false,"untestable":true,"tried":"registered, no such card","notes":"no card"}],"summary":"No."}`
	for _, c := range []struct {
		replies []string
		runs    int
		want    string
	}{{[]string{gaveUp, tried}, 2, tried}, {[]string{gaveUp, gaveUp}, 2, gaveUp}, {[]string{tried}, 1, tried}} {
		f := &fakeRunner{replies: c.replies}
		tester := &Tester{Store: st, Runs: runctl.New(st), Runner: f, Browser: &browser.Browser{Server: "mcp", Chromium: "chromium"}}
		id, err := tester.TestJob(ctx, store.Job{ProjectID: 1, SpecID: 7, SpecTitle: "Card", SpecTest: "1. Play it."}, dep, 1)
		if err != nil {
			t.Fatal(err)
		}
		var r store.Run
		for range 200 {
			if r, err = st.Run(ctx, id); err != nil || r.Status != "running" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if r.Status != "done" || r.Response != c.want || len(f.prompts) != c.runs {
			t.Fatalf("%s %q after %d runs (%v)", r.Status, r.Response, len(f.prompts), err)
		}
		if !strings.Contains(f.prompts[0], "Register at /join.") || c.runs == 2 && !strings.Contains(f.prompts[1], "without saying what you tried") {
			t.Errorf("prompts %q", f.prompts)
		}
		if !strings.Contains(f.tools, "mcp__browser2__browser_file_upload") || !strings.Contains(f.system, "## How to work") {
			t.Errorf("tools %s", f.tools)
		}
	}
	// The files of the request behind an item are in the agent's folder.
	item, _, err := st.CreateAppRequest(ctx, store.WorkItem{ProjectID: 1, Type: "bug", Title: "Stuck", DescriptionMD: "Stuck."},
		store.AppRequest{Ref: "1", Files: []store.RequestFile{{Name: "state-10.json", Content: []byte("seq 10")}}}, "specs", 1)
	if err != nil {
		t.Fatal(err)
	}
	w, err := st.WorkItem(ctx, 1, item)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeRunner{replies: []string{tried}}
	id, err := (&Tester{Store: st, Runs: runctl.New(st), Runner: f}).Test(ctx, w, dep, []store.Spec{{ID: 7, TestMD: "1. Look."}}, 1)
	if err != nil {
		t.Fatal(err)
	}
	for range 200 {
		if r, err := st.Run(ctx, id); err != nil || r.Status != "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(f.prompts) != 1 || !strings.Contains(f.prompts[0], "- state-10.json (6 bytes)") || f.attached != "seq 10" {
		t.Errorf("attached %q, prompts %q", f.attached, f.prompts)
	}
	a, _ := st.Agent(ctx, AgentKey)
	if strings.Contains(a.SystemPrompt, "Do not change any data") || !strings.Contains(a.SystemPrompt, "Never test against other hosts.") {
		t.Errorf("stored prompt: %s", a.SystemPrompt)
	}
}

// The live server isn't a playground.
func TestPromptProduction(t *testing.T) {
	p := JobPrompt(store.Job{SpecTest: "x"}, store.Deployment{Env: store.EnvProduction, URL: "http://p"}, "")
	if !strings.Contains(p, "the live server") || strings.Contains(p, "test server") || strings.Contains(p, "How to test this app") {
		t.Error(p)
	}
}
