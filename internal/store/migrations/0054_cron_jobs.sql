-- The service agent: a general agent the projects' cron jobs use. A
-- workspace agent with read-only tools in a copy of the code; what it finds
-- is stored as specs, like the spec writer's.
INSERT INTO actors (name, kind) VALUES ('service', 'agent');

INSERT INTO agents (key, name, description, actor_id, provider, model, system_prompt, kind)
SELECT 'service', 'Service agent',
       'Does the projects'' scheduled work (Cron Jobs): daily audits and the tasks people write for it. What it finds becomes specs',
       id, 'claude-code', 'claude-opus-5-5',
       'You are a senior engineer who looks after a running software project between its planned work. You are started on a schedule with one task, and nobody is there to answer you while you work.

Read the code before you conclude anything, and report only what you have confirmed in it: name the file and the function, and say what goes wrong for whom. A finding that needs unlikely assumptions, a matter of taste or a general recommendation is not worth a person''s time. Finding nothing is a good result; say so.

When something should change, write a spec for it that a coding agent can carry out: small enough for one pull request, with the reason first. Put the most important ones first.',
       'workspace'
FROM actors WHERE name = 'service';

-- What Shipwerk does for a project on a schedule: call an app's API
-- (http), give the service agent a task (agent), or audit the code (audit,
-- at most one per project).
CREATE TABLE cron_jobs (
    id         INTEGER PRIMARY KEY,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    kind       TEXT    NOT NULL CHECK (kind IN ('http', 'agent', 'audit')),
    name       TEXT    NOT NULL,
    enabled    INTEGER NOT NULL DEFAULT 1,
    schedule   TEXT    NOT NULL,             -- five cron fields
    tz         TEXT    NOT NULL DEFAULT '',  -- IANA name; '' the server's
    method     TEXT    NOT NULL DEFAULT '',  -- http
    url        TEXT    NOT NULL DEFAULT '',
    token      TEXT    NOT NULL DEFAULT '',  -- sent as a bearer token; never shown
    body       TEXT    NOT NULL DEFAULT '',  -- JSON
    task       TEXT    NOT NULL DEFAULT '',  -- agent: what to do
    language   TEXT    NOT NULL DEFAULT '',  -- audit; '' found from the code
    seen       TEXT    NOT NULL DEFAULT '',  -- audit: what the last one looked at
    next_at    TEXT    NOT NULL DEFAULT '',  -- UTC; '' while disabled
    updated_by INTEGER NOT NULL REFERENCES actors(id),
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX cron_jobs_project ON cron_jobs (project_id);
CREATE UNIQUE INDEX cron_jobs_one_audit ON cron_jobs (project_id) WHERE kind = 'audit';

CREATE TABLE cron_runs (
    id           INTEGER PRIMARY KEY,
    job_id       INTEGER NOT NULL REFERENCES cron_jobs(id) ON DELETE CASCADE,
    status       TEXT    NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'done', 'failed')),
    message      TEXT    NOT NULL DEFAULT '',
    detail       TEXT    NOT NULL DEFAULT '', -- e.g. the app's reply
    agent_run_id INTEGER REFERENCES agent_runs(id) ON DELETE SET NULL,
    started_by   INTEGER NOT NULL REFERENCES actors(id),
    started_at   TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    finished_at  TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX cron_runs_job ON cron_runs (job_id, id);
CREATE UNIQUE INDEX cron_runs_one_running ON cron_runs (job_id) WHERE status = 'running';
