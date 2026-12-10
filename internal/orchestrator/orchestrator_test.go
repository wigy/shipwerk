package orchestrator

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
)

// fakeClaude stands in for the Claude Code CLI. It records its arguments and
// prompt, then behaves according to mode: "commit" writes and commits a file,
// "dirty" leaves an uncommitted file, "nothing" changes nothing, "sleep"
// waits to be cancelled.
const fakeClaude = `#!/bin/sh
printf '%s\n' "$@" > "$FAKE_DIR/args"
cat > "$FAKE_DIR/prompt"
pwd > "$FAKE_DIR/cwd"
echo '{"type":"system","subtype":"init"}'
echo '{"type":"assistant","message":{"content":[{"type":"text","text":"Working on it"},{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}]}}'
echo '{"type":"user","message":{"content":[{"type":"tool_result","is_error":true,"content":"boom"}]}}'
case "$FAKE_MODE" in
commit) echo hi > feature.txt && git add feature.txt && git commit -q -m "Add feature" ;;
dirty) echo hi > left.txt ;;
sleep) sleep 30 ;;
esac
echo '{"type":"result","subtype":"success","is_error":false,"result":"Added the feature.","num_turns":3,"total_cost_usd":0.25,"usage":{"input_tokens":10,"output_tokens":20}}'
`

type env struct {
	st       *store.Store
	o        *Orchestrator
	checkout string
	fake     string
	wigy     store.Actor
}

func setup(t *testing.T) env {
	t.Helper()
	ctx := context.Background()
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com", "GIT_CONFIG_GLOBAL": "/dev/null"} {
		t.Setenv(k, v)
	}
	dir := t.TempDir()
	checkout := filepath.Join(dir, "checkout")
	for _, args := range [][]string{{"init", "-q", "-b", "main", checkout},
		{"-C", checkout, "commit", "-q", "--allow-empty", "-m", "init"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	fake := filepath.Join(dir, "claude")
	if err := os.WriteFile(fake, []byte(fakeClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_DIR", dir)

	st, err := store.Open(ctx, filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	wigy, _ := st.ActorByName(ctx, "wigy")
	repos, _ := st.Repositories(ctx, 1)
	r := repos[0]
	r.LocalPath = checkout
	if err := st.UpdateRepository(ctx, r, wigy.ID); err != nil {
		t.Fatal(err)
	}
	o := New(st, runctl.New(st), filepath.Join(dir, "worktrees"))
	o.Claude = fake
	return env{st: st, o: o, checkout: checkout, fake: fake, wigy: wigy}
}

// approvedSpec writes and approves a spec for a module named key.
func (e env) approvedSpec(t *testing.T, key, title string) store.Spec {
	t.Helper()
	ctx := context.Background()
	writer, _ := e.st.Agent(ctx, "module_to_specs")
	planner, _ := e.st.Agent(ctx, "vision_to_plan")
	mods, _ := e.st.Modules(ctx, 1)
	var m store.Module
	for _, x := range mods {
		if x.Key == key {
			m = x
		}
	}
	if m.ID == 0 {
		mods = append(mods, store.Module{Key: key, Title: key})
		pr, err := e.st.StartRun(ctx, 1, planner, 0, e.wigy.ID, "p")
		if err != nil {
			t.Fatal(err)
		}
		if err := e.st.ApplyPlan(ctx, 1, pr, planner.ActorID, store.Plan{Modules: mods}, "", 0, 0); err != nil {
			t.Fatal(err)
		}
		mods, _ = e.st.Modules(ctx, 1)
		for _, x := range mods {
			if x.Key == key {
				m = x
			}
		}
	}
	run, err := e.st.StartRun(ctx, 1, writer, m.ID, e.wigy.ID, "p")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.ApplySpecs(ctx, 1, run, writer.ActorID, m, []store.Spec{{Title: title, BodyMD: "Do it."}}, nil, "", 0, 0); err != nil {
		t.Fatal(err)
	}
	specs, _ := e.st.ModuleSpecs(ctx, 1, key)
	sp := specs[len(specs)-1]
	if err := e.st.DecideSpec(ctx, 1, sp.ID, store.SpecApprove, "", 0, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
	return sp
}

func (e env) runJob(t *testing.T, mode string, sp store.Spec) store.Job {
	t.Helper()
	ctx := context.Background()
	t.Setenv("FAKE_MODE", mode)
	id, err := e.st.CreateJob(ctx, 1, sp.ID, 1, e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.o.Dispatch(ctx)
	e.o.Wait()
	j, err := e.st.Job(ctx, 1, id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestJobCommits(t *testing.T) {
	e := setup(t)
	sp := e.approvedSpec(t, "store", "Add the feature: now!")
	j := e.runJob(t, "commit", sp)
	if j.Status != store.JobDone || j.Commits != 1 || j.Summary != "Added the feature." || j.CostUSD != 0.25 {
		t.Fatalf("job: %+v", j)
	}
	if j.Branch != "shipwerk/job-1-add-the-feature-now" || !strings.Contains(j.Diffstat, "feature.txt") {
		t.Fatalf("branch %q diffstat %q", j.Branch, j.Diffstat)
	}
	for _, want := range []string{"Worktree ", "▶ Bash go test ./...", "✗ tool error: boom", "💬 Working on it", "Done: 1 commit(s)"} {
		if !strings.Contains(j.Log, want) {
			t.Errorf("log lacks %q:\n%s", want, j.Log)
		}
	}
	cwd, _ := os.ReadFile(filepath.Join(filepath.Dir(e.fake), "cwd"))
	if strings.TrimSpace(string(cwd)) != j.Worktree {
		t.Errorf("agent ran in %s, worktree %s", cwd, j.Worktree)
	}
	prompt, _ := os.ReadFile(filepath.Join(filepath.Dir(e.fake), "prompt"))
	if !strings.Contains(string(prompt), "# Spec to implement: Add the feature: now!") {
		t.Errorf("prompt: %s", prompt)
	}
	args, _ := os.ReadFile(filepath.Join(filepath.Dir(e.fake), "args"))
	for _, want := range []string{"dontAsk", AllowedTools, "--append-system-prompt", "--strict-mcp-config"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("args lack %q", want)
		}
	}
	// The branch exists in the agent checkout; its own branch is untouched.
	if out, err := exec.Command("git", "-C", e.checkout, "log", "--oneline", "main").Output(); err != nil || strings.Count(string(out), "\n") != 1 {
		t.Errorf("main changed: %s %v", out, err)
	}
	if err := exec.Command("git", "-C", e.checkout, "rev-parse", "--verify", j.Branch).Run(); err != nil {
		t.Errorf("branch missing: %v", err)
	}
	runs, _ := e.st.Runs(context.Background(), 1, 10)
	if runs[0].Status != "done" || runs[0].AgentKey != AgentKey {
		t.Errorf("run: %+v", runs[0])
	}
}

func TestJobLeftoversAndNoCommits(t *testing.T) {
	e := setup(t)
	j := e.runJob(t, "dirty", e.approvedSpec(t, "a", "A"))
	if j.Status != store.JobDone || j.Commits != 1 || !strings.Contains(j.Log, "uncommitted") {
		t.Fatalf("dirty: %+v", j)
	}
	j = e.runJob(t, "nothing", e.approvedSpec(t, "b", "B"))
	if j.Status != store.JobFailed || j.Error != "the agent made no commits" {
		t.Fatalf("nothing: %+v", j)
	}
}

func TestOneJobPerModuleAndQueue(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	sp1 := e.approvedSpec(t, "store", "One")
	sp2 := e.approvedSpec(t, "store", "Two")
	sp3 := e.approvedSpec(t, "web", "Three")
	t.Setenv("FAKE_MODE", "sleep")
	j1, err := e.st.CreateJob(ctx, 1, sp1.ID, 1, e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.CreateJob(ctx, 1, sp2.ID, 1, e.wigy.ID); err != store.ErrModuleBusy {
		t.Fatalf("second job for module: %v", err)
	}
	j3, err := e.st.CreateJob(ctx, 1, sp3.ID, 1, e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The coding agent runs one job at a time by default: j3 waits.
	e.o.Dispatch(ctx)
	if j, _ := e.st.Job(ctx, 1, j3); j.Status != store.JobQueued {
		t.Fatalf("j3 %s, want queued", j.Status)
	}
	if ok, err := e.o.Cancel(ctx, 1, j1); !ok || err != nil {
		t.Fatalf("cancel: %v %v", ok, err)
	}
	// Cancelling j1 frees the slot; j3 starts, and we cancel it too.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if j, _ := e.st.Job(ctx, 1, j3); j.Status == store.JobRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("queued job did not start")
		}
	}
	e.o.Cancel(ctx, 1, j3)
	e.o.Wait()
	for _, id := range []int64{j1, j3} {
		if j, _ := e.st.Job(ctx, 1, id); j.Status != store.JobCancelled {
			t.Errorf("job %d: %s", id, j.Status)
		}
	}
	// The module is free again.
	if _, err := e.st.CreateJob(ctx, 1, sp2.ID, 1, e.wigy.ID); err != nil {
		t.Fatalf("after cancel: %v", err)
	}
}

func TestCreateJobRequiresApproval(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	sp := e.approvedSpec(t, "store", "One")
	e.st.DecideSpec(ctx, 1, sp.ID, store.SpecReopen, "", 0, e.wigy.ID)
	e.st.DecideSpec(ctx, 1, sp.ID, store.SpecReject, "no", 0, e.wigy.ID)
	if _, err := e.st.CreateJob(ctx, 1, sp.ID, 1, e.wigy.ID); err == nil {
		t.Fatal("job for rejected spec")
	}
}

func TestShutdownStopsRunningJobs(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	t.Setenv("FAKE_MODE", "sleep")
	id, err := e.st.CreateJob(ctx, 1, e.approvedSpec(t, "store", "One").ID, 1, e.wigy.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.o.Dispatch(ctx)
	start := time.Now()
	e.o.Shutdown(ctx)
	j, _ := e.st.Job(ctx, 1, id)
	if j.Status != store.JobFailed || j.Error != "server stopped during the job" || time.Since(start) > 10*time.Second {
		t.Fatalf("after shutdown: %s %q in %s", j.Status, j.Error, time.Since(start))
	}
}
