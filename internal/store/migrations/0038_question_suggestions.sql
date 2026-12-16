-- The answer the agent would pick itself, offered to the person who answers.
ALTER TABLE questions ADD COLUMN suggestion TEXT NOT NULL DEFAULT '';

-- Specs state their assumptions; choices that are a person's to make are
-- questions with an answer box. Only the default sentence is replaced.
UPDATE agents
SET system_prompt = replace(system_prompt,
    'Put anything unclear under "Open questions" in the spec it affects.',
    'Ask about choices that are the user''s to make, and state what you assume about the rest under "Assumptions" in the spec it affects.')
WHERE key = 'module_to_specs';
