-- A deployment target is either an SSH server running a Docker container
-- ('ssh') or a server on this machine ('local'): the commit is checked out
-- under remote_dir, built with build_cmd and started with start_cmd, and
-- keeps running on its own port. ssh_host and container are empty for
-- local targets.
ALTER TABLE deploy_targets ADD COLUMN kind TEXT NOT NULL DEFAULT 'ssh' CHECK (kind IN ('ssh', 'local'));
ALTER TABLE deploy_targets ADD COLUMN build_cmd TEXT NOT NULL DEFAULT '';
ALTER TABLE deploy_targets ADD COLUMN start_cmd TEXT NOT NULL DEFAULT '';
