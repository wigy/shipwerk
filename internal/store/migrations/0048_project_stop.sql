-- The project's master switch: while stopped_at is set, nothing new starts
-- (jobs, planning, spec writing, imports, work item stages); what already
-- runs finishes.
ALTER TABLE projects ADD COLUMN stopped_at TEXT;
ALTER TABLE projects ADD COLUMN stopped_by INTEGER REFERENCES actors(id);
