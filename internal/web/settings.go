package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/llm"
	"github.com/wigy/shipwerk/internal/orchestrator"
	"github.com/wigy/shipwerk/internal/store"
)

// testResult is shown on the settings page after "Test connection".
type testResult struct {
	Agent     string
	Workspace bool // only the CLI was checked
	OK        bool
	Reply     string
	Error     string
	Duration  time.Duration
	Usage     llm.Usage
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	s.renderSettings(w, r, nil, "")
}

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, test *testResult, formErr string) {
	agents, err := s.store.Agents(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	type projectRepos struct {
		Project store.Project
		Repos   []store.Repository
	}
	ps, err := s.store.Projects(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	var projects []projectRepos
	for _, p := range ps {
		repos, err := s.store.Repositories(r.Context(), p.ID)
		if err != nil {
			s.fail(w, err)
			return
		}
		projects = append(projects, projectRepos{p, repos})
	}
	review, err := s.store.Checkpoint(r.Context(), "review")
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "settings", map[string]any{
		"Projects": projects,
		"Agents":   agents,
		"Providers": map[string][]llm.Provider{
			store.AgentPrompt:    llm.ProvidersFor(store.AgentPrompt),
			store.AgentWorkspace: llm.ProvidersFor(store.AgentWorkspace),
		},
		"Models":      llm.Models,
		"MaxParallel": store.MaxParallelLimit,
		"MaxRounds":   store.MaxReviewRounds,
		"Review":      review,
		"Section":     "agents",
		"Saved":       r.URL.Query().Get("saved"),
		"Test":        test,
		"FormError":   formErr,
	})
}

func (s *Server) saveAgent(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	key := r.PathValue("key")
	agent, err := s.store.Agent(r.Context(), key)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	provider := r.PostFormValue("provider")
	model := strings.TrimSpace(r.PostFormValue("model"))
	prompt := strings.ReplaceAll(strings.TrimSpace(r.PostFormValue("system_prompt")), "\r\n", "\n")
	maxParallel, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("max_parallel")))
	if err != nil {
		s.renderSettings(w, r, nil, agent.Name+": max parallel runs must be a number.")
		return
	}
	if p, ok := llm.ProviderByKey(provider); !ok || p.Kind != agent.Kind {
		s.renderSettings(w, r, nil, agent.Name+": choose one of the listed providers.")
		return
	}
	if model == "" || prompt == "" {
		s.renderSettings(w, r, nil, agent.Name+": model and system prompt are required.")
		return
	}
	if !llm.KnownModel(model) && model != agent.Model { // an older choice may stay
		s.renderSettings(w, r, nil, agent.Name+": choose one of the listed models.")
		return
	}
	err = s.store.UpdateAgent(r.Context(), key, provider, model, prompt, maxParallel, s.who(r.Context()).ID)
	if err == nil && key == orchestrator.ReviewerKey {
		rounds, convErr := strconv.Atoi(strings.TrimSpace(r.PostFormValue("review_rounds")))
		if convErr != nil {
			s.renderSettings(w, r, nil, agent.Name+": review rounds must be a number.")
			return
		}
		err = s.store.SetReviewRounds(r.Context(), key, rounds, s.who(r.Context()).ID)
	}
	if isUserError(err) {
		s.renderSettings(w, r, nil, agent.Name+": "+err.Error())
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, "/settings?saved="+key+"#agent-"+key, http.StatusSeeOther)
}

// testAgent sends a tiny request through the agent's saved provider and model.
func (s *Server) testAgent(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	g, err := s.store.Agent(r.Context(), r.PathValue("key"))
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	res := &testResult{Agent: g.Key}
	if g.Kind == store.AgentWorkspace {
		s.testWorkspaceAgent(r.Context(), res)
		s.renderSettings(w, r, res, "")
		return
	}
	client, err := s.client(g.Provider)
	if err == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		start := time.Now()
		var out llm.Response
		out, err = client.Messages(ctx, llm.Request{
			Model:     g.Model,
			MaxTokens: 50,
			Messages:  []llm.Message{{Role: "user", Content: "Connection test. Reply with exactly: OK"}},
		})
		res.Duration = time.Since(start).Round(time.Millisecond)
		res.Reply, res.Usage = out.Text(), out.Usage
	}
	if err != nil {
		res.Error = err.Error()
	} else {
		res.OK = true
	}
	s.renderSettings(w, r, res, "")
}

// client returns the Messages API client for a provider key.
func (s *Server) client(provider string) (*llm.Client, error) {
	switch provider {
	case "local-dev":
		if s.opts.LocalLLM == nil || s.opts.LocalLLMBaseURL == "" {
			return nil, errors.New("local development API is not enabled on this server")
		}
		return &llm.Client{BaseURL: s.opts.LocalLLMBaseURL}, nil
	}
	return nil, fmt.Errorf("unknown provider %q", provider)
}

// testWorkspaceAgent checks that the Claude Code CLI is installed. It doesn't
// run the agent: that needs a job's worktree.
func (s *Server) testWorkspaceAgent(ctx context.Context, res *testResult) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	start := time.Now()
	out, err := exec.CommandContext(ctx, "claude", "--version").Output()
	res.Duration = time.Since(start).Round(time.Millisecond)
	if err != nil {
		res.Error = "claude CLI not available: " + err.Error()
		return
	}
	res.OK, res.Workspace, res.Reply = true, true, strings.TrimSpace(string(out))
}
