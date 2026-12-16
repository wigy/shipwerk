-- A QA server can also be a QA Runner ('runner'), a service that launches
-- deployments by API: runner_api is its URL and runner_token its API token.
-- The other kinds' fields are then empty. Rebuilt for the kind CHECK.
CREATE TABLE deploy_targets_new (
    project_id    INTEGER NOT NULL REFERENCES projects(id),
    env           TEXT    NOT NULL CHECK (env IN ('qa', 'production')),
    repository_id INTEGER NOT NULL REFERENCES repositories(id) ON DELETE CASCADE,
    ssh_host      TEXT    NOT NULL,
    ssh_port      INTEGER NOT NULL DEFAULT 22 CHECK (ssh_port BETWEEN 1 AND 65535),
    remote_dir    TEXT    NOT NULL,
    container     TEXT    NOT NULL,
    run_args      TEXT    NOT NULL DEFAULT '',
    url           TEXT    NOT NULL DEFAULT '',
    updated_by    INTEGER NOT NULL REFERENCES actors(id),
    updated_at    TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    kind          TEXT    NOT NULL DEFAULT 'ssh' CHECK (kind IN ('ssh', 'local', 'runner')),
    build_cmd     TEXT    NOT NULL DEFAULT '',
    start_cmd     TEXT    NOT NULL DEFAULT '',
    runner_api    TEXT    NOT NULL DEFAULT '',
    runner_token  TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (project_id, env)
);
INSERT INTO deploy_targets_new (project_id, env, repository_id, ssh_host, ssh_port, remote_dir, container, run_args, url,
    updated_by, updated_at, kind, build_cmd, start_cmd)
SELECT project_id, env, repository_id, ssh_host, ssh_port, remote_dir, container, run_args, url,
    updated_by, updated_at, kind, build_cmd, start_cmd FROM deploy_targets;
DROP TABLE deploy_targets;
ALTER TABLE deploy_targets_new RENAME TO deploy_targets;

-- QA Runner's deployments don't last: runner_api and runner_id say which one
-- this is there, ended why it runs no more ('' while it does, and for other
-- kinds of servers).
ALTER TABLE deployments ADD COLUMN runner_api TEXT NOT NULL DEFAULT '';
ALTER TABLE deployments ADD COLUMN runner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE deployments ADD COLUMN ended TEXT NOT NULL DEFAULT '';
