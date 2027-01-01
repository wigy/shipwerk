-- The head the QA agent couldn't settle: a person tests it, so deploying it
-- again doesn't run the agent once more.
ALTER TABLE jobs ADD COLUMN qa_person_head TEXT NOT NULL DEFAULT '';
