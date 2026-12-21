-- Who found a problem the coding agent answered by changing nothing: review,
-- tests, ci (to be run again), ci_rerun (runs again) or qa. Empty: nothing is
-- disputed. The coding agent's explanation is the job's summary.
ALTER TABLE jobs ADD COLUMN disputed_by TEXT NOT NULL DEFAULT '';
