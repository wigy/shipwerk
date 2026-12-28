-- A project's icon: an SVG document, '' until an agent has drawn one. It is
-- a copy of the one in the repository's shipwerk.yml, once that has one.
ALTER TABLE projects ADD COLUMN icon TEXT NOT NULL DEFAULT '';
