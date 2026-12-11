-- Checkpoints can have their own modes (the review checkpoint: human, agent
-- or none), so the stored modes are no longer limited to human and auto;
-- the code validates them. The review_verdict checkpoint becomes review:
-- automatic meant the agent's verdict applies (agent), human that a person
-- decides (human).
CREATE TABLE checkpoint_modes_new (
    key        TEXT    PRIMARY KEY,
    mode       TEXT    NOT NULL CHECK (mode != ''),
    updated_by INTEGER NOT NULL REFERENCES actors(id),
    updated_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
INSERT INTO checkpoint_modes_new (key, mode, updated_by, updated_at)
SELECT CASE key WHEN 'review_verdict' THEN 'review' ELSE key END,
       CASE WHEN key = 'review_verdict' AND mode = 'auto' THEN 'agent' ELSE mode END,
       updated_by, updated_at
FROM checkpoint_modes;
DROP TABLE checkpoint_modes;
ALTER TABLE checkpoint_modes_new RENAME TO checkpoint_modes;

CREATE TABLE project_checkpoint_overrides_new (
    project_id     INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    checkpoint_key TEXT    NOT NULL,
    mode           TEXT    NOT NULL CHECK (mode != ''),
    actor_id       INTEGER NOT NULL REFERENCES actors(id),
    updated_at     TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    PRIMARY KEY (project_id, checkpoint_key)
);
INSERT INTO project_checkpoint_overrides_new (project_id, checkpoint_key, mode, actor_id, updated_at)
SELECT project_id,
       CASE checkpoint_key WHEN 'review_verdict' THEN 'review' ELSE checkpoint_key END,
       CASE WHEN checkpoint_key = 'review_verdict' AND mode = 'auto' THEN 'agent' ELSE mode END,
       actor_id, updated_at
FROM project_checkpoint_overrides;
DROP TABLE project_checkpoint_overrides;
ALTER TABLE project_checkpoint_overrides_new RENAME TO project_checkpoint_overrides;

-- The review agent's own setting: how many times its requested changes go
-- back to the coding agent automatically before a person decides.
ALTER TABLE agents ADD COLUMN review_rounds INTEGER NOT NULL DEFAULT 2 CHECK (review_rounds BETWEEN 0 AND 10);
