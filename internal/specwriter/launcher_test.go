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
	if err := st.SetCheckout(ctx, r.ID, checkout, ""); err != nil {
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
	if len(c.Notes) != 1 || !strings.Contains(c.Notes[0], "app: no code available (the repository isn't cloned yet)") {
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

// When the QA server is a QA Runner and the repository has no
// shipwerk.yml, the first spec must create it; once one is written, other
// runs are told so; with the file in the code, specs keep it up to date.
func TestLauncherRunnerManifest(t *testing.T) {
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
	st.SeedExample(ctx)
	wigy, _ := st.ActorByName(ctx, "wigy")
	repos, _ := st.Repositories(ctx, 1)
	st.SetCheckout(ctx, repos[0].ID, checkout, "")
	if err := st.SetProjectCheckpoint(ctx, 1, "automated_tests", "none", wigy.ID); err != nil {
		t.Fatal(err)
	}
	specRun := func(key string, replies ...string) (agentCall, store.Run) {
		t.Helper()
		agent := &fakeAgent{replies: replies}
		l := &Launcher{Store: st, Runs: runctl.New(st), Runner: agent}
		if _, err := l.Module(ctx, 1, store.Module{Key: key, Title: key}, wigy.ID); err != nil {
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
		return agent.calls[0], runs[0]
	}
	feature := `{"specs":[{"title":"Feature","plan":"Do it.","manual_test":"Look."}]}`

	// No QA Runner: no section.
	if call, _ := specRun("a", feature); strings.Contains(call.prompt, "shipwerk.yml") {
		t.Errorf("QA Runner section without a QA Runner:\n%s", call.prompt)
	}

	tg := store.DeployTarget{ProjectID: 1, Env: store.EnvQA, Kind: store.TargetRunner, RepositoryID: repos[0].ID,
		RunnerAPI: "https://qa.example.com", RunnerToken: "secret"}
	if err := st.SetDeployTarget(ctx, tg, wigy.ID); err != nil {
		t.Fatal(err)
	}
	call, r := specRun("b", feature, feature)
	if r.Status != "failed" || !strings.Contains(r.Error, "spec 1 (Feature) doesn't write shipwerk.yml") {
		t.Errorf("run: %s %q", r.Status, r.Error)
	}
	if !strings.Contains(call.prompt, "# QA Runner") || !strings.Contains(call.prompt, "has no shipwerk.yml with a service section yet") || strings.Contains(call.prompt, "its plan adds that to the seed") || !strings.Contains(call.prompt, "version: 1") {
		t.Errorf("prompt:\n%s", call.prompt)
	}
	_, r = specRun("b", `{"specs":[{"title":"Build and run it on QA Runner","summary":"Adds shipwerk.yml and a Dockerfile.","plan":"Write them.","manual_test":"Deploy."},`+
		`{"title":"Feature","plan":"Do it.","manual_test":"Look."}]}`)
	if r.Status != "done" {
		t.Fatalf("run: %s %q", r.Status, r.Error)
	}

	// Another module's run is told which spec creates it, and may write
	// specs without it.
	call, r = specRun("c", feature)
	if r.Status != "done" || !strings.Contains(call.prompt, `The spec "Build and run it on QA Runner" writes shipwerk.yml's service section: don't write it again.`) {
		t.Errorf("run %s %q, prompt:\n%s", r.Status, r.Error, call.prompt)
	}

	// Merged: the code has it.
	os.WriteFile(filepath.Join(upstream, "shipwerk.yml"), []byte("version: 1\nservice:\n  port: 80\n"), 0o644)
	run(t, upstream, "git", "add", ".")
	run(t, upstream, "git", "commit", "-qm", "manifest")
	specs, _ := st.ModuleSpecs(ctx, 1, "b")
	for _, sp := range specs {
		if sp.Title == "Build and run it on QA Runner" {
			if err := st.DecideSpec(ctx, 1, sp.ID, "approve", "", sp.Version, wigy.ID); err != nil {
				t.Fatal(err)
			}
			if err := st.DecideSpec(ctx, 1, sp.ID, "implemented", "", sp.Version+1, wigy.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	call, r = specRun("d", feature)
	if r.Status != "done" || !strings.Contains(call.prompt, "The repository has shipwerk.yml with a service section.") || !strings.Contains(call.prompt, "its plan adds that to the seed") {
		t.Errorf("run %s %q, prompt:\n%s", r.Status, r.Error, call.prompt)
	}
}

// An empty repository (just created) has no shipwerk.yml; without a
// checkout nobody knows.
func TestSettleManifestEmptyRepository(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	upstream, checkout := filepath.Join(tmp, "upstream"), filepath.Join(tmp, "checkout")
	run(t, tmp, "git", "init", "-q", "--bare", "-b", "main", upstream)
	run(t, tmp, "git", "clone", "-q", upstream, checkout)
	repos := []store.Repository{{Name: "app", LocalPath: checkout, DefaultBranch: "main"}}
	code, err := agentkit.Snapshot(ctx, repos)
	if err != nil {
		t.Fatal(err)
	}
	defer code.Remove()
	m := &RunnerManifest{Repository: "app"}
	settleManifest(ctx, m, code, repos)
	if m.Have != ManifestMissing || !m.MustCreate() {
		t.Errorf("empty repository: %+v", m)
	}
	m = &RunnerManifest{Repository: "app"}
	settleManifest(ctx, m, agentkit.Code{}, []store.Repository{{Name: "app"}})
	if m.Have != "" || m.MustCreate() {
		t.Errorf("no checkout: %+v", m)
	}
}

// With answer_questions automatic, the spec writer's suggestions are the
// answers: new questions at once, older open ones before the next run,
// which is told to write every spec on its suggestions.
func TestLauncherAutoAnswers(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.SeedExample(ctx)
	wigy, _ := st.ActorByName(ctx, "wigy")
	st.SetProjectCheckpoint(ctx, 1, "automated_tests", "none", wigy.ID)
	specRun := func(replies ...string) agentCall {
		t.Helper()
		agent := &fakeAgent{replies: replies}
		l := &Launcher{Store: st, Runs: runctl.New(st), Runner: agent}
		if _, err := l.Module(ctx, 1, store.Module{Key: "x", Title: "X"}, wigy.ID); err != nil {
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
		return agent.calls[0]
	}
	asked := `{"specs":[],"questions":[{"question":"How long are records kept?","suggestion":"30 days."},{"question":"Colour?"}]}`
	if call := specRun(asked); strings.Contains(call.prompt, "# Your questions") {
		t.Error("told of automatic answers while they are human")
	}
	qs, _ := st.SourceQuestions(ctx, 1, store.TopicSpecs, store.SourceModule, "x")
	if len(qs) != 2 || qs[0].Answer != "" {
		t.Fatalf("answered while human: %+v", qs)
	}

	if err := st.SetProjectCheckpoint(ctx, 1, "answer_questions", "auto", wigy.ID); err != nil {
		t.Fatal(err)
	}
	call := specRun(`{"specs":[{"title":"Keep","plan":"Keep them.","manual_test":"Look."}],"questions":[{"question":"Who may delete?","suggestion":"Admins only."}]}`)
	if !strings.Contains(call.prompt, "# Your questions\n\nThis project answers your questions") ||
		!strings.Contains(call.prompt, "Q: How long are records kept?\nA (spec-writer): 30 days.") {
		t.Errorf("prompt:\n%s", call.prompt)
	}
	qs, _ = st.SourceQuestions(ctx, 1, store.TopicSpecs, store.SourceModule, "x")
	got := map[string]string{}
	for _, q := range qs {
		got[q.Question] = q.Answer
		if q.Answer != "" && !q.AutoAnswered() {
			t.Errorf("%q not marked as answered automatically: %+v", q.Question, q)
		}
	}
	if got["How long are records kept?"] != "30 days." || got["Who may delete?"] != "Admins only." || got["Colour?"] != "" {
		t.Errorf("answers: %v", got)
	}
}

// A manifest with only what Shipwerk writes doesn't tell a QA Runner how to
// run the app; one under the old name does.
func TestSettleManifestNeedsService(t *testing.T) {
	for _, c := range []struct {
		file, body, have string
		old              bool
	}{
		{"shipwerk.yml", "version: 1\nproject:\n  name: App\n", ManifestMissing, false},
		{"shipwerk.yml", "version: 1\nservice:\n  port: 80\n", ManifestPresent, false},
		{"qa-runner.yml", "version: 1\nservice:\n  port: 80\n", ManifestPresent, true},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, c.file), []byte(c.body), 0o644); err != nil {
			t.Fatal(err)
		}
		m := &RunnerManifest{Repository: "app"}
		settleManifest(context.Background(), m, agentkit.Code{Repos: map[string]string{"app": dir}}, nil)
		if m.Have != c.have || m.OldName != c.old {
			t.Errorf("%s %q: %+v", c.file, c.body, m)
		}
	}
}

// The spec writer builds the testing steps on the repositories' own guides.
func TestTestGuides(t *testing.T) {
	a, b, none := t.TempDir(), t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(a, "shipwerk.yml"), []byte("test:\n  guide: Register at /join.\n"), 0o644)
	os.WriteFile(filepath.Join(b, "shipwerk.yml"), []byte("test:\n  guide: POST /api/test/position.\n"), 0o644)
	if g := testGuides(agentkit.Code{Repos: map[string]string{"a": a}}); g != "Register at /join." {
		t.Errorf("%q", g)
	}
	g := testGuides(agentkit.Code{Repos: map[string]string{"b": b, "a": a, "none": none}})
	if g != "### a\n\nRegister at /join.\n\n### b\n\nPOST /api/test/position." {
		t.Errorf("%q", g)
	}
	for _, tests := range []string{"none", "unit"} {
		p := Prompt(Input{ManualTesting: true, AutomatedTests: tests, TestGuide: g})
		if !strings.Contains(p, "## The app's testing guide") || !strings.Contains(p, "POST /api/test/position.") {
			t.Errorf("%s: no guide in the prompt", tests)
		}
	}
}
