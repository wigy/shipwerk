package importer

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/agentkit"
	"github.com/wigy/shipwerk/internal/github"
	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
)

// ProviderError means the import agent can't run on this server.
type ProviderError struct{ Err error }

func (e ProviderError) Error() string { return "Import agent: " + e.Err.Error() }
func (e ProviderError) Unwrap() error { return e.Err }

// Runner runs a workspace agent (the orchestrator does).
type Runner interface {
	RunAgent(ctx context.Context, agent store.Agent, dir, system, tools, prompt string, logf func(string, ...any)) (orchestrator.AgentResult, error)
}

// Launcher starts import runs in the background. A run clones each
// repository that has no agent checkout yet, lets the agent read a copy of
// the default branches and stores what it found.
type Launcher struct {
	Store  *store.Store
	Runs   *runctl.Controller
	Runner Runner
	// ReposDir is where agent checkouts are cloned; default
	// ~/.local/share/shipwerk/repos.
	ReposDir string
	// Timeout bounds one run, cloning and retries included; default 30
	// minutes.
	Timeout time.Duration
}

func (l *Launcher) timeout() time.Duration {
	if l.Timeout > 0 {
		return l.Timeout
	}
	return 30 * time.Minute
}

func (l *Launcher) reposDir() (string, error) {
	if l.ReposDir != "" {
		return l.ReposDir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "shipwerk", "repos"), nil
}

// Start begins an import of the project's repositories and returns the run
// id. It refuses a project without repositories (store.ValidationError), and
// returns the refusals of runctl (active, busy, stopped).
func (l *Launcher) Start(ctx context.Context, projectID, actorID int64) (int64, error) {
	agent, err := l.Store.Agent(ctx, AgentKey)
	if err != nil {
		return 0, err
	}
	if l.Runner == nil {
		return 0, ProviderError{errors.New("this server can't run workspace agents")}
	}
	p, err := l.Store.Project(ctx, projectID)
	if err != nil {
		return 0, err
	}
	repos, err := l.Store.Repositories(ctx, projectID)
	if err != nil {
		return 0, err
	}
	if len(repos) == 0 {
		return 0, store.ValidationError("add the project's repository first: the import reads its code")
	}
	in := Input{Project: p, Repositories: repos,
		Code: []string{"(each repository's default branch is copied when the run starts)"}}
	run, err := l.Runs.Begin(context.Background(), projectID, agent, 0, actorID, Prompt(in))
	if err != nil {
		return 0, err
	}
	go func() {
		defer run.End()
		ctx, cancel := context.WithTimeout(run.Context, l.timeout())
		defer cancel()
		if err := l.run(ctx, agent, run.ID, in); err != nil {
			if errors.Is(err, store.ErrRunEnded) || errors.Is(err, context.Canceled) {
				log.Printf("import run %d (project %d) was stopped", run.ID, projectID)
			} else {
				log.Printf("import run %d (project %d): %v", run.ID, projectID, err)
			}
		}
	}()
	return run.ID, nil
}

func (l *Launcher) run(ctx context.Context, agent store.Agent, runID int64, in Input) error {
	bg := context.WithoutCancel(ctx)
	fail := func(text, msg string, inTok, outTok int) error {
		return l.Store.FailRun(bg, runID, text, msg, inTok, outTok)
	}
	for i, r := range in.Repositories {
		r, err := l.Checkout(ctx, r, agent.ActorID)
		if err != nil {
			return errors.Join(err, fail("", fmt.Sprintf("checking out %s: %v", r.Name, err), 0, 0))
		}
		in.Repositories[i] = r
	}
	code, err := agentkit.Snapshot(ctx, in.Repositories)
	if err != nil {
		return fail("", "copying the code: "+err.Error(), 0, 0)
	}
	defer code.Remove()
	in.Code = code.Notes
	prompt := Prompt(in)
	var text string
	var inTok, outTok int
	for attempt := 0; attempt < 2; attempt++ {
		res, err := l.Runner.RunAgent(ctx, agent, code.Dir, System(agent.SystemPrompt), Tools, prompt, func(string, ...any) {})
		text, inTok, outTok = res.Result, inTok+res.Usage.InputTokens, outTok+res.Usage.OutputTokens
		switch {
		case ctx.Err() != nil:
			return errors.Join(ctx.Err(), fail(text, "cancelled", inTok, outTok))
		case err != nil:
			return errors.Join(err, fail(text, err.Error(), inTok, outTok))
		case res.IsError:
			return fail(text, "the agent reported an error: "+clip(text), inTok, outTok)
		}
		out, perr := Parse(text)
		if perr == nil {
			im := store.Import{Vision: out.Vision, Plan: out.Plan, TestCmds: map[int64]string{}}
			for _, r := range in.Repositories {
				if cmd, ok := out.TestCmds[r.Name]; ok {
					im.TestCmds[r.ID] = cmd
				}
			}
			if err := l.Store.ApplyImport(ctx, in.Project.ID, runID, agent.ActorID, im, text, inTok, outTok); err != nil {
				return errors.Join(err, fail(text, "saving result: "+err.Error(), inTok, outTok))
			}
			return nil
		}
		if attempt == 1 {
			return fail(text, "unusable reply: "+perr.Error(), inTok, outTok)
		}
		prompt = Prompt(in) + "\n\n# Your previous reply\n\n" + text + "\n\nIt could not be used: " + perr.Error() +
			". Reply again with only the JSON object described in the output format."
	}
	return nil
}

// Checkout makes sure r has an agent checkout: an existing Git checkout is
// used as it is; otherwise the repository is cloned (into its local path
// when that is set and empty, else under ReposDir) and the path saved.
func (l *Launcher) Checkout(ctx context.Context, r store.Repository, actorID int64) (store.Repository, error) {
	if r.LocalPath != "" && isCheckout(ctx, r.LocalPath) {
		return r, nil
	}
	path := r.LocalPath
	if path == "" {
		dir, err := l.reposDir()
		if err != nil {
			return r, err
		}
		path = filepath.Join(dir, fmt.Sprintf("p%d-%s", r.ProjectID, r.Name))
	}
	if !isCheckout(ctx, path) {
		if entries, err := os.ReadDir(path); err == nil && len(entries) > 0 {
			return r, fmt.Errorf("%s exists and is not a Git checkout", path)
		}
		if err := clone(ctx, r.URL, path); err != nil {
			return r, err
		}
	}
	if r.LocalPath != path {
		r.LocalPath = path
		if err := l.Store.UpdateRepository(ctx, r, actorID); err != nil {
			return r, err
		}
	}
	return r, nil
}

func isCheckout(ctx context.Context, path string) bool {
	_, err := agentkit.Git(ctx, path, "rev-parse", "--git-dir")
	return err == nil
}

// clone clones url into path through a temporary sibling, so an interrupted
// clone leaves nothing behind.
func clone(ctx context.Context, url, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(path), "."+filepath.Base(path)+".clone-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, "git", "clone", "--quiet", "--", url, tmp)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git clone: %v: %s", err, github.Redact(strings.TrimSpace(string(out))))
	}
	os.Remove(path) // an empty directory, if any
	return os.Rename(tmp, path)
}

func clip(s string) string {
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}
