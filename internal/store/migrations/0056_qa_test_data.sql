-- The QA agent may set up what its steps need on a test server; its fixed
-- instructions say where (internal/qa). Only the seeded sentence changes.
UPDATE agents SET system_prompt = replace(system_prompt,
  'Do not change any data you were not asked to change, and never test against other hosts.',
  'Never test against other hosts.')
WHERE key = 'tester';
