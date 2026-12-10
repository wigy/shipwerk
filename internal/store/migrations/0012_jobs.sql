-- A job implements one approved spec: a coding agent works in its own git
-- worktree and branch made from the repository's agent checkout. At most one
-- job per module is queued or running at a time.
CREATE TABLE jobs (
    id            INTEGER PRIMARY KEY,
    project_id    INTEGER NOT NULL REFERENCES projects(id),
    spec_id       INTEGER NOT NULL REFERENCES specs(id),
    module_key    TEXT    NOT NULL,
    repository_id INTEGER REFERENCES repositories(id) ON DELETE SET NULL,
    run_id        INTEGER REFERENCES agent_runs(id),
    status        TEXT    NOT NULL DEFAULT 'queued'
                  CHECK (status IN ('queued', 'running', 'done', 'failed', 'cancelled')),
    branch        TEXT    NOT NULL DEFAULT '',
    worktree      TEXT    NOT NULL DEFAULT '',
    base_commit   TEXT    NOT NULL DEFAULT '',
    head_commit   TEXT    NOT NULL DEFAULT '',
    commits       INTEGER NOT NULL DEFAULT 0,
    diffstat      TEXT    NOT NULL DEFAULT '',
    summary       TEXT    NOT NULL DEFAULT '', -- the agent's final message
    log           TEXT    NOT NULL DEFAULT '', -- readable progress, appended while running
    error         TEXT    NOT NULL DEFAULT '',
    cost_usd      REAL    NOT NULL DEFAULT 0,
    created_by    INTEGER NOT NULL REFERENCES actors(id),
    created_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    started_at    TEXT,
    finished_at   TEXT
);
CREATE UNIQUE INDEX jobs_one_active_per_module ON jobs (project_id, module_key)
    WHERE status IN ('queued', 'running');
CREATE INDEX jobs_spec ON jobs (spec_id);
