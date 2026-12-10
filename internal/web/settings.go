package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/wigy/shipwerk/internal/llm"
	"github.com/wigy/shipwerk/internal/store"
)

// testResult is shown on the settings page after "Test connection".
type testResult struct {
	Agent    string
	OK       bool
	Reply    string
	Error    string
	Duration time.Duration
	Usage    llm.Usage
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
	s.render(w, "settings", map[string]any{
		"Projects":  projects,
		"Agents":    agents,
		"Providers": llm.Providers,
		"Saved":     r.URL.Query().Get("saved"),
		"Test":      test,
		"FormError": formErr,
	})
}

func (s *Server) saveAgent(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	key := r.PathValue("key")
	provider := r.PostFormValue("provider")
	model := strings.TrimSpace(r.PostFormValue("model"))
	prompt := strings.ReplaceAll(strings.TrimSpace(r.PostFormValue("system_prompt")), "\r\n", "\n")

	if _, ok := llm.ProviderByKey(provider); !ok {
		s.renderSettings(w, r, nil, "Unknown provider.")
		return
	}
	if model == "" || prompt == "" {
		s.renderSettings(w, r, nil, "Model and system prompt are required.")
		return
	}
	err := s.store.UpdateAgent(r.Context(), key, provider, model, prompt, s.actor.ID)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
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
