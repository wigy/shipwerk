package specwriter

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/agentkit"
	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/planner"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
)

// fakeAgent answers with the next reply and records what it was given and
// the files it could read.
type fakeAgent struct {
	mu      sync.Mutex
	replies []string
	calls   []agentCall
}

type agentCall struct {
	system, tools, prompt string
	files                 map[string]string
}

func (f *fakeAgent) RunAgent(ctx context.Context, agent store.Agent, dir, system, tools, prompt string, logf func(string, ...any)) (orchestrator.AgentResult, error) {
	files := map[string]string{}
	filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(path)
			rel, _ := filepath.Rel(dir, path)
			files[rel] = string(b)
		}
		return nil
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, agentCall{system, tools, prompt, files})
	var res orchestrator.AgentResult
	if len(f.replies) == 0 {
		return res, errors.New("no reply queued")
	}
	res.Result, f.replies = f.replies[0], f.replies[1:]
	res.Usage.InputTokens, res.Usage.OutputTokens = 10, 5
	return res, nil
}

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
}

// The spec writer reads a fresh copy of the default branch, and an unusable
// reply is sent back once.
func TestLauncherReadsTheCode(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	upstream, checkout := filepath.Join(tmp, "upstream"), filepath.Join(tmp, "checkout")
	os.MkdirAll(filepath.Join(upstream, "web"), 0o755)
	run(t, tmp, "git", "init", "-q", "-b", "main", upstream)
	os.WriteFile(filepath.Join(upstream, "web", "work.html"), []byte("<a>Report a bug</a>"), 0o644)
	run(t, upstream, "git", "add", ".")
	run(t, upstream, "git", "commit", "-qm", "first")
	run(t, tmp, "git", "clone", "-q", upstream, checkout)
	// Merged after the checkout last fetched: the copy must have it.
	os.WriteFile(filepath.Join(upstream, "CLAUDE.md"), []byte("Read me first."), 0o644)
	run(t, upstream, "git", "add", ".")
	run(t, upstream, "git", "commit", "-qm", "second")
	// Uncommitted work in the checkout stays out.
	os.WriteFile(filepath.Join(checkout, "scratch.txt"), []byte("x"), 0o644)

	st, err := store.Open(ctx, filepath.Join(tmp, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SeedExample(ctx); err != nil {
		t.Fatal(err)
	}
	wigy, _ := st.ActorByName(ctx, "wigy")
	repos, _ := st.Repositories(ctx, 1)
	r := repos[0]
	r.LocalPath = checkout
	if err := st.UpdateRepository(ctx, r, wigy.ID); err != nil {
		t.Fatal(err)
	}
	plannerAgent, _ := st.Agent(ctx, planner.AgentKey)
	pr, _ := st.StartRun(ctx, 1, plannerAgent, 0, wigy.ID, "p")
	if err := st.ApplyPlan(ctx, 1, pr, plannerAgent.ActorID,
		store.Plan{Modules: []store.Module{{Key: "web", Title: "Web"}}}, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	mods, _ := st.Modules(ctx, 1)

	agent := &fakeAgent{replies: []string{"I looked around.", `{"specs":[{"title":"Button","plan":"Add it.\n\n## Automated tests\n\nA page test.","manual_test":"Click it."}]}`}}
	l := &Launcher{Store: st, Runs: runctl.New(st), Runner: agent}
	runID, err := l.Module(ctx, 1, mods[0], wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if active, _ := st.ActiveRuns(ctx, 1); len(active) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the run did not end")
		}
	}
	runs, _ := st.Runs(ctx, 1, 1)
	if runs[0].ID != runID || runs[0].Status != "done" {
		t.Fatalf("run: %+v", runs[0])
	}
	if !strings.Contains(runs[0].Request, "copied when the run starts") {
		t.Errorf("recorded prompt:\n%s", runs[0].Request)
	}
	specs, _ := st.ModuleSpecs(ctx, 1, "web")
	if len(specs) != 1 || specs[0].Title != "Button" {
		t.Fatalf("specs: %+v", specs)
	}

	if len(agent.calls) != 2 {
		t.Fatalf("%d calls", len(agent.calls))
	}
	first, second := agent.calls[0], agent.calls[1]
	if first.tools != Tools || !strings.Contains(first.system, "## The code") || !strings.Contains(first.system, `"specs"`) {
		t.Errorf("system or tools: %q\n%s", first.tools, first.system)
	}
	if first.files["web/work.html"] != "<a>Report a bug</a>" || first.files["CLAUDE.md"] != "Read me first." {
		t.Errorf("code copy: %v", first.files)
	}
	if _, ok := first.files["scratch.txt"]; ok {
		t.Error("uncommitted file copied")
	}
	for name := range first.files {
		if strings.HasPrefix(name, ".git") {
			t.Errorf("git metadata copied: %s", name)
		}
	}
	if !strings.Contains(first.prompt, "# Code\n\n- shipwerk: main at commit ") || !strings.Contains(first.prompt, "in the working directory; no test command is set") {
		t.Errorf("prompt's code section:\n%s", first.prompt)
	}
	if !strings.Contains(second.prompt, "# Your previous reply\n\nI looked around.") {
		t.Errorf("retry prompt:\n%s", second.prompt)
	}
}

// Without an agent checkout the agent is told there is no code.
func TestSnapshotWithoutCheckout(t *testing.T) {
	c, err := agentkit.Snapshot(context.Background(), []store.Repository{{Name: "app", DefaultBranch: "main"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Remove()
	if len(c.Notes) != 1 || !strings.Contains(c.Notes[0], "app: no code available (the repository has no agent checkout)") {
		t.Fatalf("%q", c.Notes)
	}
	p := Prompt(Input{})
	if !strings.Contains(p, "No code is available") {
		t.Fatalf("prompt:\n%s", p)
	}
}

// A server that can't run workspace agents refuses before recording a run.
func TestLauncherWithoutRunner(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.SeedExample(ctx)
	l := &Launcher{Store: st, Runs: runctl.New(st)}
	var perr ProviderError
	if _, err := l.Module(ctx, 1, store.Module{Key: "x"}, 1); !errors.As(err, &perr) {
		t.Fatalf("%v", err)
	}
}

// Two unusable replies fail the run with the reason, and the project's test
// level is in the prompt and enforced.
func TestLauncherUnusableTwice(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.SeedExample(ctx)
	noTests := `{"specs":[{"title":"A","plan":"Do it.","manual_test":"Look."}]}`
	agent := &fakeAgent{replies: []string{noTests, noTests}}
	l := &Launcher{Store: st, Runs: runctl.New(st), Runner: agent}
	if _, err := l.Module(ctx, 1, store.Module{Key: "x", Title: "X"}, 1); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if active, _ := st.ActiveRuns(ctx, 1); len(active) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the run did not end")
		}
	}
	runs, _ := st.Runs(ctx, 1, 1)
	if runs[0].Status != "failed" || !strings.Contains(runs[0].Error, `unusable reply: spec 1 (A) has no "## Automated tests" section`) {
		t.Fatalf("run: %s %q", runs[0].Status, runs[0].Error)
	}
	if p := agent.calls[0].prompt; !strings.Contains(p, "# Automated tests\n\nThe project requires unit tests:") || !strings.Contains(p, "the first spec sets it up") {
		t.Errorf("prompt:\n%s", p)
	}
}
