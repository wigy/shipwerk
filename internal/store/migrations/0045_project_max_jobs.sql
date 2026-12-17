-- How many of a project's jobs may be active (queued, running or waiting)
-- before Shipwerk starts no more on its own; 0 means no limit. Parallel
-- jobs keep changing the same files, so one at a time is the default.
ALTER TABLE projects ADD COLUMN max_jobs INTEGER NOT NULL DEFAULT 1;
