-- What a question is about, for topics that ask per item (specs: the module,
-- by its key, so it survives re-planning). NULL for project-wide questions.
ALTER TABLE questions ADD COLUMN source_kind TEXT;
ALTER TABLE questions ADD COLUMN source_ref TEXT;
