-- Which kinds of telemetry a project keeps. A missing row keeps them all.
CREATE TABLE telemetry_settings (
    project_id INTEGER PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    http       INTEGER NOT NULL DEFAULT 1, -- HTTP requests the app serves
    db         INTEGER NOT NULL DEFAULT 1, -- database queries
    events     INTEGER NOT NULL DEFAULT 1, -- business events
    updated_by INTEGER NOT NULL REFERENCES actors(id),
    updated_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
