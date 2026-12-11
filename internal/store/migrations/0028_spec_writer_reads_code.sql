-- The spec writer reads the project's code: it becomes a workspace agent
-- run through the Claude Code CLI with read-only tools (a copy of the
-- default branch), like the review agent. Its model and prompts stay.
UPDATE agents SET kind = 'workspace', provider = 'claude-code'
WHERE key = 'module_to_specs' AND kind = 'prompt';
