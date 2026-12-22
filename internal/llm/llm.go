// Package llm is the client side of model calls. Agents speak the Anthropic
// Messages API; providers differ only in base URL and credentials, so the
// local development provider and real APIs share one client.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const APIVersion = "2023-06-01"

// Messages API request/response (the subset Shipwerk uses).

type Message struct {
	Role    string `json:"role"` // "user" or "assistant"
	Content string `json:"content"`
}

type Request struct {
	Model     string    `json:"model"`
	MaxTokens int       `json:"max_tokens"`
	System    string    `json:"system,omitempty"`
	Messages  []Message `json:"messages"`
}

type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

type Response struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	Role       string         `json:"role"`
	Model      string         `json:"model"`
	Content    []ContentBlock `json:"content"`
	StopReason string         `json:"stop_reason"`
	Usage      Usage          `json:"usage"`
}

// Text joins the response's text blocks.
func (r Response) Text() string {
	var b strings.Builder
	for _, c := range r.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

type ErrorResponse struct {
	Type  string   `json:"type"` // always "error"
	Error APIError `json:"error"`
}

type APIError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

func (e APIError) Error() string { return e.Type + ": " + e.Message }

// Provider is a selectable model backend. Kind matches the agent kinds in
// store: "prompt" providers answer Messages API requests; "workspace"
// providers run an agent with tools inside a git worktree.
type Provider struct {
	Key   string
	Label string
	Kind  string
	Note  string
}

// Providers lists the backends offered in configuration.
var Providers = []Provider{
	{Key: "local-dev", Label: "Local development", Kind: "prompt",
		Note: "Serves the Messages API from this server by running the claude CLI in an isolated temporary directory. For development only."},
	{Key: "claude-code", Label: "Claude Code (local CLI)", Kind: "workspace",
		Note: "Runs the claude CLI headlessly inside the job's git worktree, with file and command tools limited to it. Uses your Claude account."},
}

// Model is a model offered in configuration. Both providers run the claude
// CLI, so they offer the same models.
type Model struct {
	ID    string
	Label string
}

// Models lists the models offered in configuration, most capable first.
var Models = []Model{
	{ID: "claude-fable-5-2", Label: "Claude Fable 5.2"},
	{ID: "claude-opus-5-5", Label: "Claude Opus 5.5"},
	{ID: "claude-sonnet-5-5", Label: "Claude Sonnet 5.5"},
	{ID: "claude-haiku-5-5", Label: "Claude Haiku 5.5"},
}

// KnownModel tells whether id is one of Models.
func KnownModel(id string) bool {
	for _, m := range Models {
		if m.ID == id {
			return true
		}
	}
	return false
}

// ProvidersFor lists the providers usable by agents of the given kind.
func ProvidersFor(kind string) []Provider {
	var out []Provider
	for _, p := range Providers {
		if p.Kind == kind {
			out = append(out, p)
		}
	}
	return out
}

func ProviderByKey(key string) (Provider, bool) {
	for _, p := range Providers {
		if p.Key == key {
			return p, true
		}
	}
	return Provider{}, false
}

type Client struct {
	BaseURL string // without trailing /v1
	APIKey  string // optional; sent as x-api-key
	HTTP    *http.Client
}

func (c *Client) Messages(ctx context.Context, req Request) (Response, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return Response{}, err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(c.BaseURL, "/")+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return Response{}, err
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("anthropic-version", APIVersion)
	if c.APIKey != "" {
		hr.Header.Set("x-api-key", c.APIKey)
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Minute}
	}
	res, err := hc.Do(hr)
	if err != nil {
		return Response{}, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return Response{}, err
	}
	if res.StatusCode != http.StatusOK {
		var e ErrorResponse
		if json.Unmarshal(data, &e) == nil && e.Error.Message != "" {
			return Response{}, e.Error
		}
		return Response{}, fmt.Errorf("HTTP %d: %s", res.StatusCode, bytes.TrimSpace(data))
	}
	var out Response
	if err := json.Unmarshal(data, &out); err != nil {
		return Response{}, fmt.Errorf("decode response: %w", err)
	}
	return out, nil
}
