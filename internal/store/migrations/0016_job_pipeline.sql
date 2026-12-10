-- Jobs become a pipeline: implement → review → publish (push, pull request)
-- → ci → merge → done. A job can wait for a person (status waiting, with a
-- reason) and wait for a later check (queued with next_check_at). The table
-- is rebuilt because SQLite can't change a CHECK constraint in place; nothing
-- references jobs yet.
CREATE TABLE jobs_new (
    id            INTEGER PRIMARY KEY,
    project_id    INTEGER NOT NULL REFERENCES projects(id),
    spec_id       INTEGER NOT NULL REFERENCES specs(id),
    module_key    TEXT    NOT NULL,
    repository_id INTEGER REFERENCES repositories(id) ON DELETE SET NULL,
    run_id        INTEGER REFERENCES agent_runs(id), -- latest agent run
    status        TEXT    NOT NULL DEFAULT 'queued'
                  CHECK (status IN ('queued', 'running', 'waiting', 'done', 'failed', 'cancelled')),
    stage         TEXT    NOT NULL DEFAULT 'implement'
                  CHECK (stage IN ('implement', 'review', 'publish', 'ci', 'merge', 'done')),
    reason        TEXT    NOT NULL DEFAULT '', -- why it waits, or what it waits for
    next_check_at TEXT,                        -- a queued job is due then (NULL: now)
    attempts      INTEGER NOT NULL DEFAULT 0,  -- transient failures in the current stage
    spec_title    TEXT    NOT NULL DEFAULT '', -- snapshot taken when the job was created
    spec_body     TEXT    NOT NULL DEFAULT '',
    branch        TEXT    NOT NULL DEFAULT '',
    worktree      TEXT    NOT NULL DEFAULT '',
    base_commit   TEXT    NOT NULL DEFAULT '',
    head_commit   TEXT    NOT NULL DEFAULT '',
    commits       INTEGER NOT NULL DEFAULT 0,
    diffstat      TEXT    NOT NULL DEFAULT '',
    summary       TEXT    NOT NULL DEFAULT '', -- the coding agent's latest final message
    log           TEXT    NOT NULL DEFAULT '', -- readable progress, appended while running
    error         TEXT    NOT NULL DEFAULT '',
    cost_usd      REAL    NOT NULL DEFAULT 0,  -- all agent runs of the job
    review_rounds INTEGER NOT NULL DEFAULT 0,  -- reviews that sent the work back
    reviewed_head TEXT    NOT NULL DEFAULT '', -- head commit the review accepted
    publish_confirmed INTEGER NOT NULL DEFAULT 0,
    pr_number     INTEGER NOT NULL DEFAULT 0,
    pr_url        TEXT    NOT NULL DEFAULT '',
    pr_state      TEXT    NOT NULL DEFAULT '',
    ci_head       TEXT    NOT NULL DEFAULT '', -- commit the CI result is about
    ci_status     TEXT    NOT NULL DEFAULT '', -- pending, passed, failed, skipped
    ci_details    TEXT    NOT NULL DEFAULT '',
    ci_since      TEXT,                        -- when CI started waiting for ci_head
    fix_attempts  INTEGER NOT NULL DEFAULT 0,  -- automatic CI fix rounds
    fix_limit     INTEGER NOT NULL DEFAULT 3,
    merge_confirmed_head TEXT NOT NULL DEFAULT '', -- head a person confirmed for merging
    merge_commit  TEXT    NOT NULL DEFAULT '',
    created_by    INTEGER NOT NULL REFERENCES actors(id),
    created_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    started_at    TEXT,
    finished_at   TEXT
);
INSERT INTO jobs_new (id, project_id, spec_id, module_key, repository_id, run_id, status, stage,
                      reason, spec_title, spec_body, branch, worktree, base_commit, head_commit, commits, diffstat,
                      summary, log, error, cost_usd, created_by, created_at, started_at, finished_at)
SELECT j.id, j.project_id, j.spec_id, j.module_key, j.repository_id, j.run_id, j.status,
       CASE j.status WHEN 'done' THEN 'done' ELSE 'implement' END,
       CASE j.status WHEN 'done' THEN 'Finished before jobs had review, pull request and merge stages: the branch was not pushed.'
                     ELSE COALESCE(j.error, '') END,
       s.title, s.body_md, j.branch, j.worktree, j.base_commit, j.head_commit, j.commits, j.diffstat,
       j.summary, j.log, j.error, j.cost_usd, j.created_by, j.created_at, j.started_at, j.finished_at
FROM jobs j JOIN specs s ON s.id = j.spec_id;
DROP TABLE jobs;
ALTER TABLE jobs_new RENAME TO jobs;
CREATE UNIQUE INDEX jobs_one_active_per_module ON jobs (project_id, module_key)
    WHERE status IN ('queued', 'running', 'waiting');
CREATE INDEX jobs_spec ON jobs (spec_id);
CREATE INDEX jobs_due ON jobs (status, next_check_at);

-- What happened to a job and who did it: stage changes, human actions,
-- outcomes. Append-only.
CREATE TABLE job_events (
    id         INTEGER PRIMARY KEY,
    job_id     INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    actor_id   INTEGER NOT NULL REFERENCES actors(id),
    stage      TEXT    NOT NULL,
    kind       TEXT    NOT NULL, -- e.g. advance, back, wait, fail, action
    message    TEXT    NOT NULL DEFAULT '',
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX job_events_job ON job_events (job_id, id);

-- Feedback for the coding agent's next attempt: review findings, CI
-- failures, notes from people. consumed_at is set once an attempt used it.
CREATE TABLE job_feedback (
    id          INTEGER PRIMARY KEY,
    job_id      INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    source      TEXT    NOT NULL CHECK (source IN ('review', 'ci', 'human')),
    body        TEXT    NOT NULL,
    created_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    consumed_at TEXT
);
CREATE INDEX job_feedback_job ON job_feedback (job_id, id);

-- Reviews of a job's changes by the review agent, one per reviewed head.
CREATE TABLE job_reviews (
    id            INTEGER PRIMARY KEY,
    job_id        INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    run_id        INTEGER REFERENCES agent_runs(id),
    head          TEXT    NOT NULL,
    verdict       TEXT    NOT NULL CHECK (verdict IN ('approve', 'changes_requested')),
    summary       TEXT    NOT NULL DEFAULT '',
    findings_json TEXT    NOT NULL DEFAULT '[]',
    created_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX job_reviews_job ON job_reviews (job_id, id);

-- The engine's own actor, for automatic pipeline steps no agent did.
INSERT INTO actors (name, kind) VALUES ('shipwerk', 'agent');
