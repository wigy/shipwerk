package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

func TestReportedTestCmd(t *testing.T) {
	for reply, want := range map[string]string{
		"Done.\n\nTest command: `npm ci && npm test`":        "npm ci && npm test",
		"- **Test command:** `go test ./...` (all packages)": "go test ./...",
		"Test command: `old`\nTest command: `new`":           "new",
		"Test command: run it the usual way":                 "",
		"Test command: `none`":                               "",
		"I ran the test command `go test`.":                  "",
	} {
		if got := reportedTestCmd(reply); got != want {
			t.Errorf("%q: %q, want %q", reply, got, want)
		}
	}
}

func TestDetectTestCmd(t *testing.T) {
	const pkg = `{"scripts":{"test":"vitest run"}}`
	for _, c := range []struct {
		files map[string]string
		want  string
	}{
		{nil, ""},
		{map[string]string{"go.mod": "module x"}, "go test ./..."},
		{map[string]string{"go.mod": "module x", "Makefile": "build:\n\ntest: build\n\tgo test ./...\n"}, "make test"},
		{map[string]string{"go.mod": "module x", "Makefile": "test := 1\n"}, "go test ./..."},
		{map[string]string{"package.json": pkg, "package-lock.json": "{}"}, "npm ci && npm test"},
		{map[string]string{"package.json": `{"scripts":{"test":"echo \"Error: no test specified\" && exit 1"}}`}, ""},
		{map[string]string{"package.json": pkg, "go.mod": "module x"}, ""}, // ambiguous
	} {
		dir := t.TempDir()
		for name, body := range c.files {
			os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644)
		}
		if got := detectTestCmd(dir); got != c.want {
			t.Errorf("%v: %q, want %q", c.files, got, c.want)
		}
	}
}

// clearTestCmd leaves the repository without a test command.
func (e env) clearTestCmd(t *testing.T) {
	t.Helper()
	repos, _ := e.st.Repositories(context.Background(), 1)
	r := repos[0]
	r.TestCmd = ""
	if err := e.st.UpdateRepository(context.Background(), r, e.wigy.ID); err != nil {
		t.Fatal(err)
	}
}

func (e env) testCmd() string {
	repos, _ := e.st.Repositories(context.Background(), 1)
	return repos[0].TestCmd
}

// The command the coding agent reports runs, and is saved once it passes: a
// failing one isn't kept, so the agent can correct it.
func TestTestStepSetsReportedCommand(t *testing.T) {
	e := setup(t)
	e.clearTestCmd(t)
	reply := filepath.Join(e.dir, "coder-result")
	os.WriteFile(reply, []byte("Added it.\\nTest command: `echo BROKEN; false`"), 0o644)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit") // the second attempt changes nothing: the tests run again, then the job waits
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	if j.Stage != store.StageTest || j.Status != store.JobWaiting || j.AutotestStatus != store.AutotestFailed || e.testCmd() != "" {
		t.Fatalf("broken command: %s %s %q", j.Stage, j.AutotestStatus, e.testCmd())
	}
	if p := e.prompt("coder"); !strings.Contains(p, "BROKEN") || !strings.Contains(p, "Test command: `") {
		t.Errorf("coder prompt:\n%s", p)
	}

	os.WriteFile(reply, []byte("Fixed it.\\nTest command: `true`"), 0o644)
	e.agentModes(t, "coder", "commit")
	e.act(t, id, ActSendBack, "Try again.")
	j = e.settle(t, id, time.Minute)
	if j.Stage != store.StageCI || j.AutotestStatus != store.AutotestPassed || e.testCmd() != "true" {
		t.Fatalf("working command: %s %s %q", j.Stage, j.AutotestStatus, e.testCmd())
	}
	if ev := e.events(id); !strings.Contains(ev, "Saved `true` as the test command") {
		t.Errorf("events:\n%s", ev)
	}
}

// A job already waiting for a command finds it in the code on a retry. A
// command a person set meanwhile is never replaced.
func TestTestStepDetectsCommandOnRetry(t *testing.T) {
	e := setup(t)
	e.clearTestCmd(t)
	sp := e.approvedSpec(t, "store", "One")
	e.agentModes(t, "coder", "commit")
	e.agentModes(t, "reviewer", "approve")
	id := e.createJob(t, sp)
	j := e.settle(t, id, time.Minute)
	if j.Status != store.JobWaiting || j.Stage != store.StageTest {
		t.Fatalf("%s %s %s", j.Stage, j.Status, j.Reason)
	}
	os.WriteFile(filepath.Join(j.Worktree, "Makefile"), []byte("test:\n\t@true\n"), 0o644)
	for _, args := range [][]string{{"add", "."}, {"commit", "-q", "-m", "Makefile"}} {
		if _, err := git(context.Background(), j.Worktree, args...); err != nil {
			t.Fatal(err)
		}
	}
	e.act(t, id, ActRetry, "")
	if j = e.settle(t, id, time.Minute); j.AutotestStatus != store.AutotestPassed || e.testCmd() != "make test" {
		t.Fatalf("%s %s %s %q", j.Stage, j.Status, j.Reason, e.testCmd())
	}
	if set, err := e.st.SetMissingTestCmd(context.Background(), 1, j.RepositoryID, "other", e.wigy.ID); err != nil || set || e.testCmd() != "make test" {
		t.Errorf("replaced a set command: %v %v %q", set, err, e.testCmd())
	}
}
