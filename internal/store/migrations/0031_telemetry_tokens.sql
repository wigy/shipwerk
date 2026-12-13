-- A project's apps send telemetry to Shipwerk with this token. The
-- telemetry itself is kept in a separate database file (internal/telemetry);
-- deployments pass the token to the app, so it is stored as is. It only
-- lets its holder add telemetry to the project.
CREATE TABLE telemetry_tokens (
    project_id INTEGER PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    token      TEXT    NOT NULL UNIQUE,
    created_by INTEGER NOT NULL REFERENCES actors(id),
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
