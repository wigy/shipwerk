// Package localdev imitates the Anthropic Messages API (POST /v1/messages) on
// localhost by running the claude CLI headlessly. It lets agents be developed
// against the same HTTP API they will use in production, without an API key.
//
// Each call runs in a fresh temporary directory with all tools, MCP servers
// and settings disabled, so the CLI behaves like a plain model call and cannot
// touch the repository.
package localdev

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/llm"
)

// defaultSystem stands in for "no system prompt"; the CLI requires one to
// avoid falling back to its own.
const defaultSystem = "You are a helpful assistant."

type Handler struct {
	Binary  string        // claude CLI; default "claude"
	Timeout time.Duration // per call; default 10 minutes
	sem     chan struct{}
}

// New returns a handler allowing at most maxConcurrent CLI processes at once.
func New(maxConcurrent int) *Handler {
	return &Handler{Binary: "claude", Timeout: 10 * time.Minute, sem: make(chan struct{}, maxConcurrent)}
}

// request accepts both string and content-block forms like the real API.
type request struct {
	Model     string          `json:"model"`
	MaxTokens int             `json:"max_tokens"`
	System    json.RawMessage `json:"system"`
	Messages  []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

// cliResult is the part of `claude -p --output-format json` output we use.
type cliResult struct {
	Type       string `json:"type"`
	Subtype    string `json:"subtype"`
	IsError    bool   `json:"is_error"`
	Result     string `json:"result"`
	StopReason string `json:"stop_reason"`
	SessionID  string `json:"session_id"`
	Usage      struct {
		InputTokens              int `json:"input_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		OutputTokens             int `json:"output_tokens"`
	} `json:"usage"`
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		apiError(w, http.StatusMethodNotAllowed, "invalid_request_error", "use POST /v1/messages")
		return
	}
	// Only local callers: this spends the developer's own Claude account.
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err != nil || !net.ParseIP(host).IsLoopback() {
		apiError(w, http.StatusForbidden, "permission_error", "local development API accepts loopback requests only")
		return
	}
	// A JSON content type and a custom header both force a CORS preflight,
	// which this server never approves, so web pages cannot call it.
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "Content-Type must be application/json")
		return
	}
	if r.Header.Get("anthropic-version") == "" {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "anthropic-version header is required")
		return
	}

	var req request
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&req); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON: "+err.Error())
		return
	}
	system, err := text(req.System)
	if err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "system: "+err.Error())
		return
	}
	prompt, err := transcript(req)
	if err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if req.Model == "" {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}

	select {
	case h.sem <- struct{}{}:
		defer func() { <-h.sem }()
	case <-r.Context().Done():
		return
	}

	res, err := h.run(r.Context(), req.Model, system, prompt)
	if err != nil {
		log.Printf("localdev: %v", err)
		apiError(w, http.StatusInternalServerError, "api_error", err.Error())
		return
	}
	stop := res.StopReason
	if stop == "" {
		stop = "end_turn"
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(llm.Response{
		ID:         "msg_local_" + strings.ReplaceAll(res.SessionID, "-", ""),
		Type:       "message",
		Role:       "assistant",
		Model:      req.Model,
		Content:    []llm.ContentBlock{{Type: "text", Text: res.Result}},
		StopReason: stop,
		Usage: llm.Usage{
			InputTokens:  res.Usage.InputTokens + res.Usage.CacheCreationInputTokens + res.Usage.CacheReadInputTokens,
			OutputTokens: res.Usage.OutputTokens,
		},
	})
}

func (h *Handler) run(ctx context.Context, model, system, prompt string) (cliResult, error) {
	dir, err := os.MkdirTemp("", "shipwerk-localdev-*")
	if err != nil {
		return cliResult{}, err
	}
	defer os.RemoveAll(dir)

	ctx, cancel := context.WithTimeout(ctx, h.Timeout)
	defer cancel()
	args := []string{
		"-p", "--output-format", "json", "--no-session-persistence",
		"--tools", "", "--strict-mcp-config", "--setting-sources", "",
		"--model", model,
		// Always replace the CLI's own (large, coding-oriented) system prompt,
		// so a request without one behaves like the bare API.
		"--system-prompt", cmp.Or(system, defaultSystem),
	}
	cmd := exec.CommandContext(ctx, h.Binary, args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(prompt)
	// A cancelled request (e.g. a stopped run) kills the CLI and its children.
	killGroup(cmd)
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()

	var res cliResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		if runErr != nil {
			return res, fmt.Errorf("claude CLI: %v: %s", runErr, firstLine(stderr.String()))
		}
		return res, fmt.Errorf("claude CLI: unreadable output: %s", firstLine(stdout.String()))
	}
	if res.IsError || res.Subtype != "success" {
		msg := res.Result
		if msg == "" {
			msg = firstLine(stderr.String())
		}
		return res, fmt.Errorf("claude CLI (%s): %s", res.Subtype, msg)
	}
	return res, nil
}

// transcript turns the messages into one prompt for the CLI. A single user
// message is passed as is; a longer conversation is written out in full.
func transcript(req request) (string, error) {
	if len(req.Messages) == 0 {
		return "", errors.New("messages: at least one message is required")
	}
	if last := req.Messages[len(req.Messages)-1]; last.Role != "user" {
		return "", errors.New("messages: the last message must have role user")
	}
	parts := make([]string, len(req.Messages))
	for i, m := range req.Messages {
		t, err := text(m.Content)
		if err != nil {
			return "", fmt.Errorf("messages[%d].content: %w", i, err)
		}
		if m.Role != "user" && m.Role != "assistant" {
			return "", fmt.Errorf("messages[%d].role: must be user or assistant", i)
		}
		parts[i] = t
		if len(req.Messages) > 1 {
			parts[i] = fmt.Sprintf("<%s>\n%s\n</%s>", m.Role, t, m.Role)
		}
	}
	if len(parts) == 1 {
		return parts[0], nil
	}
	return "Conversation so far:\n\n" + strings.Join(parts, "\n\n") +
		"\n\nReply as the assistant to the last user message. Output only the reply.", nil
}

// text reads a string or an array of content blocks, keeping text blocks.
func text(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return "", errors.New("must be a string or an array of content blocks")
	}
	var out []string
	for _, b := range blocks {
		if b.Type != "text" {
			return "", fmt.Errorf("content block type %q is not supported locally", b.Type)
		}
		out = append(out, b.Text)
	}
	return strings.Join(out, "\n\n"), nil
}

func apiError(w http.ResponseWriter, status int, typ, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(llm.ErrorResponse{Type: "error", Error: llm.APIError{Type: typ, Message: msg}})
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 500 {
		s = s[:500]
	}
	return s
}
