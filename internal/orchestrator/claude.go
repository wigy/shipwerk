package orchestrator

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/store"
)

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

// claude runs the Claude Code CLI headlessly in the worktree, with Claude
// Code's own system prompt plus system and only the given tools, and turns
// its event stream into log lines. mcpConfig (JSON, may be empty) names the
// only MCP servers it gets.
func (o *Orchestrator) claude(ctx context.Context, agent store.Agent, dir, system, tools, mcpConfig, prompt string, logf func(string, ...any)) (cliResult, error) {
	args := []string{"-p",
		"--output-format", "stream-json", "--verbose",
		"--model", agent.Model,
		// Keep Claude Code's own system prompt (it teaches tool use) and add ours.
		"--append-system-prompt", system,
		"--permission-mode", "dontAsk",
		"--allowedTools", tools,
		// Only the repository's own settings and CLAUDE.md; no user MCP servers.
		"--setting-sources", "project",
		"--strict-mcp-config",
		"--no-session-persistence",
	}
	if mcpConfig != "" {
		args = append(args, "--mcp-config", mcpConfig)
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

// AgentResult is what a workspace agent run returned.
type AgentResult = cliResult

// RunAgent runs a workspace agent through the Claude Code CLI in dir, with
// Claude Code's own system prompt plus system and only the given tools.
// Other packages use it for workspace agents outside the job pipeline.
func (o *Orchestrator) RunAgent(ctx context.Context, agent store.Agent, dir, system, tools, prompt string, logf func(string, ...any)) (AgentResult, error) {
	return o.claude(ctx, agent, dir, system, tools, "", prompt, logf)
}

// RunAgentMCP is RunAgent with the MCP servers of mcpConfig, whose tools
// must be among tools to be used.
func (o *Orchestrator) RunAgentMCP(ctx context.Context, agent store.Agent, dir, system, tools, mcpConfig, prompt string, logf func(string, ...any)) (AgentResult, error) {
	return o.claude(ctx, agent, dir, system, tools, mcpConfig, prompt, logf)
}
