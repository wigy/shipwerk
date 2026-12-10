-- How far a module is. Set by humans; re-planning keeps it (modules are matched by key).
ALTER TABLE modules ADD COLUMN status TEXT NOT NULL DEFAULT 'planned'
    CHECK (status IN ('planned', 'in_progress', 'complete'));
