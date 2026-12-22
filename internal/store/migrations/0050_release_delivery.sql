-- Production over SSH: the image may be pushed to a registry (Docker Hub)
-- as it is built, and scripts may run on the server before the build and
-- after the app answers.
ALTER TABLE deploy_targets ADD COLUMN image TEXT NOT NULL DEFAULT '';
ALTER TABLE deploy_targets ADD COLUMN pre_script TEXT NOT NULL DEFAULT '';
ALTER TABLE deploy_targets ADD COLUMN post_script TEXT NOT NULL DEFAULT '';

-- Releases: the changelog file each release adds its notes to ('' keeps
-- none), and when automatic releases may happen: days (ISO numbers, 1 is
-- Monday; '' any day), a time range HH:MM ('' any time) and the time zone
-- ('' the server's).
ALTER TABLE projects ADD COLUMN changelog_path TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN release_days TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN release_from TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN release_to TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN release_tz TEXT NOT NULL DEFAULT '';

-- A release's notes, as its changelog entry.
ALTER TABLE releases ADD COLUMN notes TEXT NOT NULL DEFAULT '';
