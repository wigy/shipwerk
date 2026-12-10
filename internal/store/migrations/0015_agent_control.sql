-- Agents can be stopped (for all projects): a stopped agent starts no runs.
ALTER TABLE agents ADD COLUMN stopped INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agents ADD COLUMN stopped_by INTEGER REFERENCES actors(id);
ALTER TABLE agents ADD COLUMN stopped_at TEXT;

-- A run stopped by a person ends as failed with stopped_by set.
ALTER TABLE agent_runs ADD COLUMN stopped_by INTEGER REFERENCES actors(id);
CREATE INDEX agent_runs_status ON agent_runs(status, agent_id);
CREATE INDEX agent_runs_started ON agent_runs(started_at);

-- Every stop and start of an agent, append-only.
CREATE TABLE agent_control_events (
    id         INTEGER PRIMARY KEY,
    agent_id   INTEGER NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    action     TEXT    NOT NULL CHECK (action IN ('stop', 'start')),
    actor_id   INTEGER NOT NULL REFERENCES actors(id),
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX agent_control_events_agent ON agent_control_events(agent_id, id);
