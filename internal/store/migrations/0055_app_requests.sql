-- Requests a project's own app sends for its users (POST /api/v1/requests):
-- bugs and wishes that become work items.

-- A project takes them while it has a row here. The token is passed to the
-- app in production deployments.
CREATE TABLE request_settings (
    project_id     INTEGER PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    token          TEXT    NOT NULL UNIQUE,
    start_bugs     INTEGER NOT NULL DEFAULT 0, -- start on their own, else a person starts them
    start_features INTEGER NOT NULL DEFAULT 0,
    created_by     INTEGER NOT NULL REFERENCES actors(id),
    created_at     TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

CREATE TABLE app_requests (
    work_item_id INTEGER PRIMARY KEY REFERENCES work_items(id) ON DELETE CASCADE,
    project_id   INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    ref          TEXT    NOT NULL,            -- the app's own id: sending one again makes no second item
    requester    TEXT    NOT NULL DEFAULT '', -- the app's user
    instructions TEXT    NOT NULL DEFAULT '', -- the app's, on handling this kind of request
    created_at   TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (project_id, ref)
);

-- What the app attached, such as a log; gzipped.
CREATE TABLE app_request_files (
    id           INTEGER PRIMARY KEY,
    work_item_id INTEGER NOT NULL REFERENCES app_requests(work_item_id) ON DELETE CASCADE,
    name         TEXT    NOT NULL,
    size         INTEGER NOT NULL,
    content      BLOB    NOT NULL,
    UNIQUE (work_item_id, name)
);
