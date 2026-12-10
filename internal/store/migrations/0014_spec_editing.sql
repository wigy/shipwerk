-- Specs can be edited by humans. version counts writes so a stale form can't
-- overwrite a newer one.
ALTER TABLE specs ADD COLUMN version INTEGER NOT NULL DEFAULT 1;
ALTER TABLE specs ADD COLUMN updated_by INTEGER REFERENCES actors(id);
ALTER TABLE specs ADD COLUMN updated_at TEXT;
