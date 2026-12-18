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
	Stopped      bool   // a stopped agent starts no runs, in any project
	StoppedBy    string // who last stopped or started it, empty if never
	StoppedAt    string
	// ReviewRounds is the review agent's own setting: how many times its
	// requested changes go back to the coding agent before a person decides.
	ReviewRounds int
}

// MaxReviewRounds bounds the review agent's review_rounds setting.
const MaxReviewRounds = 100

// AgentStoppedError means a run was refused because its agent is stopped.
type AgentStoppedError struct{ Agent string }

func (e AgentStoppedError) Error() string {
	return e.Agent + " is stopped; start it on the overview page to run it again"
}

// Agent kinds.
const (
	AgentPrompt    = "prompt"    // answers one prompt via a Messages API provider
	AgentWorkspace = "workspace" // works in a git worktree with file and command tools
)

// MaxParallelLimit bounds an agent's max_parallel setting.
const MaxParallelLimit = 16

const agentColumns = `g.id, g.key, g.name, g.description, g.actor_id, g.provider, g.model,
	g.system_prompt, g.kind, g.max_parallel, COALESCE(a.name, ''), g.updated_at,
	g.stopped, COALESCE(sa.name, ''), COALESCE(g.stopped_at, ''), g.review_rounds
	FROM agents g LEFT JOIN actors a ON a.id = g.updated_by LEFT JOIN actors sa ON sa.id = g.stopped_by`

func scanAgent(row interface{ Scan(...any) error }) (Agent, error) {
	var g Agent
	err := row.Scan(&g.ID, &g.Key, &g.Name, &g.Description, &g.ActorID, &g.Provider,
		&g.Model, &g.SystemPrompt, &g.Kind, &g.MaxParallel, &g.UpdatedBy, &g.UpdatedAt,
		&g.Stopped, &g.StoppedBy, &g.StoppedAt, &g.ReviewRounds)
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

// SetReviewRounds sets the review agent's round limit (0 sends nothing back
// automatically: every requested change waits for a person).
func (s *Store) SetReviewRounds(ctx context.Context, key string, rounds int, actorID int64) error {
	if rounds < 0 || rounds > MaxReviewRounds {
		return ValidationError(fmt.Sprintf("review rounds must be between 0 and %d", MaxReviewRounds))
	}
	_, err := s.db.ExecContext(ctx, `UPDATE agents SET review_rounds = ?, updated_by = ?, updated_at = `+isoNow+`
		WHERE key = ? AND review_rounds != ?`, rounds, actorID, key, rounds)
	return err
}

// SetAgentStopped stops or starts an agent, recording the actor and an
// event. Doing what is already in effect changes nothing and records no
// event; changed says which happened.
func (s *Store) SetAgentStopped(ctx context.Context, agentID int64, stopped bool, actorID int64) (changed bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE agents SET stopped = ?, stopped_by = ?, stopped_at = `+isoNow+`
		WHERE id = ? AND stopped != ?`, stopped, actorID, agentID, stopped)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err == nil {
			var one int
			err = notFound(tx.QueryRowContext(ctx, `SELECT 1 FROM agents WHERE id = ?`, agentID).Scan(&one))
		}
		return false, err
	}
	action := "start"
	if stopped {
		action = "stop"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_control_events (agent_id, action, actor_id) VALUES (?, ?, ?)`,
		agentID, action, actorID); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// AgentEvent is one stop or start of an agent.
type AgentEvent struct {
	Action    string // stop, start
	Actor     string
	CreatedAt string
}

// AgentEvents returns an agent's latest stops and starts, newest first.
func (s *Store) AgentEvents(ctx context.Context, agentID int64, limit int) ([]AgentEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT e.action, a.name, e.created_at FROM agent_control_events e
		JOIN actors a ON a.id = e.actor_id WHERE e.agent_id = ? ORDER BY e.id DESC LIMIT ?`, agentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentEvent
	for rows.Next() {
		var e AgentEvent
		if err := rows.Scan(&e.Action, &e.Actor, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
