-- Checkpoint modes a project chose over the global setting (checkpoint_modes,
-- else the checkpoint's default). A missing row means the project inherits.
CREATE TABLE project_checkpoint_overrides (
    project_id     INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    checkpoint_key TEXT    NOT NULL,
    mode           TEXT    NOT NULL CHECK (mode IN ('human', 'auto')),
    actor_id       INTEGER NOT NULL REFERENCES actors(id),
    updated_at     TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    PRIMARY KEY (project_id, checkpoint_key)
);
