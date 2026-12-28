-- Whether automatic releases also release commits no job made (pull
-- requests people merged themselves) on their own, once CI passed on them.
ALTER TABLE projects ADD COLUMN release_outside INTEGER NOT NULL DEFAULT 0;
