-- Modes chosen for pipeline checkpoints (see internal/checkpoint). A missing
-- row means the checkpoint's default.
CREATE TABLE checkpoint_modes (
    key        TEXT    PRIMARY KEY,
    mode       TEXT    NOT NULL CHECK (mode IN ('human', 'auto')),
    updated_by INTEGER NOT NULL REFERENCES actors(id),
    updated_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
