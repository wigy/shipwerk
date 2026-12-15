-- What happened after a run with its results, e.g. the vision pushed to the
-- repository after planning, or why that failed.
ALTER TABLE agent_runs ADD COLUMN note TEXT NOT NULL DEFAULT '';
