package store

import (
	"context"
	"fmt"
)

// Agent is the global (all projects) configuration of one agent.
type Agent struct {
	ID           int64
	Key          string
	Name         string
	Description  string
	ActorID      int64
	Provider     string
	Model        string
	SystemPrompt string
	Kind         string // AgentPrompt or AgentWorkspace
	MaxParallel  int    // most runs of this agent active at once, all projects
	UpdatedBy    string // actor name, empty if never edited
	UpdatedAt    string
}

// Agent kinds.
const (
	AgentPrompt    = "prompt"    // answers one prompt via a Messages API provider
	AgentWorkspace = "workspace" // works in a git worktree with file and command tools
)

// MaxParallelLimit bounds an agent's max_parallel setting.
const MaxParallelLimit = 16

const agentColumns = `g.id, g.key, g.name, g.description, g.actor_id, g.provider, g.model,
	g.system_prompt, g.kind, g.max_parallel, COALESCE(a.name, ''), g.updated_at
	FROM agents g LEFT JOIN actors a ON a.id = g.updated_by`

func scanAgent(row interface{ Scan(...any) error }) (Agent, error) {
	var g Agent
	err := row.Scan(&g.ID, &g.Key, &g.Name, &g.Description, &g.ActorID, &g.Provider,
		&g.Model, &g.SystemPrompt, &g.Kind, &g.MaxParallel, &g.UpdatedBy, &g.UpdatedAt)
	return g, err
}

func (s *Store) Agents(ctx context.Context) ([]Agent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentColumns+` ORDER BY g.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Agent
	for rows.Next() {
		g, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) Agent(ctx context.Context, key string) (Agent, error) {
	g, err := scanAgent(s.db.QueryRowContext(ctx, `SELECT `+agentColumns+` WHERE g.key = ?`, key))
	return g, notFound(err)
}

// UpdateAgent changes an agent's provider, model, system prompt and
// parallelism, recording which actor made the change.
func (s *Store) UpdateAgent(ctx context.Context, key, provider, model, systemPrompt string, maxParallel int, actorID int64) error {
	if maxParallel < 1 || maxParallel > MaxParallelLimit {
		return ValidationError(fmt.Sprintf("max parallel runs must be between 1 and %d", MaxParallelLimit))
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE agents
		SET provider = ?, model = ?, system_prompt = ?, max_parallel = ?, updated_by = ?,
		    updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		WHERE key = ?`, provider, model, systemPrompt, maxParallel, actorID, key)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}
