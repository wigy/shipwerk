package importer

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

	"github.com/wigy/shipwerk/internal/checkout"
	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
)

const goodReply = `{
  "vision": {"source": "found", "files": ["README.md", " "], "markdown": "# Shop\n\nSells things."},
  "modules": [
    {"key": "Cart", "title": "Cart", "summary": "Holds items.", "description": "In cart.go.", "status": "complete"},
    {"key": "payments", "title": "Payments", "summary": "Takes money.", "description": "Promised in the README.", "status": "planned"}
  ],
  "relations": [{"from": "payments", "to": "cart", "kind": "uses"}],
  "test_commands": {"shop": "go test ./...", "other": ""},
  "questions": [{"question": "Which payment provider?", "reason": "decides the payments module"}]
}`

func TestParse(t *testing.T) {
	res, err := Parse(goodReply)
	if err != nil {
		t.Fatal(err)
	}
	if res.VisionSource != VisionFound || len(res.VisionFiles) != 1 || res.VisionFiles[0] != "README.md" || res.Vision != "# Shop\n\nSells things." {
		t.Errorf("vision: %+v", res)
	}
	if len(res.Plan.Modules) != 2 || res.Plan.Modules[0].Key != "cart" || res.Plan.Modules[0].Status != "complete" || res.Plan.Modules[1].Status != "planned" {
		t.Errorf("modules: %+v", res.Plan.Modules)
	}
	if len(res.Plan.Relations) != 1 || len(res.Plan.Questions) != 1 {
		t.Errorf("relations, questions: %+v", res.Plan)
	}
	if len(res.TestCmds) != 1 || res.TestCmds["shop"] != "go test ./..." {
		t.Errorf("test commands: %v", res.TestCmds)
	}

	for reply, want := range map[string]string{
		`{"vision": {"source": "found", "markdown": ""}, "modules": [{"key": "a", "title": "A", "status": "complete"}]}`:     "no vision",
		`{"vision": {"source": "invented", "markdown": "x"}, "modules": [{"key": "a", "title": "A", "status": "complete"}]}`: "neither",
		`{"vision": {"source": "sketched", "markdown": "x"}, "modules": [{"key": "a", "title": "A", "status": "done"}]}`:     `module "a" has status "done"`,
		`{"vision": {"source": "sketched", "markdown": "x"}, "modules": []}`:                                                 "no modules",
	} {
		if _, err := Parse(reply); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%s) = %v, want %q", reply, err, want)
		}
	}
}

// fakeAgent answers with the next reply and records the prompts and the
// files it could read.
type fakeAgent struct {
	mu      sync.Mutex
	replies []string
	prompts []string
	files   []string
}

func (f *fakeAgent) RunAgent(ctx context.Context, agent store.Agent, dir, system, tools, prompt string, logf func(string, ...any)) (orchestrator.AgentResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, path)
			f.files = append(f.files, rel)
		}
		return nil
	})
	f.prompts = append(f.prompts, prompt)
	var res orchestrator.AgentResult
	if tools != Tools || !strings.Contains(system, "## Output format") {
		return res, errors.New("wrong tools or system prompt")
	}
	if len(f.replies) == 0 {
		return res, errors.New("no reply queued")
	}
	res.Result, f.replies = f.replies[0], f.replies[1:]
	return res, nil
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func waitRun(t *testing.T, st *store.Store, projectID int64) store.Run {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if active, _ := st.ActiveRuns(context.Background(), projectID); len(active) == 0 {
			runs, _ := st.AgentRuns(context.Background(), projectID, AgentKey, 1)
			return runs[0]
		}
	}
	t.Fatal("the run did not end")
	return store.Run{}
}

// An import clones the repository, lets the agent read it and stores the
// vision, the modules with their status, the test command and questions.
// An unusable reply is sent back once.
func TestImport(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	upstream := filepath.Join(tmp, "upstream")
	git(t, tmp, "init", "-q", "-b", "main", upstream)
	os.WriteFile(filepath.Join(upstream, "README.md"), []byte("# Shop\n\nSells things."), 0o644)
	os.WriteFile(filepath.Join(upstream, "cart.go"), []byte("package shop"), 0o644)
	git(t, upstream, "add", ".")
	git(t, upstream, "commit", "-qm", "first")

	st, err := store.Open(ctx, filepath.Join(tmp, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	actor, _ := st.ActorByName(ctx, "wigy")
	pid, err := st.CreateProject(ctx, "Shop", "Sells things", actor.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddRepository(ctx, store.Repository{ProjectID: pid, Name: "shop", URL: "file://" + upstream, DefaultBranch: "main"}, actor.ID); err != nil {
		t.Fatal(err)
	}

	agent := &fakeAgent{replies: []string{"I read it all.", goodReply}}
	l := &Launcher{Store: st, Runs: runctl.New(st), Runner: agent, Checkouts: &checkout.Checkouts{Store: st, Dir: filepath.Join(tmp, "repos")}}
	if _, err := l.Start(ctx, pid, actor.ID); err != nil {
		t.Fatal(err)
	}
	if run := waitRun(t, st, pid); run.Status != "done" {
		t.Fatalf("run: %s %s", run.Status, run.Error)
	}

	repos, _ := st.Repositories(ctx, pid)
	if want := filepath.Join(tmp, "repos", "p1-shop"); repos[0].LocalPath != want || repos[0].TestCmd != "go test ./..." {
		t.Errorf("repository: %+v", repos[0])
	}
	if strings.Join(agent.files, ",") != "README.md,cart.go,README.md,cart.go" {
		t.Errorf("the agent read %v", agent.files)
	}
	if !strings.Contains(agent.prompts[0], "# Project\n\nShop\n\nSells things") || !strings.Contains(agent.prompts[0], "- shop: main at commit ") {
		t.Errorf("prompt:\n%s", agent.prompts[0])
	}
	if !strings.Contains(agent.prompts[1], "# Your previous reply\n\nI read it all.") {
		t.Errorf("retry prompt:\n%s", agent.prompts[1])
	}
	c, _ := st.ContextByName(ctx, "vision")
	if d, _ := st.Document(ctx, pid, c); d.BodyMD != "# Shop\n\nSells things.\n" || d.UpdatedBy != "importer" {
		t.Errorf("vision: %q by %s", d.BodyMD, d.UpdatedBy)
	}
	mods, _ := st.Modules(ctx, pid)
	if len(mods) != 2 || mods[0].Key != "cart" || mods[0].Status != "complete" || mods[1].Status != "planned" {
		t.Errorf("modules: %+v", mods)
	}
	if qs, _ := st.Questions(ctx, pid, store.TopicPlanning); len(qs) != 1 || qs[0].AskedBy != "importer" {
		t.Errorf("questions: %+v", qs)
	}

	// Again: the checkout is reused, and a vision someone wrote is kept.
	if err := st.SaveDocument(ctx, pid, c.ID, actor.ID, "Ours."); err != nil {
		t.Fatal(err)
	}
	agent.replies = []string{strings.Replace(goodReply, `"status": "planned"`, `"status": "in_progress"`, 1)}
	if _, err := l.Start(ctx, pid, actor.ID); err != nil {
		t.Fatal(err)
	}
	if run := waitRun(t, st, pid); run.Status != "done" {
		t.Fatalf("second run: %s %s", run.Status, run.Error)
	}
	if d, _ := st.Document(ctx, pid, c); d.BodyMD != "Ours." {
		t.Errorf("vision replaced: %q", d.BodyMD)
	}
	if mods, _ := st.Modules(ctx, pid); mods[1].Status != "in_progress" {
		t.Errorf("modules: %+v", mods)
	}
}

// A repository that can't be cloned fails the run; a project without
// repositories is refused.
func TestImportFailures(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(tmp, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	actor, _ := st.ActorByName(ctx, "wigy")
	pid, _ := st.CreateProject(ctx, "Shop", "", actor.ID)
	l := &Launcher{Store: st, Runs: runctl.New(st), Runner: &fakeAgent{}, Checkouts: &checkout.Checkouts{Store: st, Dir: filepath.Join(tmp, "repos")}}
	var invalid store.ValidationError
	if _, err := l.Start(ctx, pid, actor.ID); !errors.As(err, &invalid) {
		t.Fatalf("no repositories: %v", err)
	}
	st.AddRepository(ctx, store.Repository{ProjectID: pid, Name: "shop", URL: "file://" + filepath.Join(tmp, "missing"), DefaultBranch: "main"}, actor.ID)
	if _, err := l.Start(ctx, pid, actor.ID); err != nil {
		t.Fatal(err)
	}
	if run := waitRun(t, st, pid); run.Status != "failed" || !strings.Contains(run.Error, "cloning shop: git clone:") {
		t.Fatalf("run: %s %q", run.Status, run.Error)
	}
	if entries, _ := os.ReadDir(filepath.Join(tmp, "repos")); len(entries) != 0 {
		t.Errorf("a failed clone left %v", entries)
	}
	if _, err := (&Launcher{Store: st, Runs: runctl.New(st)}).Start(ctx, pid, actor.ID); !errors.As(err, new(ProviderError)) {
		t.Errorf("no runner: %v", err)
	}
}
