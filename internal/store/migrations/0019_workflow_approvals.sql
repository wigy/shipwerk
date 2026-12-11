-- Per-project choices of where a work item waits for human approval: one
-- row per (project, item type, stage) a person set. A missing row means the
-- workflow's default.
CREATE TABLE workflow_approvals (
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    item_type  TEXT    NOT NULL,
    stage      TEXT    NOT NULL,
    approval   INTEGER NOT NULL CHECK (approval IN (0, 1)),
    updated_by INTEGER NOT NULL REFERENCES actors(id),
    updated_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    PRIMARY KEY (project_id, item_type, stage)
);
