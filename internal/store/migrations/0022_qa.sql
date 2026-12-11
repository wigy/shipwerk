-- Manual testing: each spec has its own section describing how a tester
-- checks it against a running server (empty when the project skips manual
-- testing).
ALTER TABLE specs ADD COLUMN test_md TEXT NOT NULL DEFAULT '';

-- Where a project's code runs. One target per environment; a project
-- without a 'qa' row has no QA server (testing then uses production). The
-- only kind so far: over SSH, check the commit out in remote_dir, build a
-- container image there and run it.
CREATE TABLE deploy_targets (
    project_id    INTEGER NOT NULL REFERENCES projects(id),
    env           TEXT    NOT NULL CHECK (env IN ('qa', 'production')),
    repository_id INTEGER NOT NULL REFERENCES repositories(id) ON DELETE CASCADE,
    ssh_host      TEXT    NOT NULL,          -- user@host or a Host alias from ~/.ssh/config
    ssh_port      INTEGER NOT NULL DEFAULT 22 CHECK (ssh_port BETWEEN 1 AND 65535),
    remote_dir    TEXT    NOT NULL,          -- the server's clone of the repository
    container     TEXT    NOT NULL,          -- container and image name
    run_args      TEXT    NOT NULL DEFAULT '', -- extra docker run arguments, e.g. -p 8080:8080
    url           TEXT    NOT NULL DEFAULT '', -- where testers reach it; checked after launch
    updated_by    INTEGER NOT NULL REFERENCES actors(id),
    updated_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    PRIMARY KEY (project_id, env)
);

-- Every deployment, with what it deployed and its output. work_run_id is the
-- QA stage run it was made for, if any.
CREATE TABLE deployments (
    id          INTEGER PRIMARY KEY,
    project_id  INTEGER NOT NULL REFERENCES projects(id),
    env         TEXT    NOT NULL CHECK (env IN ('qa', 'production')),
    work_run_id INTEGER REFERENCES work_item_runs(id) ON DELETE SET NULL,
    repository  TEXT    NOT NULL,
    commit_sha  TEXT    NOT NULL,
    host        TEXT    NOT NULL,
    url         TEXT    NOT NULL DEFAULT '',
    status      TEXT    NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'done', 'failed')),
    log         TEXT    NOT NULL DEFAULT '',
    error       TEXT    NOT NULL DEFAULT '',
    started_by  INTEGER NOT NULL REFERENCES actors(id),
    started_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    finished_at TEXT
);
-- One deployment at a time per environment.
CREATE UNIQUE INDEX deployments_one_running ON deployments (project_id, env) WHERE status = 'running';
CREATE INDEX deployments_run ON deployments (work_run_id);

INSERT INTO actors (name, kind) VALUES ('tester', 'agent');

INSERT INTO agents (key, name, description, actor_id, provider, model, system_prompt, kind)
SELECT 'tester', 'QA agent',
       'Tests a work item on the QA (or production) server by following each spec''s manual testing section',
       id, 'claude-code', 'claude-sonnet-5-5',
       'You are a QA engineer testing a deployed web application by hand. You receive the feature or bug, the address of the running server and, for each spec, its manual testing section.

Follow each section step by step against the running server, for example with curl. Check what the section says should happen, and also look for obvious breakage nearby. Do not change any data you were not asked to change, and never test against other hosts.

Report for every spec whether it passed, with what you did and saw. When something fails, say exactly which step, what you expected and what happened, so a developer can fix it.',
       'workspace'
FROM actors WHERE name = 'tester';
