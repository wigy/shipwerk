-- A person may make an answer a decision. The decision then replaces the
-- answer in agents' prompts; deleting it brings the answer back.
ALTER TABLE questions ADD COLUMN decision_id INTEGER REFERENCES decisions(id) ON DELETE SET NULL;
