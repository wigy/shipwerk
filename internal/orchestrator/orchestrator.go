// Package orchestrator runs jobs: a coding agent implementing one approved
// spec in its own git worktree and branch, made from the repository's agent
// checkout. It is deterministic Go code, not an agent. Jobs wait in the
// queue until the coding agent has a free slot (its max_parallel setting);
// at most one job per module is queued or running (enforced by the store).
package orchestrator

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wigy/shipwerk/internal/runctl"
	"github.com/wigy/shipwerk/internal/store"
)

// AgentKey is the coding agent's key in the agents table.
const AgentKey = "coder"

// AllowedTools are the Claude Code tools a coding agent may use; any other
// tool is refused (permission mode dontAsk).
const AllowedTools = "Read,Edit,Write,Glob,Grep,Bash,TodoWrite"

// Orchestrator starts and tracks jobs.
type Orchestrator struct {
	store *store.Store
	runs  *runctl.Controller
	// WorktreeRoot holds the job worktrees: <root>/p<project>-<repo>/job-<id>.
	WorktreeRoot string
	// Claude is the Claude Code CLI binary.
	Claude string
	// Timeout bounds one coding agent run.
	Timeout time.Duration

	mu       sync.Mutex // serializes Dispatch and guards cancels, stopping
	cancels  map[int64]context.CancelFunc
	stopping bool
	wg       sync.WaitGroup
}

func New(st *store.Store, runs *runctl.Controller, worktreeRoot string) *Orchestrator {
	o := &Orchestrator{store: st, runs: runs, WorktreeRoot: worktreeRoot, Claude: "claude",
		Timeout: time.Hour, cancels: map[int64]context.CancelFunc{}}
	runs.OnAgentStarted(func() { o.Dispatch(context.Background()) })
	return o
}

// Wait blocks until all started jobs have finished (used by tests).
func (o *Orchestrator) Wait() { o.wg.Wait() }

// Dispatch starts queued jobs, oldest first, while the coding agent has free
// slots. Call it after queueing a job, after a job ends and at startup.
func (o *Orchestrator) Dispatch(ctx context.Context) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.stopping {
		return
	}
	agent, err := o.store.Agent(ctx, AgentKey)
	if err != nil {
		log.Printf("orchestrator: %v", err)
		return
	}
	jobs, err := o.store.QueuedJobs(ctx)
	if err != nil {
		log.Printf("orchestrator: %v", err)
		return
	}
	for _, j := range jobs {
		spec, err := o.store.Spec(ctx, j.ProjectID, j.SpecID)
		if err != nil {
			o.failQueued(ctx, j, err)
			continue
		}
		prompt, err := o.prompt(ctx, j, spec)
		if err != nil {
			o.failQueued(ctx, j, err)
			continue
		}
		jobCtx, cancel := context.WithTimeout(context.Background(), o.Timeout)
		run, err := o.runs.Begin(jobCtx, j.ProjectID, agent, spec.ModuleID, j.CreatedByID, prompt)
		if err != nil {
			cancel()
			var busy store.AgentBusyError
			var stopped store.AgentStoppedError
			switch {
			case errors.As(err, &busy) || errors.As(err, &stopped):
				return // no free slot or stopped; a job end or the agent's start dispatches again
			case errors.Is(err, store.ErrRunActive):
			default:
				o.failQueued(ctx, j, err)
			}
			continue
		}
		if err := o.store.StartJob(ctx, j.ID, run.ID); err != nil {
			o.store.FailRun(ctx, run.ID, "", err.Error(), 0, 0)
			run.End()
			cancel()
			continue
		}
		o.cancels[j.ID] = cancel
		o.wg.Add(1)
		go func() {
			defer o.wg.Done()
			o.run(run.Context, j, agent, run.ID, prompt)
			run.End()
			cancel()
			o.mu.Lock()
			delete(o.cancels, j.ID)
			o.mu.Unlock()
			o.Dispatch(context.Background())
		}()
	}
}

func (o *Orchestrator) failQueued(ctx context.Context, j store.Job, err error) {
	o.store.FinishJob(ctx, j.ID, store.JobResult{Status: store.JobFailed, Error: err.Error()})
}

// Shutdown stops running jobs (they fail with "server stopped") and waits
// for them to record that, at most until ctx ends. Queued jobs stay queued.
func (o *Orchestrator) Shutdown(ctx context.Context) {
	o.mu.Lock()
	o.stopping = true
	for _, cancel := range o.cancels {
		cancel()
	}
	o.mu.Unlock()
	done := make(chan struct{})
	go func() { o.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (o *Orchestrator) isStopping() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.stopping
}

// Cancel stops a queued or running job.
func (o *Orchestrator) Cancel(ctx context.Context, projectID, jobID int64) (bool, error) {
	ok, err := o.store.CancelJob(ctx, projectID, jobID)
	if err != nil || !ok {
		return ok, err
	}
	o.mu.Lock()
	if cancel := o.cancels[jobID]; cancel != nil {
		cancel()
	}
	o.mu.Unlock()
	return true, nil
}

// prompt is the user message for the coding agent: the spec, its module and
// the project's accepted decisions.
func (o *Orchestrator) prompt(ctx context.Context, j store.Job, spec store.Spec) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "# Spec to implement: %s\n\n", spec.Title)
	if spec.Summary != "" {
		fmt.Fprintf(&b, "%s\n\n", spec.Summary)
	}
	fmt.Fprintf(&b, "%s\n\n", strings.TrimSpace(spec.BodyMD))

	mods, err := o.store.Modules(ctx, j.ProjectID)
	if err != nil {
		return "", err
	}
	for _, m := range mods {
		if m.Key == spec.ModuleKey {
			fmt.Fprintf(&b, "# Module this spec belongs to: %s\n\n%s\n\n%s\n\n", m.Title, m.Summary, strings.TrimSpace(m.BodyMD))
		}
	}
	decisions, err := o.store.Items(ctx, store.Decisions, j.ProjectID)
	if err != nil {
		return "", err
	}
	var accepted []store.Item
	for _, d := range decisions {
		if d.Status == "accepted" {
			accepted = append(accepted, d)
		}
	}
	if len(accepted) > 0 {
		b.WriteString("# Accepted project decisions\n\n")
		for _, d := range accepted {
			fmt.Fprintf(&b, "## %s\n\n%s\n\n", d.Title, strings.TrimSpace(d.BodyMD))
		}
	}
	b.WriteString(`# How to deliver

You are in a git worktree of the project's repository, on a branch made for this job. Implement the spec there, run the tests, and commit your work on this branch. Do not push.

When you are done, reply with a short summary: what you changed, how you tested it, and anything left open.
`)
	return b.String(), nil
}

// run does one job: prepare the worktree, run the coding agent, record what
// it committed.
func (o *Orchestrator) run(ctx context.Context, j store.Job, agent store.Agent, runID int64, prompt string) {
	res := store.JobResult{Status: store.JobFailed}
	var reply string
	var in, out int
	logf := func(format string, args ...any) {
		o.store.AppendJobLog(context.Background(), j.ID, time.Now().UTC().Format("15:04:05")+" "+fmt.Sprintf(format, args...)+"\n")
	}
	defer func() {
		bg := context.Background()
		if res.Status == store.JobFailed && ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				res.Error = fmt.Sprintf("timed out after %s", o.Timeout)
			} else if o.isStopping() {
				res.Error = "server stopped during the job"
			} else {
				res.Status, res.Error = store.JobCancelled, "cancelled"
			}
		}
		if res.Status == store.JobDone {
			o.store.CompleteRun(bg, runID, reply, in, out)
			logf("Done: %d commit(s)", res.Commits)
		} else {
			o.store.FailRun(bg, runID, reply, res.Error, in, out)
			logf("Ended: %s", res.Error)
		}
		o.store.FinishJob(bg, j.ID, res)
	}()

	repo, err := o.store.Repository(ctx, j.ProjectID, j.RepositoryID)
	if err != nil {
		res.Error = "repository: " + err.Error()
		return
	}
	if repo.LocalPath == "" {
		res.Error = "repository " + repo.Name + " has no agent checkout; set one in the project settings"
		return
	}
	checkout := repo.LocalPath
	git := func(dir string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		outb, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return strings.TrimSpace(string(outb)), nil
	}

	logf("Fetching %s in %s", repo.URL, checkout)
	if _, err := git(checkout, "fetch", "--quiet", "origin"); err != nil {
		logf("Fetch failed, using the local %s: %v", repo.DefaultBranch, err)
	}
	baseRef := "origin/" + repo.DefaultBranch
	if _, err := git(checkout, "rev-parse", "--verify", "--quiet", baseRef+"^{commit}"); err != nil {
		baseRef = repo.DefaultBranch
	}
	base, err := git(checkout, "rev-parse", "--verify", baseRef+"^{commit}")
	if err != nil {
		res.Error = "no base commit: " + err.Error()
		return
	}
	branch := BranchName(j.ID, j.SpecTitle)
	wt := filepath.Join(o.WorktreeRoot, fmt.Sprintf("p%d-%s", j.ProjectID, repo.Name), fmt.Sprintf("job-%d", j.ID))
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		res.Error = err.Error()
		return
	}
	if _, err := git(checkout, "worktree", "add", "--quiet", "-b", branch, wt, base); err != nil {
		res.Error = err.Error()
		return
	}
	o.store.SetJobWorkspace(context.Background(), j.ID, branch, wt, base)
	logf("Worktree %s on branch %s from %s (%s)", wt, branch, baseRef, base[:min(12, len(base))])

	logf("Starting coding agent (%s)", agent.Model)
	result, runErr := o.claude(ctx, agent, wt, prompt, logf)
	reply, in, out, res.CostUSD, res.Summary = result.Result, result.Usage.InputTokens, result.Usage.OutputTokens, result.CostUSD, result.Result

	// Keep whatever the agent left uncommitted, so nothing is lost.
	if status, err := git(wt, "status", "--porcelain"); err == nil && status != "" {
		logf("The agent left uncommitted changes; committing them")
		if _, err := git(wt, "add", "-A"); err == nil {
			if _, err := git(wt, "commit", "--quiet", "-m", "Uncommitted changes left by the coding agent"); err != nil {
				logf("Commit failed: %v", err)
			}
		}
	}
	if head, err := git(wt, "rev-parse", "HEAD"); err == nil {
		res.HeadCommit = head
	}
	if n, err := git(wt, "rev-list", "--count", base+"..HEAD"); err == nil {
		res.Commits, _ = strconv.Atoi(n)
	}
	if res.Commits > 0 {
		res.Diffstat, _ = git(wt, "diff", "--stat", base, "HEAD")
	}

	switch {
	case runErr != nil:
		res.Error = runErr.Error()
	case result.IsError:
		res.Error = "the agent reported an error: " + result.Result
	case res.Commits == 0:
		res.Error = "the agent made no commits"
	default:
		res.Status = store.JobDone
	}
}

// BranchName is the job's branch: shipwerk/job-<id>-<spec title slug>.
func BranchName(jobID int64, title string) string {
	s := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	if s == "" {
		return fmt.Sprintf("shipwerk/job-%d", jobID)
	}
	return fmt.Sprintf("shipwerk/job-%d-%s", jobID, s)
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// cliResult is the final "result" event of claude --output-format stream-json.
type cliResult struct {
	IsError  bool    `json:"is_error"`
	Result   string  `json:"result"`
	NumTurns int     `json:"num_turns"`
	CostUSD  float64 `json:"total_cost_usd"`
	Usage    struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// claude runs the Claude Code CLI headlessly in the worktree and turns its
// event stream into log lines.
func (o *Orchestrator) claude(ctx context.Context, agent store.Agent, dir, prompt string, logf func(string, ...any)) (cliResult, error) {
	args := []string{"-p",
		"--output-format", "stream-json", "--verbose",
		"--model", agent.Model,
		// Keep Claude Code's own system prompt (it teaches tool use) and add ours.
		"--append-system-prompt", agent.SystemPrompt,
		"--permission-mode", "dontAsk",
		"--allowedTools", AllowedTools,
		// Only the repository's own settings and CLAUDE.md; no user MCP servers.
		"--setting-sources", "project",
		"--strict-mcp-config",
		"--no-session-persistence",
	}
	cmd := exec.CommandContext(ctx, o.Claude, args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(prompt)
	cmd.WaitDelay = 10 * time.Second
	killGroup(cmd) // so cancelling also stops commands the agent started
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return cliResult{}, err
	}
	if err := cmd.Start(); err != nil {
		return cliResult{}, fmt.Errorf("starting %s: %w", o.Claude, err)
	}

	var result cliResult
	gotResult := false
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		var ev event
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "assistant":
			for _, c := range ev.Message.Content {
				switch c.Type {
				case "text":
					if t := strings.TrimSpace(c.Text); t != "" {
						logf("💬 %s", clip(t, 600))
					}
				case "tool_use":
					logf("▶ %s %s", c.Name, toolSummary(c.Input))
				}
			}
		case "user":
			for _, c := range ev.Message.Content {
				if c.Type == "tool_result" && c.IsError {
					logf("✗ tool error: %s", clip(contentText(c.Content), 300))
				}
			}
		case "result":
			gotResult = json.Unmarshal(sc.Bytes(), &result) == nil
			logf("Agent finished: %d turns, $%.2f", result.NumTurns, result.CostUSD)
		}
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if !gotResult {
		msg := strings.TrimSpace(stderr.String())
		if waitErr != nil {
			return result, fmt.Errorf("claude: %v: %s", waitErr, clip(msg, 500))
		}
		return result, fmt.Errorf("claude ended without a result: %s", clip(msg, 500))
	}
	return result, nil
}

type event struct {
	Type    string `json:"type"`
	Message struct {
		Content []struct {
			Type    string          `json:"type"`
			Text    string          `json:"text"`
			Name    string          `json:"name"`
			Input   json.RawMessage `json:"input"`
			IsError bool            `json:"is_error"`
			Content json.RawMessage `json:"content"`
		} `json:"content"`
	} `json:"message"`
}

// toolSummary picks the telling argument of a tool call.
func toolSummary(raw json.RawMessage) string {
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return ""
	}
	for _, k := range []string{"command", "file_path", "pattern", "path"} {
		if v, ok := in[k].(string); ok {
			return clip(v, 200)
		}
	}
	return ""
}

func contentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	json.Unmarshal(raw, &parts)
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

func clip(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}
