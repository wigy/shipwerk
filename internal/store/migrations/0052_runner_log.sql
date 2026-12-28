-- How much of a QA Runner's log of the deployment is in ours already, so
-- that a restarted Shipwerk goes on from there.
ALTER TABLE deployments ADD COLUMN runner_log_offset INTEGER NOT NULL DEFAULT 0;
