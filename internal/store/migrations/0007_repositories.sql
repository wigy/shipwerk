-- Git repositories a project's code lives in (one or more).
CREATE TABLE repositories (
    id             INTEGER PRIMARY KEY,
    project_id     INTEGER NOT NULL REFERENCES projects(id),
    position       INTEGER NOT NULL DEFAULT 0,
    name           TEXT    NOT NULL,
    url            TEXT    NOT NULL,          -- remote, e.g. https://github.com/org/repo or git@host:org/repo.git
    default_branch TEXT    NOT NULL DEFAULT 'main',
    local_path     TEXT    NOT NULL DEFAULT '', -- optional working copy on this machine
    created_by     INTEGER NOT NULL REFERENCES actors(id),
    updated_by     INTEGER NOT NULL REFERENCES actors(id),
    created_at     TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at     TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (project_id, name)
);

INSERT INTO repositories (project_id, position, name, url, default_branch, created_by, updated_by)
SELECT p.id, 1, 'shipwerk', 'https://github.com/wigy/shipwerk', 'main', a.id, a.id
FROM projects p, actors a WHERE p.name = 'Shipwerk' AND a.name = 'wigy';
